package web

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/settings"
)

// addAgents saves repo's own agent branch prefixes and accounts in prefs.
func addAgents(t *testing.T, prefs *settings.Store, repo string, prefixes, authors []string) {
	t.Helper()
	st := settings.From(repo, prefs.Base)
	if old, ok := prefs.Get(repo); ok {
		st = old
	}
	st.AgentBranchPrefixes, st.AgentAuthors, st.UpdatedAt = prefixes, authors, time.Now()
	if err := prefs.Set(st); err != nil {
		t.Fatal(err)
	}
}

// The merge check (and so the merge rules' "opened by") reads the
// repository's own agent lists: another repository's prefix changes
// nothing, its own makes the pull request an agent's, and a fork's never
// is (#162).
func TestMergeCheckReadsRepositoryAgentLists(t *testing.T) {
	t.Parallel()

	_, app, h := mergeSite(t)
	h.mu.Lock()
	h.ref, h.author = "bot/x", "helper"
	h.mu.Unlock()
	byAgent := func() bool {
		t.Helper()
		app.forgetMerge("acme/app")
		app.forgetPR("acme/app", 42)
		f, err := app.prFacts(context.Background(), "acme/app", 42)
		if err != nil {
			t.Fatal(err)
		}
		return f.ByAgent
	}
	if byAgent() {
		t.Fatal("bot/x counts as an agent's with the server's lists")
	}
	addAgents(t, app.Settings, "acme/other", []string{"bot/"}, []string{"helper"})
	if byAgent() {
		t.Fatal("another repository's lists made it an agent's")
	}
	addAgents(t, app.Settings, "acme/app", []string{"bot/"}, nil)
	if !byAgent() {
		t.Fatal("the repository's own prefix didn't make it an agent's")
	}
	addAgents(t, app.Settings, "acme/app", nil, []string{"Helper"})
	if !byAgent() {
		t.Fatal("the repository's own account didn't make it an agent's")
	}
	h.mu.Lock()
	h.headRepo = `{"full_name":"mallory/app"}`
	h.mu.Unlock()
	if byAgent() {
		t.Fatal("a fork's pull request counts as an agent's")
	}
}

// The activity log calls a pull request an agent's by its repository's own
// lists, not another repository's.
func TestWebhookLogsByRepositoryAgentLists(t *testing.T) {
	t.Parallel()

	app, srv := boardServer(t)
	app.Settings = &settings.Store{Base: app.Config}
	addAgents(t, app.Settings, "acme/other", []string{"bot/"}, nil)
	open := func(n string) string {
		t.Helper()
		body := `{"action":"opened","repository":{"full_name":"acme/app","default_branch":"main"},"pull_request":{"number":` + n +
			`,"state":"open","user":{"login":"octo"},"head":{"ref":"bot/x","repo":{"full_name":"acme/app"}},"base":{"ref":"main","repo":{"full_name":"acme/app"}}}}`
		if code := deliver(t, srv.URL, "pull_request", body, sign("s3cret", body)); code != http.StatusNoContent {
			t.Fatalf("#%s: %d", n, code)
		}
		for _, e := range app.Events.Recent("acme/app", 100) {
			if e.Kind == events.PROpened && itoa(e.PR) == n {
				return e.Detail
			}
		}
		t.Fatalf("#%s: not logged", n)
		return ""
	}
	if got := open("31"); got != "person bot/x" {
		t.Fatalf("with another repository's prefix: %q", got)
	}
	addAgents(t, app.Settings, "acme/app", []string{"bot/"}, nil)
	if got := open("32"); got != "agent bot/x" {
		t.Fatalf("with the repository's own prefix: %q", got)
	}
}

// The dispatcher's facts look at the pull requests the repository's own
// lists call agents'.
func TestRepoFactsReadRepositoryAgentLists(t *testing.T) {
	t.Parallel()

	h := newDispatchHost(t)
	h.app.Settings = &settings.Store{Base: h.app.Config}
	h.app.Router.ConfigFor = byName(h.app.Settings)
	h.set(func() {
		h.pulls = []string{`{"number":1,"state":"open","updated_at":"` + dts(-time.Hour) + `","head":{"ref":"bot/1","sha":"h1","repo":{"full_name":"acme/app"}},"base":{"ref":"main","repo":{"full_name":"acme/app"}},"user":{"login":"alex"}}`}
	})
	h.app.keepAnswer(answer(1, "h1", github.ChecksPassing, mergerule.ReviewerAgent, false))
	addAgents(t, h.app.Settings, "acme/other", []string{"bot/"}, nil)
	h.app.Router.Invalidate("acme/app")
	// Not an agent's pull request here: a person's, which waits for a
	// reviewer too (#1553) but isn't counted as an agent's.
	if f := h.facts(t); f.AgentPulls != 0 {
		t.Fatalf("another repository's prefix: %d agent pulls", f.AgentPulls)
	}
	addAgents(t, h.app.Settings, "acme/app", []string{"bot/"}, nil)
	h.app.Router.Invalidate("acme/app")
	if f := h.facts(t); len(f.WaitingReview) != 1 || f.WaitingReview[0].PR != 1 || f.AgentPulls != 1 {
		t.Fatalf("the repository's own prefix: %+v", f.WaitingReview)
	}
}

// The replay counts agents' pull requests by the repository's own lists.
func TestReplayReadsRepositoryAgentLists(t *testing.T) {
	t.Parallel()

	now := time.Now().UTC()
	ts := func(h float64) string { return now.Add(time.Duration(h * float64(time.Hour))).Format(time.RFC3339) }
	inner := fakeGitHub(t)
	t.Cleanup(inner.Close)
	gh := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/acme/app/pulls" {
			io.WriteString(w, `[{"number":1,"created_at":"`+ts(-30)+`","updated_at":"`+ts(-10)+`","merged_at":"`+ts(-10)+`","closed_at":"`+ts(-10)+
				`","head":{"ref":"bot/a","repo":{"full_name":"acme/app"}},"base":{"ref":"main","repo":{"full_name":"acme/app"}},"user":{"login":"alex"}}]`)
			return
		}
		resp, err := githubtest.HTTP(inner).Get(inner.URL + r.URL.RequestURI())
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		defer resp.Body.Close()
		w.WriteHeader(resp.StatusCode)
		io.Copy(w, resp.Body)
	}))
	t.Cleanup(gh.Close)
	app, err := New(&github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	app.Settings = &settings.Store{Base: app.Config}
	agents := func(id string) int {
		t.Helper()
		j := &job{ID: id, Repo: "acme/app", Days: 7, Started: app.Now()}
		app.addJob(j)
		app.run(j)
		_, rep := jobState(app, id)
		if rep == nil || rep.PullsMerged != 1 {
			t.Fatalf("%s: report %+v", id, rep)
		}
		return rep.AgentPulls
	}
	addAgents(t, app.Settings, "acme/other", []string{"bot/"}, nil)
	if n := agents("j1"); n != 0 {
		t.Fatalf("another repository's prefix: %d agent pull requests", n)
	}
	addAgents(t, app.Settings, "acme/app", []string{"bot/"}, nil)
	if n := agents("j2"); n != 1 {
		t.Fatalf("the repository's own prefix: %d agent pull requests", n)
	}
}
