package web

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/consent"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/oauth"
	"github.com/mergepace/mergepace/internal/store"
)

// connectorToolNames is every tool the connector's sign-in gives.
func connectorToolNames(t *testing.T) []string {
	t.Helper()
	s := &Server{}
	var names []string
	for _, tl := range s.mcpToolList(httptest.NewRequest(http.MethodPost, "/mcp", nil)) {
		names = append(names, tl.Name)
	}
	if len(names) < 10 {
		t.Fatalf("found only %d tools; the list is broken", len(names))
	}
	return names
}

// #1799: every tool the connector gives is in exactly one group of the
// consent page's words, and every name in a group is a real tool, so a new
// tool can't be given without the page saying it.
func TestConsentWordsCoverEveryTool(t *testing.T) {
	t.Parallel()
	tools := connectorToolNames(t)
	in := map[string]int{}
	for _, g := range consentGroups() {
		for _, n := range g.Tools {
			in[n]++
		}
	}
	real := map[string]bool{}
	for _, n := range tools {
		real[n] = true
		if in[n] != 1 {
			t.Errorf("the consent page's words cover the %s tool %d times, want once (consentGroups)", n, in[n])
		}
	}
	for n := range in {
		if !real[n] {
			t.Errorf("consentGroups names %s, which the connector doesn't give", n)
		}
	}
}

// #1799: with every tool the connector gives, the page says all of it.
func TestConsentWordsSayAllTheToolsGive(t *testing.T) {
	t.Parallel()
	got := consent.Allows(consentGroups(), connectorToolNames(t), 12)
	want := "It acts as you in Mergepace, in all 12 repositories you can open there: it takes tasks, approves pull requests, adds and edits tasks, and can pause Mergepace. It can suggest a change of settings, never make one."
	if got != want {
		t.Errorf("got %q\nwant %q", got, want)
	}
}

// consentServer is a server with sign-in whose git host never answers, and
// whose own reads of the person's list fail the test: the consent words
// come from what is saved only.
func consentServer(t *testing.T, lists RepoListStore) *Server {
	t.Helper()
	never := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	t.Cleanup(never.Close)
	s, err := New(&github.Client{BaseURL: never.URL}, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	s.Auth, err = auth.New(auth.Config{ClientID: "cid", ClientSecret: "sec", PublicURL: "https://m.example", GitHubURL: never.URL, APIURL: never.URL})
	if err != nil {
		t.Fatal(err)
	}
	s.setListRepos(func(ctx context.Context, _ *http.Request) ([]string, error) {
		t.Error("the consent page read the person's list from the code host")
		<-ctx.Done()
		return nil, ctx.Err()
	})
	if lists != nil {
		s.KeepRepoLists(lists)
	}
	return s
}

// #1799: the number of repositories and the one to name come from the
// saved list; without one, the sentence says "every repository" at once,
// never waiting for the code host.
func TestConsentWordsFromSavedRepos(t *testing.T) {
	t.Parallel()
	octo := oauth.User{Login: "octo", ID: 1}
	req := httptest.NewRequest(http.MethodGet, "/oauth/authorize", nil)

	s := consentServer(t, ownList{repos: []string{"acme/app", "acme/site", "acme/docs"}, at: time.Now()})
	w := ConsentWords(s)(req, octo)
	if !strings.Contains(w.Allows, "in all 3 repositories you can open there:") || w.Repo != "" {
		t.Errorf("saved list of 3: %+v", w)
	}
	withLast := httptest.NewRequest(http.MethodGet, "/oauth/authorize", nil)
	withLast.AddCookie(&http.Cookie{Name: lastRepoCookie, Value: "acme/site"})
	if w := ConsentWords(s)(withLast, octo); w.Repo != "acme/site" {
		t.Errorf("the last repository used should be named: %+v", w)
	}
	notTheirs := httptest.NewRequest(http.MethodGet, "/oauth/authorize", nil)
	notTheirs.AddCookie(&http.Cookie{Name: lastRepoCookie, Value: "other/secret"})
	if w := ConsentWords(s)(notTheirs, octo); w.Repo != "" {
		t.Errorf("a repository not in their list is never named: %+v", w)
	}

	one := consentServer(t, ownList{repos: []string{"acme/app"}, at: time.Now()})
	if w := ConsentWords(one)(req, octo); !strings.Contains(w.Allows, "in the one repository") || w.Repo != "acme/app" {
		t.Errorf("saved list of 1: %+v", w)
	}

	for name, lists := range map[string]RepoListStore{
		"nothing saved": nil,
		"too old":       ownList{repos: []string{"acme/app"}, at: time.Now().Add(-repoListSavedFor - time.Minute)},
		"cut short":     ownList{repos: make([]string, store.RepoListMost), at: time.Now()},
	} {
		w := ConsentWords(consentServer(t, lists))(req, octo)
		if !strings.Contains(w.Allows, "in every repository you can open there:") {
			t.Errorf("%s: %+v, want every repository", name, w)
		}
	}
}
