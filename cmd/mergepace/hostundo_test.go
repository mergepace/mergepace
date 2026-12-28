package main

import (
	"context"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/codehost/codehosttest"
	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/codehost/gitlab"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/github"
)

// undoable is otherHost with GitLab's words that says when its repositories were
// created and can revert a merge.
type undoable struct {
	otherHost
	created time.Time
	reverts chan string // each revert's title
}

func (undoable) Info() codehost.Info { return (&gitlab.Adapter{}).Info() }

func (h undoable) ChangeLink(repo string, n int) (string, bool) {
	return "https://gitlab.com/" + repo + "/-/merge_requests/" + (codehost.Nouns{}).ChangeRef(n), true
}

func (undoable) PageLink(p codehost.Page, _ string) (codehost.Link, bool) {
	return codehost.Link{Text: "Open on GitLab", URL: "https://gitlab.com/acme/web"}, p == codehost.PageRepo
}

func (undoable) IssueLink(string, int) (string, bool) { return "", false }

func (h undoable) Repo(ctx context.Context, path string) (codehost.Repo, error) {
	r, err := h.otherHost.Repo(ctx, path)
	r.Created = h.created
	return r, err
}

func (h undoable) RevertChange(ctx context.Context, id string, _ int, title, _ string) (codehost.Change, error) {
	if err := h.reads(ctx); err != nil || id != "70" {
		return codehost.Change{}, codehost.ErrNotFound
	}
	h.reverts <- title
	return codehost.Change{Number: 51}, nil
}

// The whole server shows a connected repository's history from when its own host
// says it was created, undoes a merge there, reads its Report there, and names
// that host and its merge requests on the pages, never GitHub.
func TestUndoAndReportOnAnotherHost(t *testing.T) {
	t.Parallel()
	const repo = "gitlab.com:acme/web"
	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "acme") {
			t.Errorf("GitHub was asked for %s", r.URL.Path)
		}
		http.NotFound(w, r)
	}))
	key, err := restartKey()
	if err != nil {
		t.Fatal(err)
	}
	p := hostServer(t, freshDB(t), func(in *serverInputs) {
		in.App = ghapp.New(99, key, gh.URL)
		in.App.HTTP = githubtest.HTTP(gh)
		in.GH = &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
	})
	now := time.Now().UTC()
	fake := codehosttest.NewFake("77", "79")
	fake.AddRepo("70", "acme/web")
	fake.Put("70", codehost.Change{Number: 5, Title: "Faster  search", Head: "feat", HeadSHA: strings.Repeat("b", 40), Base: "main", State: codehost.ChangeMerged, AuthorLogin: "ana", AuthorID: "79",
		Created: now.Add(-3 * time.Hour), Updated: now.Add(-time.Hour), Closed: now.Add(-time.Hour), Merged: now.Add(-time.Hour), MergeSHA: strings.Repeat("c", 40)}, codehost.Files{Paths: []string{"main.go"}})
	repos := p.App.MoreSignIns.Repos
	host := undoable{otherHost{fake, repos.Token("gitlab.com")}, now.Add(-24 * time.Hour), make(chan string, 5)}
	repos.Hosts["gitlab.com"] = host
	connectAcme(t, p)
	ana := signedIn(t, p, 1, "ana", "79", "ana's")
	for n, at := range map[int]time.Time{4: now.Add(-48 * time.Hour), 5: now.Add(-time.Hour)} { // 4 is from before this repository
		p.App.Events.Add(events.Event{At: at, Repo: repo, Kind: events.MergeRecorded, PR: n,
			Detail: events.MergeDetail(events.Merge{Head: "bbbbbbb", By: events.MergedByMergepace(), ApprovalsKnown: true, Rule: "Docs"})})
	}

	do := func(method, path string) (int, string) {
		if !strings.HasPrefix(path, "/settings") {
			path = "/r/" + repo + path
		}
		r := httptest.NewRequest(method, "https://mergepace.example"+path, strings.NewReader(url.Values{}.Encode()))
		r.Header.Set("Origin", "https://mergepace.example")
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.AddCookie(ana)
		w := httptest.NewRecorder()
		p.Handler.ServeHTTP(w, r)
		return w.Code, html.UnescapeString(w.Body.String())
	}
	says := func(path string, want ...string) {
		t.Helper()
		body := ""
		for _, w := range want { // a page can come before what its code host answers
			eventually(t, path+" says "+w, func() bool {
				_, body = do(http.MethodGet, path)
				return strings.Contains(body, w)
			})
		}
		if strings.Contains(body, "github.com/gitlab.com") {
			t.Errorf("%s links to GitHub", path)
		}
	}

	says("/undo/5", "Undo this merge</button>", ">!5</a>?", "asks GitLab to open a merge request")
	says("/undo/4", "Mergepace has no record of merging !4", "revert it on GitLab")
	if code, body := do(http.MethodPost, "/undo/5"); code != http.StatusSeeOther {
		t.Fatalf("pressing Undo this merge: %d %s", code, body)
	}
	if got := <-host.reverts; got != "Revert !5: Faster search" {
		t.Errorf("the revert's title: %q", got)
	}
	says("/undo/5", "Open !51 on GitLab")
	says("/merging?open=enforce", "Enforced on GitLab", "Pipelines must succeed", "Open on GitLab")
	says("/settings?repo="+repo+"&open=setup", "Setup can't check GitLab yet")
	says("/report.json?days=7", `"pulls_merged": 1`)
}
