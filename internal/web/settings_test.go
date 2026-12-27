package web

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/oauth"
	"github.com/mergepace/mergepace/internal/prchecks"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
)

// settingsSite runs Mergepace without sign-in (the operator edits
// everything) with the API on.
func settingsSite(t *testing.T) (*httptest.Server, *Server) {
	t.Helper()
	host := fakeHost(t)
	t.Cleanup(host.Close)
	client := &github.Client{BaseURL: host.URL, HTTP: host.Client()}
	cfg := config.Default()
	app, err := New(client, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	store, _ := lease.Open("")
	app.Settings = &settings.Store{Base: cfg}
	app.Router = &route.Router{Src: client, Leases: store, Config: cfg, ConfigFor: byName(app.Settings), Now: time.Now}
	app.APIToken = "tok"
	srv := serveApp(t, app)
	return srv, app
}

func sendForm(t *testing.T, c *http.Client, site string, v url.Values) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, site+"/r/"+v.Get("repo")+"/settings", strings.NewReader(v.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", site)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

func str(v any) string { s, _ := v.(string); return s }

// The tests below cover the wording fixes of #93 (web pages and connector
// answers); they live here because the issue's paths name this test file.

func authedDo(t *testing.T, method, u, body string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(method, u, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer tok")
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestUnreadableRepoStopsTrying(t *testing.T) {
	t.Parallel()

	srv, _ := settingsSite(t)
	code, body := get(t, http.DefaultClient, srv.URL+"/r/acme/gone/live")
	if code != 286 { // htmx stops polling on 286
		t.Fatalf("status %d, want 286", code)
	}
	if !strings.Contains(body, "Mergepace can&#39;t read acme/gone. Check the name, and that the GITHUB_TOKEN has access to it.") {
		t.Fatalf("body: %s", body)
	}
	if strings.Contains(body, "try again") || strings.Contains(body, "Add an agent") {
		t.Fatalf("still offers to try again or to connect: %s", body)
	}
	// A readable repository keeps its usual page.
	if code, body := get(t, http.DefaultClient, srv.URL+"/r/acme/app/live"); code != http.StatusOK || !strings.Contains(body, "Working now") {
		t.Fatalf("acme/app live: %d %s", code, body)
	}
}

func TestCantRead(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		err  error
		want bool
	}{
		{&route.HostError{Err: &github.Error{Status: 404}}, true},
		{&github.Error{Status: 403, Body: `{"message":"Resource not accessible by integration"}`}, true},
		{&github.Error{Status: 403, Body: `{"message":"API rate limit exceeded"}`}, false},
		{&github.Error{Status: 502}, false},
		{context.DeadlineExceeded, false},
		{ghapp.ErrNotInstalled, true},
		{fmt.Errorf("token for acme/gone: %w", ghapp.ErrNotInstalled), true},
	} {
		if got := cantRead(c.err); got != c.want {
			t.Errorf("cantRead(%v) = %v, want %v", c.err, got, c.want)
		}
	}
}

func TestHomeWithoutTheApp(t *testing.T) {
	t.Parallel()

	srv, _ := settingsSite(t)
	code, body := get(t, http.DefaultClient, srv.URL+"/")
	if code != http.StatusOK || !strings.Contains(body, "Type a repository your GITHUB_TOKEN can read.") || strings.Contains(body, "GitHub App") {
		t.Fatalf("home without the app: %d %s", code, body)
	}
}

func TestNotFoundPages(t *testing.T) {
	t.Parallel()

	srv, _ := settingsSite(t)
	for _, path := range []string{"/nothing-here", "/replay/xyz", "/static/", "/r/acme/app/nope", "/r/acme/b%20d"} {
		code, body := get(t, http.DefaultClient, srv.URL+path)
		if code != http.StatusNotFound || !strings.Contains(body, "There&#39;s no page at this address.") || !strings.Contains(body, "Open a repository") {
			t.Errorf("%s: %d %.300s", path, code, body)
		}
	}
	if code, body := get(t, http.DefaultClient, srv.URL+"/static/app.css"); code != http.StatusOK || body == "" {
		t.Errorf("/static/app.css: %d", code)
	}
	code, body := authedDo(t, http.MethodGet, srv.URL+"/api/v1/nope", "")
	if code != http.StatusNotFound || !strings.Contains(body, `"error"`) {
		t.Errorf("/api/v1/nope: %d %s", code, body)
	}
	for _, path := range []string{"/mcp", "/mcp/", "/.well-known/oauth-protected-resource", "/.well-known/oauth-protected-resource/mcp"} {
		code, body = get(t, http.DefaultClient, srv.URL+path)
		if code != http.StatusNotFound || !strings.Contains(body, "The connector is off on this server") {
			t.Errorf("%s with the connector off: %d %s", path, code, body)
		}
	}
}

// An API address used with the wrong method answers JSON 405 with Allow,
// not "nothing at this address"; an unknown address is still a JSON 404.
func TestAPIWrongMethod(t *testing.T) {
	t.Parallel()

	srv, _ := settingsSite(t)
	cases := []struct{ method, path, allow string }{
		{http.MethodGet, "/api/v1/next", "POST"},
		{http.MethodDelete, "/api/v1/leases", "GET"},
		{http.MethodPost, "/api/v1/leases", "GET"},
		{http.MethodPut, "/api/v1/approve", "POST"},
	}
	for _, c := range cases {
		req, _ := http.NewRequest(c.method, srv.URL+c.path, nil)
		req.Header.Set("Authorization", "Bearer tok")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusMethodNotAllowed || resp.Header.Get("Allow") != c.allow ||
			!strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json") ||
			!strings.Contains(string(b), "Use "+c.allow+" for this address.") {
			t.Errorf("%s %s: %d Allow %q %q %s", c.method, c.path, resp.StatusCode, resp.Header.Get("Allow"), resp.Header.Get("Content-Type"), b)
		}
	}
	code, body := authedDo(t, http.MethodPost, srv.URL+"/api/v1/nope", "")
	if code != http.StatusNotFound || !strings.Contains(body, "nothing at this address") {
		t.Errorf("POST /api/v1/nope: %d %s", code, body)
	}
}

func TestNotFoundWithSignIn(t *testing.T) {
	t.Parallel()

	site, _ := signinServer(t)
	c := noFollow()
	// An API client has no session: an unknown API address still answers
	// JSON 404, not a trip to the sign-in page.
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		req, _ := http.NewRequest(method, site.URL+"/api/v1/nope", nil)
		req.Header.Set("Authorization", "Bearer tok")
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound || !strings.Contains(string(b), `"error"`) ||
			!strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json") {
			t.Errorf("%s /api/v1/nope without a session: %d %q %s", method, resp.StatusCode, resp.Header.Get("Content-Type"), b)
		}
	}
	// A wrong method on an API address is a JSON 405 here too.
	req, _ := http.NewRequest(http.MethodGet, site.URL+"/api/v1/next", nil)
	resp0, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp0.Body.Close()
	if resp0.StatusCode != http.StatusMethodNotAllowed || resp0.Header.Get("Allow") != "POST" ||
		!strings.HasPrefix(resp0.Header.Get("Content-Type"), "application/json") {
		t.Errorf("GET /api/v1/next without a session: %d Allow %q", resp0.StatusCode, resp0.Header.Get("Allow"))
	}
	// An unknown page without a session still goes to sign-in.
	resp, err := c.Get(site.URL + "/nothing-here")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound || !strings.HasPrefix(resp.Header.Get("Location"), "/login?next=") {
		t.Errorf("/nothing-here without a session: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
}

func TestAPIAnswersMatchTheConnector(t *testing.T) {
	t.Parallel()

	srv, _ := settingsSite(t)
	long := strings.Repeat("a", maxAgentName+1)
	code, body := authedDo(t, http.MethodPost, srv.URL+"/api/v1/next", `{"repo":"acme/app","agent":"`+long+`"}`)
	if code != http.StatusUnprocessableEntity || !strings.Contains(body, "1 to 60 characters") {
		t.Fatalf("long agent name: %d %s", code, body)
	}
	code, _ = authedDo(t, http.MethodPost, srv.URL+"/api/v1/next", `{"repo":"acme/app","agent":"`+long[:maxAgentName]+`"}`)
	if code != http.StatusOK {
		t.Fatalf("a %d-character name: %d", maxAgentName, code)
	}
	code, body = authedDo(t, http.MethodGet, srv.URL+"/api/v1/leases?repo=not-a-repo", "")
	if code != http.StatusUnprocessableEntity || !strings.Contains(body, "owner/name") {
		t.Fatalf("leases with a bad repo: %d %s", code, body)
	}
}

func TestToolsWithoutAgentUseTheLastRepo(t *testing.T) {
	t.Parallel()

	_, app := connectorApp(t, "write")
	ctx := context.WithValue(context.Background(), mcpUserKey{}, &oauth.User{Login: "octo", ID: 1})
	if _, err := app.pickRepo(ctx, "acme/app", "builder-1", true); err != nil {
		t.Fatal(err)
	}
	// can_merge and repo_status pass no agent name.
	app.permMu.Lock()
	got := app.lastMCP["1/"]
	app.permMu.Unlock()
	if got != "acme/app" {
		t.Fatalf("remembered %q for the login, want acme/app", got)
	}
	repo, err := app.pickRepo(ctx, "", "", false)
	if err != nil || repo != "acme/app" {
		t.Fatalf("pickRepo without agent: %q %v", repo, err)
	}
}

// A tool with an agent name never borrows another session's repository:
// with two repositories to choose from, a new agent must say which.
func TestNewAgentMustPickARepo(t *testing.T) {
	t.Parallel()

	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/app/installations":
			io.WriteString(w, `[{"id":7}]`)
		case "/app/installations/7/access_tokens":
			io.WriteString(w, `{"token":"ghs_x","expires_at":"2099-01-01T00:00:00Z"}`)
		case "/installation/repositories":
			io.WriteString(w, `{"repositories":[{"full_name":"acme/app"},{"full_name":"acme/web"}]}`)
		case "/repos/acme/app/installation", "/repos/acme/web/installation":
			io.WriteString(w, `{"id":7}`)
		case "/repos/acme/app/collaborators/octo/permission", "/repos/acme/web/collaborators/octo/permission":
			io.WriteString(w, `{"permission":"write","user":{"id":1}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(gh.Close)
	key := testAppKey(t)

	_, app := connectorApp(t, "write")
	app.App = ghapp.New(1, key, gh.URL)
	app.App.HTTP = githubtest.HTTP(gh)
	app.GitHub = &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh), RepoToken: app.App.RepoToken}
	ctx := context.WithValue(context.Background(), mcpUserKey{}, &oauth.User{Login: "octo", ID: 1})

	if _, err := app.pickRepo(ctx, "acme/app", "octo/builder-1", true); err != nil {
		t.Fatal(err)
	}
	// The same agent keeps its repository.
	if repo, err := app.pickRepo(ctx, "", "octo/builder-1", true); err != nil || repo != "acme/app" {
		t.Fatalf("builder-1 again: %q %v", repo, err)
	}
	// A new agent must say which one.
	repo, err := app.pickRepo(ctx, "", "octo/builder-2", true)
	if err == nil || !strings.Contains(err.Error(), "Say which repository") {
		t.Fatalf("new agent without repo: %q %v, want \"Say which repository\"", repo, err)
	}
	// Tools without an agent name still use the last repository.
	if repo, err := app.pickRepo(ctx, "", "", false); err != nil || repo != "acme/app" {
		t.Fatalf("no agent name: %q %v", repo, err)
	}
}

// The "nothing here" page lists the person's repositories, so a folder
// under /static/ must not show it before sign-in (password mode, or no
// password on a foreign Host).
func TestStaticFolderNeedsSignIn(t *testing.T) {
	t.Parallel()

	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/app/installations":
			io.WriteString(w, `[{"id":7}]`)
		case "/app/installations/7/access_tokens":
			io.WriteString(w, `{"token":"ghs_x","expires_at":"2099-01-01T00:00:00Z"}`)
		case "/installation/repositories":
			io.WriteString(w, `{"repositories":[{"full_name":"secret-org/private-repo"}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(gh.Close)
	key := testAppKey(t)

	s, srv, _ := pwServer(t)
	s.App = ghapp.New(99, key, gh.URL)
	s.App.HTTP = githubtest.HTTP(gh)
	// The fake app does list the repository (so the test can catch a leak).
	if repos, err := s.App.InstalledRepos(context.Background()); err != nil || len(repos) != 1 {
		t.Fatalf("fake app repositories: %v %v", repos, err)
	}
	for _, path := range []string{"/static/", "/static/css/", "/nothing-here"} {
		code, body := get(t, srv.Client(), srv.URL+path)
		if strings.Contains(body, "secret-org/private-repo") || code != http.StatusUnauthorized {
			t.Errorf("GET %s without the password: %d, repository shown: %v", path, code, strings.Contains(body, "secret-org"))
		}
	}

	// No password: only localhost gets pages.
	s.UIToken = ""
	for _, path := range []string{"/static/", "/nothing-here"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Host = "evil.example"
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden || strings.Contains(rec.Body.String(), "secret-org/private-repo") {
			t.Errorf("GET %s at a foreign Host: %d, repository shown: %v", path, rec.Code, strings.Contains(rec.Body.String(), "secret-org"))
		}
	}
	// At localhost the page still answers 404 with the list (that's the operator).
	req := httptest.NewRequest(http.MethodGet, "/static/", nil)
	req.Host = "localhost:7070"
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "secret-org/private-repo") {
		t.Errorf("GET /static/ at localhost: %d %s", rec.Code, rec.Body.String())
	}
}

// oneAtATimePost posts a change to Rules › One pull request at a time with
// the version the page shows now; confirm is "Use it"'s value.
func oneAtATimePost(t *testing.T, c *http.Client, site, action, path, confirm string) (int, string) {
	t.Helper()
	_, page := get(t, c, site+"/r/acme/app/rules?open=more")
	i := strings.Index(page, `id="more-one-at-a-time"`)
	if i < 0 {
		t.Fatalf("no One pull request at a time fold:\n%s", page)
	}
	v := url.Values{"repo": {"acme/app"}, "action": {action}, "path": {path}, "v": {fieldAfter(page[i:], `name="v" value="`, `"`)}}
	if confirm != "" {
		v.Set("confirm", confirm)
	}
	resp, body := sendForm(t, c, site, v)
	return resp.StatusCode, body
}

// oneAtATimeSaved is the list saved at the repository's level, and whether
// one is set there.
func oneAtATimeSaved(fl *fakeLevels) ([]string, bool) {
	fl.mu.Lock()
	defer fl.mu.Unlock()
	if fl.repo == nil {
		return nil, false
	}
	e := fl.repo.Level.Settings[levels.OneAtATime]
	l, _ := e.Value.([]string)
	return l, e.IsSet()
}

// The server's file's list is the server's level value, with its lock.
func TestOneAtATimeServerLevel(t *testing.T) {
	t.Parallel()
	cfg := config.Default()
	if _, ok := serverLevelOf(cfg).Settings[levels.OneAtATime]; ok {
		t.Fatal("an empty list is set at the server")
	}
	cfg.Routing.OneAtATime = []string{"go.sum"}
	e := serverLevelOf(cfg).Settings[levels.OneAtATime]
	if l, _ := e.Value.([]string); !slices.Equal(l, []string{"go.sum"}) || e.Lock != "" {
		t.Fatalf("server level %+v", e)
	}
	cfg.Lock.Modes = map[string]string{"routing.one_at_a_time": config.LockStricter}
	if e := serverLevelOf(cfg).Settings[levels.OneAtATime]; e.Lock != levels.Stricter {
		t.Fatalf("lock: %+v, want stricter", e)
	}
}

// firstPost posts a change to Rules › Handed out first.
func firstPost(t *testing.T, c *http.Client, site, action, ref string) (int, string) {
	t.Helper()
	resp, body := sendForm(t, c, site, url.Values{"repo": {"acme/app"}, "action": {action}, "ref": {ref}})
	return resp.StatusCode, body
}

// Work › Handed out first: empty by default; adding a task saves at once
// for 7 days and next_task's settings carry it; adding it again changes
// nothing; a bare number is written "#12"; removing it saves at once; a
// ref Mergepace can't use saves nothing; at most 10 tasks.
func TestFirstFoldSaves(t *testing.T) {
	t.Parallel()
	site, app := settingsSite(t)
	c := noFollow()
	if _, _, panel := panelHX(t, c, site.URL, http.MethodGet, "/r/acme/app/panel/z_first", nil); !strings.Contains(panel, "None: tasks go in the usual order.") || !strings.Contains(panel, `name="`+firstRef+`"`) {
		t.Fatalf("default panel:\n%s", panel)
	}
	code, body := firstPost(t, c, site.URL, firstAdd, "12")
	if code != http.StatusOK || !strings.Contains(body, "#12 is handed out first until") {
		t.Fatalf("add: %d\n%s", code, body)
	}
	cfg, err := app.Settings.Config("acme/app"), error(nil)
	if err != nil || len(cfg.Routing.First) != 1 || cfg.Routing.First[0].Ref != "#12" {
		t.Fatalf("in force for next_task: %+v, %v", cfg.Routing.First, err)
	}
	if d := cfg.Routing.First[0].Until.Sub(app.Now()); d < 6*24*time.Hour || d > 7*24*time.Hour+time.Minute {
		t.Errorf("ends in %v, want 7 days", d)
	}
	if _, body := firstPost(t, c, site.URL, firstAdd, "#12"); !strings.Contains(body, "Nothing changed.") {
		t.Errorf("adding it again:\n%s", body)
	}
	if code, body := firstPost(t, c, site.URL, firstAdd, "bad ref!"); code != http.StatusUnprocessableEntity || !strings.Contains(body, "Nothing was saved") {
		t.Errorf("bad ref: %d\n%s", code, body)
	}
	for i := 1; i < config.MaxFirst; i++ {
		if code, body := firstPost(t, c, site.URL, firstAdd, "LIN-"+strconv.Itoa(i)); code != http.StatusOK {
			t.Fatalf("add %d: %d\n%s", i, code, body)
		}
	}
	if code, body := firstPost(t, c, site.URL, firstAdd, "LIN-99"); code != http.StatusUnprocessableEntity || !strings.Contains(body, "at most 10 tasks") {
		t.Errorf("11th task: %d\n%s", code, body)
	}
	if code, body := firstPost(t, c, site.URL, firstRemove, "#12"); code != http.StatusOK || !strings.Contains(body, "#12 is no longer handed out first.") {
		t.Fatalf("remove: %d\n%s", code, body)
	}
	if cfg := app.Settings.Config("acme/app"); len(cfg.Routing.First) != config.MaxFirst-1 {
		t.Errorf("after the removal: %+v", cfg.Routing.First)
	}
}

// Only an admin may change the list, asked fresh with the code host:
// someone with write access is refused and nothing is saved.
func TestFirstFoldNeedsAdmin(t *testing.T) {
	t.Parallel()
	srv, app, h, c := signedInMergeSite(t)
	h.mu.Lock()
	h.octo = "write"
	h.mu.Unlock()
	code, body := firstPost(t, c, srv.URL, firstAdd, "12")
	if code != http.StatusForbidden || !strings.Contains(body, "Only the repository&#39;s admins can change its settings.") {
		t.Fatalf("not an admin: %d\n%s", code, body)
	}
	if st := app.Settings.For("acme/app"); len(st.First) != 0 {
		t.Fatalf("saved %+v after a refusal", st.First)
	}
}

// A task's suggested branch that has a push from before the claim and no
// open pull request was left by an earlier run: the answer names the next
// free <branch>-N instead, from the saved pushes alone (#4220). The
// task's own pull request's branch, a push since the claim (the
// claimer's own) and a store that can't be read leave it as it was.
func TestTaskBranchPassesOverLeftBranches(t *testing.T) {
	t.Parallel()
	granted := time.Date(2026, 11, 24, 21, 0, 0, 0, time.UTC)
	const b = "fix/4220-a-builder-s-push-is-refused-when-an"
	res := route.Result{Status: route.Assigned, Task: &route.Task{Ref: "#4220", Title: "Bug: a builder's push is refused when an earlier run left the task's branch without a pull request", Paths: []string{"a.go"}},
		Lease: &lease.Lease{ID: "l1", Granted: granted}}
	pushes := &fakeBranchPushes{}
	s := &Server{Settings: &settings.Store{Base: config.Default()}, BranchPushes: pushes, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	if got := s.branchOf("acme/app", res); got != b {
		t.Fatalf("no saved push: branch = %q, want %q", got, b)
	}
	ctx := context.Background()
	_ = pushes.SaveBranchPush(ctx, "Acme/App", b, granted.Add(-time.Hour))
	if got := s.branchOf("acme/app", res); got != b+"-2" {
		t.Errorf("left branch: branch = %q, want %q", got, b+"-2")
	}
	if got := s.instructions("acme/app", res); !strings.Contains(got, "on a branch named "+b+"-2,") {
		t.Errorf("instructions don't name the free branch: %q", got)
	}
	_ = pushes.SaveBranchPush(ctx, "acme/app", b+"-2", granted.Add(-time.Minute))
	if got := s.branchOf("acme/app", res); got != b+"-3" {
		t.Errorf("two left branches: branch = %q, want %q", got, b+"-3")
	}
	// The claimer's own push, since the claim, keeps its branch.
	_ = pushes.SaveBranchPush(ctx, "acme/app", b+"-3", granted.Add(time.Minute))
	if got := s.branchOf("acme/app", res); got != b+"-3" {
		t.Errorf("own push since the claim: branch = %q, want %q", got, b+"-3")
	}
	// The task's own open pull request keeps its branch as is.
	own := res
	own.Own = &route.OwnPull{Number: 9, Branch: b}
	if got := s.branchOf("acme/app", own); got != b {
		t.Errorf("own pull request: branch = %q, want %q", got, b)
	}
	// Saved pushes that can't be read: the branch as it would be.
	pushes.mu.Lock()
	pushes.fail = true
	pushes.mu.Unlock()
	if got := s.branchOf("acme/app", res); got != b {
		t.Errorf("store down: branch = %q, want %q", got, b)
	}
	// Without a database, as before.
	if got := (&Server{Settings: &settings.Store{Base: config.Default()}}).branchOf("acme/app", res); got != b {
		t.Errorf("no store: branch = %q", got)
	}
}

// freeBranch passes over branches pushed to before the claim, but not one
// an open pull request uses, and stops after maxBranchTries.
func TestFreeBranch(t *testing.T) {
	t.Parallel()
	granted := time.Date(2026, 11, 24, 21, 0, 0, 0, time.UTC)
	before := granted.Add(-time.Hour)
	pushes := map[string]time.Time{"b": before, "b-2": before}
	if got := freeBranch("b", pushes, granted, nil); got != "b-3" {
		t.Errorf("free = %q, want b-3", got)
	}
	if got := freeBranch("b", pushes, granted, map[string]bool{"b": true}); got != "b" {
		t.Errorf("open pull request on b: free = %q, want b", got)
	}
	if got := freeBranch("b", pushes, granted, map[string]bool{"b-2": true}); got != "b-2" {
		t.Errorf("open pull request on b-2: free = %q, want b-2", got)
	}
	if got := freeBranch("b", map[string]time.Time{"b": granted}, granted, nil); got != "b" {
		t.Errorf("pushed as the claim was granted: free = %q, want b", got)
	}
	all := map[string]time.Time{"b": before}
	for n := 2; n <= maxBranchTries+5; n++ {
		all["b-"+strconv.Itoa(n)] = before
	}
	if got, want := freeBranch("b", all, granted, nil), "b-"+strconv.Itoa(maxBranchTries+1); got != want {
		t.Errorf("every branch taken: free = %q, want %q", got, want)
	}
}

// merge.auto_revert (#5306) set at a level reaches the rules in force: an
// organization's on is on for its repositories, the server's (off) when no
// level sets it, and a repository can't turn it on under an organization's
// "only stricter" off.
func TestEffectiveConfigAutoRevert(t *testing.T) {
	t.Parallel()
	cfg := config.Default()
	server := serverLevelOf(cfg)
	orgRef := levels.Ref{Kind: levels.Org, ID: "acme", Name: "acme"}
	repoRef := levels.Ref{Kind: levels.Repo, ID: "acme/app", Name: "acme/app"}
	for _, c := range []struct {
		name  string
		chain levels.Chain
		want  bool
	}{
		{"no level sets it", levels.Chain{}, false},
		{"organization turns it on", levels.Chain{Org: &levels.Level{Ref: orgRef, Settings: map[levels.Setting]levels.Entry{levels.AutoRevert: {Value: true}}}}, true},
		{"stricter off above keeps it off", levels.Chain{
			Org:  &levels.Level{Ref: orgRef, Settings: map[levels.Setting]levels.Entry{levels.AutoRevert: {Value: false, Lock: levels.Stricter}}},
			Repo: &levels.Level{Ref: repoRef, Settings: map[levels.Setting]levels.Entry{levels.AutoRevert: {Value: true}}}}, false},
	} {
		eff, err := levels.Resolve(c.chain, server)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		out, _, err := effectiveConfig(cfg, eff)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got := out.Merge.AutoRevertOn(); got != c.want {
			t.Errorf("%s: auto-revert %v, want %v", c.name, got, c.want)
		}
	}
}

// The checklist in force is the levels' over the server's: an old saved row
// never brings a line back that a level no longer sets.
func TestEffectiveConfigChecklist(t *testing.T) {
	t.Parallel()
	on, off := true, false
	server := config.Default()
	server.PRChecklist.Docs = &off
	row := server
	row.PRChecklist = prchecks.Settings{Tests: &off, Docs: &on}
	for name, c := range map[string]struct {
		repo        *levels.Level
		tests, docs bool
	}{
		"no level sets it": {nil, true, false},
		"the repository does": {&levels.Level{Ref: levels.Ref{Kind: levels.Repo, ID: "r"}, Settings: map[levels.Setting]levels.Entry{
			levels.PRChecklist: {Value: prchecks.Settings{Tests: &off}}}}, false, false},
	} {
		eff, err := levels.Resolve(levels.Chain{Repo: c.repo}, serverLevelOf(server))
		if err != nil {
			t.Fatal(err)
		}
		out, _, err := effectiveConfig(row, eff)
		if got := out.PRChecklistInForce(); err != nil || got.Tests != c.tests || got.Docs != c.docs {
			t.Errorf("%s: %+v %v", name, got, err)
		}
	}
}

// qa, qa_url and security in force for a repository (#5348): the server's
// file, then the levels, a stricter "off" above keeping a repository's
// "daily" off, and an organization's app address inherited.
func TestEffectiveConfigQAAndSecurity(t *testing.T) {
	t.Parallel()
	cfg := config.Default()
	cfg.Security = config.SecurityWeekly
	server := serverLevelOf(cfg)
	orgRef := levels.Ref{Kind: levels.Org, ID: "acme", Name: "acme"}
	repoRef := levels.Ref{Kind: levels.Repo, ID: "acme/app", Name: "acme/app"}
	for _, c := range []struct {
		name              string
		chain             levels.Chain
		qa, url, security string
	}{
		{"no level sets them", levels.Chain{}, config.QAOff, "", config.SecurityWeekly},
		{"repository turns them on", levels.Chain{Repo: &levels.Level{Ref: repoRef, Settings: map[levels.Setting]levels.Entry{
			levels.QA: {Value: config.QADaily}, levels.Security: {Value: config.SecurityRiskyMerges}}}}, config.QADaily, "", config.SecurityRiskyMerges},
		{"stricter off above keeps them off", levels.Chain{
			Org: &levels.Level{Ref: orgRef, Settings: map[levels.Setting]levels.Entry{
				levels.QA: {Value: config.QAOff, Lock: levels.Stricter}, levels.Security: {Value: config.SecurityOff, Lock: levels.Stricter}}},
			Repo: &levels.Level{Ref: repoRef, Settings: map[levels.Setting]levels.Entry{
				levels.QA: {Value: config.QADaily}, levels.Security: {Value: config.SecurityRiskyMerges}}}}, config.QAOff, "", config.SecurityOff},
		{"organization's app address", levels.Chain{Org: &levels.Level{Ref: orgRef, Settings: map[levels.Setting]levels.Entry{
			levels.QAURL: {Value: "https://staging.example.com/"}}}}, config.QAOff, "https://staging.example.com/", config.SecurityWeekly},
	} {
		eff, err := levels.Resolve(c.chain, server)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		out, _, err := effectiveConfig(cfg, eff)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if out.QALevel() != c.qa || out.QAAddress() != c.url || out.SecurityLevel() != c.security {
			t.Errorf("%s: %q %q %q, want %q %q %q", c.name, out.QALevel(), out.QAAddress(), out.SecurityLevel(), c.qa, c.url, c.security)
		}
	}
}

// triage in force for a repository (#5594): the server's file, then the
// levels, with a stricter "off" above keeping a repository's "on" off.
func TestEffectiveConfigTriage(t *testing.T) {
	t.Parallel()
	cfg := config.Default()
	orgRef := levels.Ref{Kind: levels.Org, ID: "acme", Name: "acme"}
	repoRef := levels.Ref{Kind: levels.Repo, ID: "acme/app", Name: "acme/app"}
	repoOn := &levels.Level{Ref: repoRef, Settings: map[levels.Setting]levels.Entry{levels.Triage: {Value: config.TriageOn}}}
	for _, c := range []struct {
		name   string
		server string
		chain  levels.Chain
		want   string
	}{
		{"no level sets it", config.TriageOff, levels.Chain{}, config.TriageOff},
		{"the server's file turns it on", config.TriageOn, levels.Chain{}, config.TriageOn},
		{"repository turns it on", config.TriageOff, levels.Chain{Repo: repoOn}, config.TriageOn},
		{"stricter off above keeps it off", config.TriageOn, levels.Chain{
			Org:  &levels.Level{Ref: orgRef, Settings: map[levels.Setting]levels.Entry{levels.Triage: {Value: config.TriageOff, Lock: levels.Stricter}}},
			Repo: repoOn}, config.TriageOff},
	} {
		cfg.Triage = c.server
		eff, err := levels.Resolve(c.chain, serverLevelOf(cfg))
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		out, _, err := effectiveConfig(cfg, eff)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if out.TriageLevel() != c.want || out.TriageDailyStarts() != config.DefaultTriageDaily {
			t.Errorf("%s: %q, %d, want %q, 4", c.name, out.TriageLevel(), out.TriageDailyStarts(), c.want)
		}
	}
}

// goodForm is what the old Rules page's settings form sent: a post of it
// now saves nothing (TestOldRulesPostsSaveNothing).
func goodForm() url.Values {
	return url.Values{"repo": {"acme/app"}, "action": {"save"}, "label": {"ready"},
		"target_merge_hours": {"1.5"}, "claim_minutes": {"45"}, "instructions": {"Do {task} in {repo}, then stop."}}
}
