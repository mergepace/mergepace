package web

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"weak"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/mcp"
	"github.com/mergepace/mergepace/internal/oauth"
)

// removedAppHost plays the GitHub App's side: its name, and whether it is
// installed on acme/app (installed); other repositories have no
// installation.
func removedAppHost(t *testing.T, installed *atomic.Bool) *ghapp.App {
	return suspendedAppHost(t, installed, new(atomic.Bool))
}

// suspendedAppHost is removedAppHost whose installation can also be
// suspended: GitHub still finds it, but refuses to make tokens for it.
func suspendedAppHost(t *testing.T, installed, suspended *atomic.Bool) *ghapp.App {
	t.Helper()
	host := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/app":
			io.WriteString(w, `{"slug":"mergepace-x"}`)
		case r.URL.Path == "/repos/acme/app/installation" && installed.Load():
			io.WriteString(w, `{"id":5}`)
		case r.URL.Path == "/app/installations/5/access_tokens" && suspended.Load():
			http.Error(w, `{"message":"This installation has been suspended"}`, http.StatusForbidden)
		case r.URL.Path == "/app/installations/5/access_tokens":
			io.WriteString(w, `{"token":"ghs_x","expires_at":"2099-01-01T00:00:00Z"}`)
		default:
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
		}
	}))
	t.Cleanup(host.Close)
	key := testAppKey(t)
	return appAt(t, "https://api.github.com", host, key)
}

const removedCard = "Mergepace was removed from this repository"

// Each installation delivery marks or clears the repositories it names.
func TestRemovedFromWebhooks(t *testing.T) {
	t.Parallel()

	// GitHub confirms each change: the app reaches the repositories
	// (reached) or no longer does.
	var reached atomic.Bool
	host := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if reached.Load() && strings.HasPrefix(r.URL.Path, "/repos/acme/") {
			io.WriteString(w, `{"id":1,"full_name":"acme/app","default_branch":"main"}`)
			return
		}
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
	}))
	defer host.Close()
	app, err := New(&github.Client{BaseURL: host.URL, HTTP: githubtest.HTTP(host)}, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	app.pickerHost = &pickerFake{head: "h1"} // the found entries read no real host
	app.WebhookSecret = "s3cret"
	srv := serveApp(t, app)
	send := func(event, body string) {
		t.Helper()
		if code := deliver(t, srv.URL, event, body, sign("s3cret", body)); code != http.StatusNoContent {
			t.Fatalf("%s: %d", event, code)
		}
	}
	removed := func(repo string) bool { _, ok := app.removedAt(repo); return ok }

	at := time.Now().UTC().Format(time.RFC3339)
	for _, c := range []struct{ gone, back string }{
		{"deleted", "created"},
		{"suspend", "unsuspend"},
	} {
		reached.Store(false)
		send("installation", `{"action":"`+c.gone+`","installation":{"id":5,"suspended_at":"`+at+`"},"repositories":[{"full_name":"acme/app"},{"full_name":"acme/two"}]}`)
		if !removed("acme/app") || !removed("ACME/Two") {
			t.Fatalf("installation %s: not remembered", c.gone)
		}
		reached.Store(true)
		send("installation", `{"action":"`+c.back+`","installation":{"id":5},"repositories":[{"full_name":"acme/app"},{"full_name":"acme/two"}]}`)
		if removed("acme/app") || removed("acme/two") {
			t.Fatalf("installation %s: still remembered", c.back)
		}
	}

	reached.Store(false)
	send("installation_repositories", `{"action":"removed","installation":{"id":5},"repositories_removed":[{"full_name":"acme/app"}]}`)
	if !removed("acme/app") || removed("acme/two") {
		t.Fatal("installation_repositories removed: wrong repositories remembered")
	}
	reached.Store(true)
	send("installation_repositories", `{"action":"added","installation":{"id":5},"repositories_added":[{"full_name":"acme/app"}]}`)
	if removed("acme/app") {
		t.Fatal("installation_repositories added: still remembered")
	}

	// Other actions and junk names change nothing.
	send("installation", `{"action":"new_permissions_accepted","installation":{"id":5},"repositories":[{"full_name":"acme/app"}]}`)
	reached.Store(false)
	junk := `{"action":"removed","installation":{"id":5},"repositories_removed":[{"full_name":"not a repo"}]}`
	if code := deliver(t, srv.URL, "installation_repositories", junk, sign("s3cret", junk)); code != http.StatusOK {
		t.Fatalf("junk name: %d", code)
	}
	if removed("acme/app") || removed("not a repo") {
		t.Fatal("an unrelated delivery marked a repository")
	}
}

