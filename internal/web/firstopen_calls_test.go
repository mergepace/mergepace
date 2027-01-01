package web

import (
	"context"
	"net/http"
	"slices"
	"sync"
	"testing"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/github"
)

// countedGitHub is fakeGitHub with each request counted by path.
type countedGitHub struct {
	mu    sync.Mutex
	calls map[string]int
}

func (c *countedGitHub) n(path string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls[path]
}

// firstOpenApp is an app against a counted fakeGitHub, with a router and
// the webhook secret s3cret.
func firstOpenApp(t *testing.T) (*webTest, *countedGitHub) {
	t.Helper()
	inner := fakeGitHub(t)
	t.Cleanup(inner.Close)
	counted := &countedGitHub{calls: map[string]int{}}
	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		counted.mu.Lock()
		counted.calls[r.URL.Path]++
		counted.mu.Unlock()
		inner.Config.Handler.ServeHTTP(w, r)
	}))
	t.Cleanup(gh.Close)
	w := newWebTest(t, withGitHub(gh), withQuietReports(), withTokens(), withServer(func(s *Server) { s.WebhookSecret = "s3cret" }))
	return w, counted
}

// The first open of Today asks GitHub about the repository once: the
// page's parts share one read instead of each asking (#1832; before, 4
// here and 8 on a server with the app).
func TestFirstOpenCallsAskTheRepositoryOnce(t *testing.T) {
	t.Parallel()
	w, gh := firstOpenApp(t)
	if code, _ := get(t, http.DefaultClient, w.Srv.URL+"/r/acme/app/today"); code != http.StatusOK {
		t.Fatalf("Today: %d", code)
	}
	settleBackground(t, w.App)
	if n := gh.n("/repos/acme/app"); n != 1 {
		t.Fatalf("the first open of Today asked for the repository %d times, want 1", n)
	}
}

// A repository event drops what pages share of it: the next page read asks
// GitHub again.
func TestFirstOpenCallsRepositoryEventDropsTheAnswer(t *testing.T) {
	t.Parallel()
	w, gh := firstOpenApp(t)
	get(t, http.DefaultClient, w.Srv.URL+"/r/acme/app/today")
	settleBackground(t, w.App)
	deliverOK(t, w.Srv.URL, "repository", `{"action":"edited","repository":{"full_name":"acme/app","default_branch":"trunk"}}`)
	settleBackground(t, w.App)
	before := gh.n("/repos/acme/app")
	if _, err := w.App.GitHub.GetRepo(github.ShareRecent(context.Background()), "acme", "app"); err != nil {
		t.Fatal(err)
	}
	if gh.n("/repos/acme/app") != before+1 {
		t.Fatal("after a repository event, a page read was answered from the answer kept before it")
	}
}

// forgetShared drops what each kind of event changes, and nothing for
// other events.
func TestFirstOpenCallsForgetShared(t *testing.T) {
	t.Parallel()
	rename := &webhookPayload{Repository: &webhookRepo{FullName: "acme/new"}, Changes: &repoChanges{}}
	rename.Changes.Repository = &struct {
		Name *struct {
			From string `json:"from"`
		} `json:"name"`
	}{Name: &struct {
		From string `json:"from"`
	}{From: "old"}}
	for _, c := range []struct {
		event string
		p     *webhookPayload
		want  []string
	}{
		{"repository", rename, []string{"acme/new@", "acme/old@"}},
		{"push", &webhookPayload{Repository: &webhookRepo{FullName: "acme/app"}, Ref: "refs/heads/dev"}, []string{"acme/app@dev"}},
		{"push", &webhookPayload{Repository: &webhookRepo{FullName: "acme/app"}, Ref: "refs/tags/v1"}, nil},
		{"installation_repositories", &webhookPayload{RepositoriesRemoved: []repoRef{{FullName: "acme/gone"}}}, []string{"acme/gone@"}},
		{"pull_request", &webhookPayload{Repository: &webhookRepo{FullName: "acme/app"}}, nil},
	} {
		f := &forgotten{}
		forgetShared(f, c.event, c.p)
		if !slices.Equal(f.got, c.want) {
			t.Errorf("%s: dropped %v, want %v", c.event, f.got, c.want)
		}
	}
}

type forgotten struct{ got []string }

func (f *forgotten) ForgetShared(owner, name, branch string) {
	f.got = append(f.got, owner+"/"+name+"@"+branch)
}
