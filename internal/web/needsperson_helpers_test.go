package web

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"html"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
)

// heldIssues: #50 reaches CI, #51 has no Paths line, #52's Paths line is
// read only in part, #53 is plain code.
const heldIssues = `[
{"number":50,"title":"CI tweak","body":"Paths: .github/workflows/ci.yml","author_association":"MEMBER"},
{"number":51,"title":"No paths","body":"Do it.","author_association":"MEMBER"},
{"number":52,"title":"Odd paths","body":"Paths: src/a.go and docs/AGENTS.md","author_association":"MEMBER"},
{"number":53,"title":"Plain","body":"Paths: web/app.ts","author_association":"MEMBER"}]`

// allowBook is the saved allows, as the database keeps them.
type allowBook struct {
	mu   sync.Mutex
	keys map[string]string // task → paths key
	by   map[string]string // task → who allowed it
	err  error             // answer saves with it
	// readErr answers reads with it.
	readErr error
}

func (b *allowBook) allow(_ context.Context, repo, task, key, by string, _ time.Time) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.err != nil {
		return b.err
	}
	if repo != "acme/app" {
		return errors.New("wrong repository " + repo)
	}
	b.keys[task], b.by[task] = key, by
	return nil
}

func (b *allowBook) read(_ context.Context, _ string, tasks []string) (map[string]string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.readErr != nil {
		return nil, b.readErr
	}
	out := map[string]string{}
	for _, t := range tasks {
		if k, ok := b.keys[t]; ok {
			out[t] = k
		}
	}
	return out, nil
}

func (b *allowBook) saved() map[string]string {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := map[string]string{}
	for k, v := range b.keys {
		out[k] = v + " by " + b.by[k]
	}
	return out
}

// heldSite is a signed-in site (as octo, with permission perm) whose
// repository has heldIssues as tasks and ideas at decide, and its saved
// allows.
func heldSite(t *testing.T, perm string) (*httptest.Server, *Server, *http.Client, *allowBook) {
	t.Helper()
	return taskSite(t, perm, heldIssues, config.IdeasDecide)
}

// taskSite is a signed-in site (as octo, with permission perm) whose
// repository has issues (issue numbers 50 to 59) as tasks and the ideas
// setting ideas, and its saved allows.
func taskSite(t *testing.T, perm, issues, ideas string) (*httptest.Server, *Server, *http.Client, *allowBook) {
	t.Helper()
	h := &prHost{files: `[]`, ci: "success", reviews: `[]`, comments: `[]`, perm: "write",
		statuses: `{"state":"pending","total_count":0}`}
	return taskSiteOn(t, h, perm, issues, ideas)
}

// taskSiteOn is taskSite with h answering the rest of GitHub (its pull
// request 42 included).
func taskSiteOn(t *testing.T, h *prHost, perm, issues, ideas string) (*httptest.Server, *Server, *http.Client, *allowBook) {
	t.Helper()
	h.octo = perm
	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/acme/app/issues" && strings.Contains(r.URL.Query().Get("labels"), "agent-ready") {
			io.WriteString(w, issues)
			return
		}
		if n, ok := strings.CutPrefix(r.URL.Path, "/repos/acme/app/issues/"); ok && len(n) == 2 && n >= "50" && n <= "59" { // read again before it is handed out
			io.WriteString(w, `{"number":`+n+`,"state":"open","labels":[{"name":"agent-ready"}]}`)
			return
		}
		h.serve(w, r)
	}))
	t.Cleanup(gh.Close)
	client := &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
	cfg := config.Default()
	cfg.Ideas = ideas
	app, err := New(client, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	book := &allowBook{keys: map[string]string{}, by: map[string]string{}}
	leases, _ := lease.Open("")
	app.Settings = &settings.Store{Base: cfg}
	app.Router = &route.Router{Src: client, Leases: leases, Config: cfg, ConfigFor: byName(app.Settings), Now: time.Now, TaskAllows: book.read}
	app.AllowTask = book.allow
	srv := httptest.NewServer(nil)
	t.Cleanup(srv.Close)
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	app.App = ghapp.New(99, key, gh.URL)
	app.App.HTTP = githubtest.HTTP(gh)
	a, err := auth.New(auth.Config{ClientID: "cid", ClientSecret: "sec", PublicURL: srv.URL, GitHubURL: gh.URL, APIURL: gh.URL, HTTP: githubtest.HTTP(gh)})
	if err != nil {
		t.Fatal(err)
	}
	app.Auth = a
	mountApp(t, srv, app)
	c, _ := signIn(t, srv, "good")
	return srv, app, c, book
}

// pressAllow posts the Allow form for task from origin.
func pressAllow(t *testing.T, c *http.Client, srv *httptest.Server, origin, task string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/r/acme/app/tasks/allow", strings.NewReader(url.Values{"task": {task}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", origin)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, html.UnescapeString(string(b))
}

// waitsFor is task's WaitsFor in the queue ("-" when it isn't listed).
func waitsFor(t *testing.T, app *Server, task string) string {
	t.Helper()
	q, err := app.Router.Queue(context.Background(), "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range q.Tasks {
		if x.Ref == task {
			return x.WaitsFor
		}
	}
	return "-"
}

const allowForm = `<form method="post" action="/r/acme/app/tasks/allow" hx-post="/r/acme/app/tasks/allow" hx-target="#live" hx-swap="innerHTML" hx-sync="this:drop" hx-include="#agents-seen[open] input[name=seen_open]" class="ui-act"><input type="hidden" name="task" value="`

// The Overview lists the held tasks from the queue (no agent asked for
// work yet) under "Needs you", each with why and, for a person with
// write access, one Allow button; a Paths line that can't be read gets no
// button and says to correct it.