// A signed-in person who can still open the repository on GitHub sees
// only the header and the card on every repository page; anyone else gets
// the usual 404. Added back, the pages come back.
func TestRemovedPage(t *testing.T) {
	t.Parallel()

	site, _, app := signinApp(t)
	var installed atomic.Bool
	app.App = removedAppHost(t, &installed)
	app.markRemoved("acme/app")
	c, _ := signIn(t, site, "good")

	code, body := get(t, c, site.URL+"/r/acme/app/today")
	if code != http.StatusOK {
		t.Fatalf("overview: %d", code)
	}
	has(t, body, removedCard,
		"Someone uninstalled it on GitHub, or took this repository out of its list. Agents can't get tasks here until it's added back. Once it's uninstalled from every repository of this account or organization, Mergepace deletes what it keeps 30 days later, unless it's added back.",
		`href="https://github.com/apps/mergepace-x/installations/new"`, "Add it back on GitHub ↗",
		`<h1>Today</h1>`, `href="/r/acme/app/today" aria-current="page"`)
	lacks(t, mainOf(body), "Pause everything", "hx-get=", "kept for 30 days") // #2182: nothing is deleted when only this repository went

	for _, page := range []string{"/merging", "/rules"} { // the old address too
		if code, body = fetch(t, c, site.URL+"/r/acme/app"+page); code != http.StatusOK {
			t.Fatalf("%s: %d", page, code)
		}
		has(t, body, removedCard, `href="/r/acme/app/merging" aria-current="page"`)
	}
	for _, page := range []string{"/agents", "/knowledge", "/tasks"} {
		code, body = get(t, c, site.URL+"/r/acme/app"+page)
		if code != http.StatusOK {
			t.Fatalf("%s: %d", page, code)
		}
		has(t, body, removedCard, `href="/r/acme/app`+page+`" aria-current="page"`)
	}

	// A form or a part of a page changes nothing and isn't swapped in.
	req, _ := http.NewRequest(http.MethodPost, site.URL+"/r/acme/app/pause", strings.NewReader(""))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", site.URL)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(string(b), removedCard) {
		t.Fatalf("POST: %d", resp.StatusCode)
	}

	// Someone who can't open the repository on GitHub: the usual 404.
	app.markRemoved("other/secret")
	code, body = get(t, c, site.URL+"/r/other/secret/today")
	if code != http.StatusNotFound || strings.Contains(body, removedCard) {
		t.Fatalf("a repository the person can't open: %d", code)
	}
	// Nobody signed in: sent to sign in, nothing shown.
	resp, err = noFollow().Get(site.URL + "/r/acme/app")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("signed out: %d", resp.StatusCode)
	}

	// Added back, even when this copy missed the delivery.
	installed.Store(true)
	app.App.ForgetRepo("acme", "app")
	_, body = get(t, c, site.URL+"/r/acme/app/today")
	lacks(t, body, removedCard)
	if _, ok := app.removedAt("acme/app"); ok {
		t.Fatal("still remembered after the app answered for it")
	}
}

// After a restart nothing is remembered: the first "not installed" answer
// for a repository Mergepace recorded anything for brings the card back.
// A repository it never knew stays the usual 404.
func TestRemovedPageAfterRestart(t *testing.T) {
	t.Parallel()

	site, _, app := signinApp(t)
	var installed atomic.Bool
	app.App = removedAppHost(t, &installed)
	c, _ := signIn(t, site, "good")

	code, body := get(t, c, site.URL+"/r/acme/app/today")
	if code != http.StatusNotFound || strings.Contains(body, removedCard) {
		t.Fatalf("never known: %d", code)
	}
	if _, ok := app.removedAt("acme/app"); ok {
		t.Fatal("a repository never known was remembered as removed")
	}

	app.Events.Add(events.Event{At: time.Now(), Repo: "acme/app", Kind: events.PRMerged, PR: 3})
	code, body = get(t, c, site.URL+"/r/acme/app/today")
	if code != http.StatusOK || !strings.Contains(body, removedCard) {
		t.Fatalf("known before: %d", code)
	}
	if _, ok := app.removedAt("acme/app"); !ok {
		t.Fatal("not remembered after the app answered not installed")
	}
}

