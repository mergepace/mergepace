package githubissues_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"

	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/route/sources"
	"github.com/mergepace/mergepace/internal/route/sources/githubissues"
	"github.com/mergepace/mergepace/internal/route/sources/sourcetest"
)

// issuesOnly gives GitHubIssues the one read it needs from a fake GitHub,
// and no IssueTrust, so every labelled issue counts (the access rules have
// their own tests in route).
type issuesOnly struct {
	route.Source
	c *github.Client
}

func (i issuesOnly) OpenIssues(ctx context.Context, owner, name, label string) ([]github.Issue, error) {
	return i.c.OpenIssues(ctx, owner, name, label)
}

// fakeGitHub serves issues 100 to a page, as GitHub does.
type fakeGitHub struct {
	mu     sync.Mutex
	issues []github.Issue
	urgent map[int]bool
}

func (f *fakeGitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	q := r.URL.Query()
	if !strings.HasSuffix(r.URL.Path, "/issues") {
		http.NotFound(w, r)
		return
	}
	var out []github.Issue
	for _, is := range f.issues {
		if q.Get("labels") == "urgent" && !f.urgent[is.Number] {
			continue
		}
		out = append(out, is)
	}
	p, _ := strconv.Atoi(q.Get("page"))
	lo := min(max(p-1, 0)*100, len(out))
	json.NewEncoder(w).Encode(out[lo:min(lo+100, len(out))])
}

func TestGitHubPassesTheKit(t *testing.T) {
	t.Parallel()
	src := githubissues.Source()
	sourcetest.Run(t, src.Spec, func(t *testing.T) sourcetest.Fixture {
		f := &fakeGitHub{urgent: map[int]bool{}}
		srv := githubtest.NewServer(t, f)
		t.Cleanup(srv.Close)
		ts, err := src.New(nil, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		g := ts.(route.GitHubIssues)
		g.Src = issuesOnly{c: &github.Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}}
		g.Label = func(string) string { return "agent-ready" }
		g.Urgent = func(string) string { return "urgent" }
		return sourcetest.Fixture{
			Source: g, Repo: "acme/app", Foreign: []string{"ENG-12", "mp-1a2b3c", "#0", "#012"},
			Seed: func(items []sourcetest.Item) []string {
				f.mu.Lock()
				defer f.mu.Unlock()
				f.issues, f.urgent = nil, map[int]bool{}
				var refs []string
				for i, it := range items {
					body := "A description."
					if len(it.Paths) > 0 {
						body += "\n\nPaths: " + strings.Join(it.Paths, ", ")
					}
					body += it.DoneWhenText()
					f.issues = append(f.issues, github.Issue{Number: i + 1, Title: it.Title, Body: body})
					f.urgent[i+1] = it.Urgent
					refs = append(refs, fmt.Sprintf("#%d", i+1))
				}
				return refs
			},
			// GitHub closes the issue itself when the pull request merges.
			Closed: func(string) bool { return false },
		}
	})
}

func TestDefaultRegistry(t *testing.T) {
	t.Parallel()
	if got, want := sources.Default.Names(), []string{"builtin", "github"}; !slices.Equal(got, want) {
		t.Fatalf("registered sources = %v, want %v", got, want)
	}
	for _, s := range sources.Default.All() {
		if err := s.Spec.Check(); err != nil {
			t.Error(err)
		}
	}
	if err := sources.Default.CheckEnabled([]string{"github", "builtin"}); err != nil {
		t.Errorf("GitHub and the built-in list both on: %v", err)
	}
	if err := sources.Default.CheckEnabled([]string{"github", "linear"}); err == nil || !strings.Contains(err.Error(), "linear") {
		t.Errorf("an unknown source: err = %v, want it named", err)
	}
}

// Each source owns the refs the router's own source does.
func TestRegisteredFormsAreTheRouters(t *testing.T) {
	t.Parallel()
	refs := []string{"#1", "#12", "#012", "#0", "#1234567890", "mp-1a2b3c", "ENG-12", "docs", "", "#", "-x", "a b"}
	gh, _ := sources.Default.Lookup("github")
	bi, _ := sources.Default.Lookup("builtin")
	for _, ref := range refs {
		if got, want := gh.Ref.Owns(ref), (route.GitHubIssues{}).Owns(ref); got != want {
			t.Errorf("github pattern Owns(%q) = %v, the source says %v", ref, got, want)
		}
		if got, want := bi.Ref.Owns(ref), (&route.Builtin{}).Owns(ref); got != want {
			t.Errorf("builtin pattern Owns(%q) = %v, the source says %v", ref, got, want)
		}
	}
}

func TestSourcesTakeNoOptionsYet(t *testing.T) {
	t.Parallel()
	for _, s := range sources.Default.All() {
		if _, err := s.New(map[string]string{"url": "x"}, nil, nil); err == nil {
			t.Errorf("%s: an option it doesn't have was accepted", s.Name())
		}
		if _, err := s.New(nil, map[string]string{"token": "x"}, nil); err == nil {
			t.Errorf("%s: a secret it doesn't keep was accepted", s.Name())
		}
	}
}