// When Mergepace can't tell whether it recorded anything for a repository
// (the saved log can't be read), the repository counts as never known:
// the usual 404, and no mark.
func TestRemovedPageCantTell(t *testing.T) {
	t.Parallel()

	site, _, app := signinApp(t)
	var installed atomic.Bool
	app.App = removedAppHost(t, &installed)
	failed := func(context.Context, string) (bool, error) { return false, errors.New("database down") }
	app.RepoHasEvents, app.RepoClaimed = failed, failed
	c, _ := signIn(t, site, "good")

	code, body := get(t, c, site.URL+"/r/acme/app/today")
	if code != http.StatusNotFound || strings.Contains(body, removedCard) {
		t.Fatalf("can't tell: %d", code)
	}
	if _, ok := app.removedAt("acme/app"); ok {
		t.Fatal("marked removed when it couldn't be told")
	}

	// A definite answer still shows the card.
	app.RepoClaimed = func(context.Context, string) (bool, error) { return true, nil }
	code, body = get(t, c, site.URL+"/r/acme/app/today")
	if code != http.StatusOK || !strings.Contains(body, removedCard) {
		t.Fatalf("claimed before: %d", code)
	}
}

// Without sign-in every page is open: the card shows while the app still
// answers "not installed", and goes once it is back.
func TestRemovedPageWithoutSignIn(t *testing.T) {
	t.Parallel()

	gh := fakeGitHub(t)
	defer gh.Close()
	app, err := New(&github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	var installed atomic.Bool
	app.App = removedAppHost(t, &installed)
	srv := serveApp(t, app)

	_, body := get(t, srv.Client(), srv.URL+"/r/acme/app/agents")
	lacks(t, body, removedCard) // not known as removed: nothing changes

	app.markRemoved("acme/app")
	_, body = get(t, srv.Client(), srv.URL+"/r/acme/app/agents")
	has(t, body, removedCard, `href="/r/acme/app/agents"`)

	installed.Store(true)
	app.App.ForgetRepo("acme", "app")
	_, body = get(t, srv.Client(), srv.URL+"/r/acme/app/agents")
	lacks(t, body, removedCard)
	if _, ok := app.removedAt("acme/app"); ok {
		t.Fatal("still remembered after the app answered for it")
	}
}

// next_task through an access key says in words that Mergepace was
// removed, and remembers it.
func TestRemovedNextTaskWithKey(t *testing.T) {
	t.Parallel()

	app, srv := tokenServer(t)
	var installed atomic.Bool
	app.App = removedAppHost(t, &installed)
	tok, _, _ := listed(t, app)(app.Tokens.Make("acme/app", "octo", time.Now()))
	code, body := call(t, "POST", srv.URL+"/api/v1/next", tok, `{"repo":"acme/app","agent":"a1"}`)
	if code != http.StatusForbidden || !strings.Contains(body, removedText) {
		t.Fatalf("next: %d %s", code, body)
	}
	// Other calls name the repository: the caller may not have.
	code, body = call(t, "POST", srv.URL+"/api/v1/renew", tok, `{"repo":"acme/app","agent":"a1","lease_id":"x"}`)
	if code != http.StatusForbidden || !strings.Contains(body, "Mergepace was removed from acme/app on GitHub") {
		t.Fatalf("renew: %d %s", code, body)
	}
	if _, ok := app.removedAt("acme/app"); !ok {
		t.Fatal("not remembered")
	}
}

// next_task through the server's own token reaches the router: its "not
// installed" is the same words, not a server error.
func TestRemovedNextTaskFromRouter(t *testing.T) {
	t.Parallel()

	app, srv := tokenServer(t)
	var installed atomic.Bool
	app.GitHub.RepoToken = removedAppHost(t, &installed).RepoToken // the router reads through it
	app.APIToken = "server-token"
	code, body := call(t, "POST", srv.URL+"/api/v1/next", "server-token", `{"repo":"acme/app","agent":"a1"}`)
	if code != http.StatusForbidden || !strings.Contains(body, removedText) {
		t.Fatalf("next: %d %s", code, body)
	}
	if _, ok := app.removedAt("acme/app"); !ok {
		t.Fatal("not remembered")
	}
}

// next_task through the connector reaches the router: when the router's
// read finds the app not installed, it says Mergepace was removed (not a
// server error), and remembers it (#1376).
func TestRemovedNextTaskFromRouterForConnector(t *testing.T) {
	t.Parallel()

	_, app := connectorApp(t, "write")
	var installed atomic.Bool
	// Access checks still find the app; the router's own reads don't.
	app.Router.Src = &github.Client{BaseURL: app.GitHub.BaseURL, HTTP: app.GitHub.HTTP, RepoToken: removedAppHost(t, &installed).RepoToken}
	octo := context.WithValue(context.Background(), mcpUserKey{}, &oauth.User{Login: "octo", ID: 1})
	var next func(context.Context, json.RawMessage) (any, error)
	for _, tl := range app.mcpTools(nil) {
		if tl.Name == "next_task" {
			next = tl.Call
		}
	}
	_, err := next(octo, json.RawMessage(`{"repo":"acme/app","agent":"b1"}`))
	var ue *mcp.UserError
	if !errors.As(err, &ue) || ue.Msg != removedText {
		t.Fatalf("next_task: %v, want %q", err, removedText)
	}
	if _, ok := app.removedAt("acme/app"); !ok {
		t.Fatal("not remembered")
	}
}

// The connector tells an account that worked in the repository before
// that Mergepace was removed; anyone else gets today's "can't see" text.
func TestRemovedNeedForConnector(t *testing.T) {
	t.Parallel()

	app, _ := tokenServer(t)
	var installed atomic.Bool
	app.App = removedAppHost(t, &installed)
	octo := context.WithValue(context.Background(), mcpUserKey{}, &oauth.User{Login: "octo", ID: 1})
	ana := context.WithValue(context.Background(), mcpUserKey{}, &oauth.User{Login: "ana", ID: 2})
	app.lastMCP = map[string]string{"1/b1": "acme/app"}

	var ue *mcp.UserError
	err := app.need(octo, "acme/app", true)
	if !errors.As(err, &ue) || strings.Contains(ue.Msg, removedText) {
		t.Fatalf("not known as removed yet: %v", err)
	}
	app.markRemoved("acme/app")
	if err := app.need(octo, "acme/app", true); !errors.As(err, &ue) || ue.Msg != removedText {
		t.Fatalf("worked there before: %v", err)
	}
	if err := app.need(ana, "acme/app", true); !errors.As(err, &ue) || strings.Contains(ue.Msg, removedText) {
		t.Fatalf("never worked there: %v", err)
	}
}

// The removed page is built once: it still shows with its header and
// card after an ordinary repository page has been served (html/template
// can't copy a page that has run).
func TestRemovedPageAfterOverview(t *testing.T) {
	t.Parallel()

	site, _, app := signinApp(t)
	var installed atomic.Bool
	installed.Store(true)
	app.App = removedAppHost(t, &installed)
	c, _ := signIn(t, site, "good")

	if code, body := get(t, c, site.URL+"/r/acme/app/today"); code != http.StatusOK || strings.Contains(body, removedCard) {
		t.Fatalf("installed: %d", code)
	}
	installed.Store(false)
	app.App.ForgetRepo("acme", "app")
	app.markRemoved("acme/app")
	code, body := get(t, c, site.URL+"/r/acme/app/today")
	if code != http.StatusOK {
		t.Fatalf("removed after an overview: %d %s", code, body)
	}
	has(t, body, removedCard, `<h1>Today</h1>`, "Add it back on GitHub ↗")
}

// A suspended installation is still found on GitHub: the suspension is
// kept until a token can be made again (or unsuspend arrives), so the
// pages and next_task keep saying Mergepace was removed.
func TestRemovedSuspended(t *testing.T) {
	t.Parallel()

	site, _, app := signinApp(t)
	var installed, suspended atomic.Bool
	installed.Store(true)
	suspended.Store(true)
	app.App = suspendedAppHost(t, &installed, &suspended)
	clk := newClock(time.Now()).set(app) // moved while a background host read reads it
	c, _ := signIn(t, site, "good")
	app.markSuspended("acme/app")

	for range 2 { // found each time, still suspended
		code, body := get(t, c, site.URL+"/r/acme/app/today")
		if code != http.StatusOK || !strings.Contains(body, removedCard) {
			t.Fatalf("page: %d", code)
		}
	}
	clk.add(2 * suspendedRecheck) // a token is tried again: refused
	if _, body := get(t, c, site.URL+"/r/acme/app/today"); !strings.Contains(body, removedCard) {
		t.Fatal("page after a refused token")
	}

	// Unsuspended, and this copy missed the delivery: the next token
	// made clears it.
	suspended.Store(false)
	clk.add(2 * suspendedRecheck)
	if _, body := get(t, c, site.URL+"/r/acme/app/today"); strings.Contains(body, removedCard) {
		t.Fatal("still removed after a token was made")
	}
	if _, ok := app.removedAt("acme/app"); ok {
		t.Fatal("still remembered")
	}
}

// next_task says Mergepace was removed while the installation is
// suspended, through a key, the server's token and the connector.
func TestRemovedSuspendedNextTask(t *testing.T) {
	t.Parallel()

	app, srv := tokenServer(t)
	var installed, suspended atomic.Bool
	installed.Store(true)
	suspended.Store(true)
	app.App = suspendedAppHost(t, &installed, &suspended)
	app.GitHub.RepoToken = app.App.RepoToken
	app.markSuspended("acme/app")

	tok, _, _ := listed(t, app)(app.Tokens.Make("acme/app", "octo", time.Now()))
	code, body := call(t, "POST", srv.URL+"/api/v1/next", tok, `{"repo":"acme/app","agent":"a1"}`)
	if code != http.StatusForbidden || !strings.Contains(body, removedText) {
		t.Fatalf("next with a key: %d %s", code, body)
	}
	app.APIToken = "server-token"
	code, body = call(t, "POST", srv.URL+"/api/v1/next", "server-token", `{"repo":"acme/app","agent":"a1"}`)
	if code != http.StatusForbidden || !strings.Contains(body, removedText) {
		t.Fatalf("next with the server token: %d %s", code, body)
	}
	octo := context.WithValue(context.Background(), mcpUserKey{}, &oauth.User{Login: "octo", ID: 1})
	app.lastMCP = map[string]string{"1/b1": "acme/app"}
	var ue *mcp.UserError
	if err := app.need(octo, "acme/app", true); !errors.As(err, &ue) || ue.Msg != removedText {
		t.Fatalf("connector: %v", err)
	}
	if _, ok := app.removedAt("acme/app"); !ok {
		t.Fatal("the suspension was forgotten")
	}
}

// Each Server keeps its own removals and its removed page (built by New
// like every page), so a Server marked removed is freed like any other
// and another Server doesn't see its marks (#1376).
func TestRemovedKeptOnTheServer(t *testing.T) {
	t.Parallel()

	newApp := func() *Server {
		app, err := New(&github.Client{BaseURL: "http://127.0.0.1:1"}, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
		if err != nil {
			t.Fatal(err)
		}
		return app
	}
	other := newApp()
	gone := func() weak.Pointer[Server] {
		app := newApp()
		if app.pageTemplates(removedPageName) == nil {
			t.Fatal("New didn't build the removed page")
		}
		app.markRemoved("acme/app")
		if _, ok := app.removedAt("acme/app"); !ok {
			t.Fatal("the removal wasn't kept")
		}
		return weak.Make(app)
	}()
	if _, ok := other.removedAt("acme/app"); ok {
		t.Fatal("another Server sees the removal")
	}
	for range 20 {
		runtime.GC()
		if gone.Value() == nil {
			return
		}
		runtime.Gosched()
	}
	t.Fatal("a Server that was marked is never freed")
}
