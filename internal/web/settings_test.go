package web

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agentrules"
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
	app.rulesFlights.keep = -1  // these tests change settings directly, not through a save (#4200)
	app.rulesWait = time.Minute // the first visit is the whole build: a slow runner must not get the quick fallback page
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

func goodForm() url.Values {
	return url.Values{"repo": {"acme/app"}, "action": {"save"}, "label": {"ready"},
		"target_merge_hours": {"1.5"}, "claim_minutes": {"45"}, "instructions": {"Do {task} in {repo}, then stop."}}
}

// sendSet posts one of the "Set for you" controls (action budget,
// most_agents or merges) with field=value and the version the page shows
// now; confirm sends "Use it".
func sendSet(t *testing.T, c *http.Client, site string, app *Server, action, field, value string, confirm bool) (*http.Response, string) {
	t.Helper()
	v := url.Values{"repo": {"acme/app"}, "action": {action}, field: {value}, "v": {setVersion(app.Settings.Config("acme/app"))}}
	if confirm {
		v.Set("confirm", "1")
	}
	return sendForm(t, c, site, v)
}

func TestSettingsChangeWhatAgentsGet(t *testing.T) {
	t.Parallel()

	site, app := settingsSite(t)
	c := noFollow()

	code, body := get(t, c, site.URL+"/r/acme/app/rules?open=more")
	if code != http.StatusOK || !strings.Contains(body, `value="agent-ready"`) || !strings.Contains(body, "Using the defaults") || !strings.Contains(body, `id="task-tiers"`) ||
		!strings.Contains(body, "no database") || formDisabled(body) {
		t.Fatalf("form: %d\n%s", code, body)
	}

	resp, _ := sendForm(t, c, site.URL, goodForm())
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/r/acme/app/rules?saved=settings#handout" {
		t.Fatalf("save: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	if _, body := get(t, c, site.URL+"/r/acme/app/rules?saved=settings#handout"); !strings.Contains(body, "Saved.") || !strings.Contains(body, `value="ready"`) {
		t.Fatalf("after save:\n%s", body)
	}
	// The budget is picked under "Set for you": more starts is looser,
	// so it asks first.
	resp, body = sendSet(t, c, site.URL, app, setBudget, "daily_starts", "70", false)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "Looser: up to 70 agent starts a day, instead of 24.") {
		t.Fatalf("budget up: %d\n%s", resp.StatusCode, body)
	}
	if got := routerCfg(t, app.Router, "acme/app").Pace.DailyStarts; got != 24 {
		t.Fatalf("saved before Use it: %d", got)
	}
	if resp, _ := sendSet(t, c, site.URL, app, setBudget, "daily_starts", "70", true); resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/r/acme/app/rules?saved=set#set-for-you" {
		t.Fatalf("budget, Use it: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	if _, body := get(t, c, site.URL+"/r/acme/app/rules?open=more"); !strings.Contains(body, "70 agent starts a day") || !strings.Contains(body, `href="/r/acme/app/agents?open=atonce"`) {
		t.Fatalf("starts a day not shown as saved:\n%s", body)
	}
	if got := routerCfg(t, app.Router, "acme/app").Pace.DailyStarts; got != 70 {
		t.Fatalf("starts a day %d, want 70", got)
	}
	if got := routerTTL(t, app.Router, "ACME/app"); got != 45*time.Minute {
		t.Fatalf("claim length %v, want 45m (names ignore case)", got)
	}
	start := time.Now()
	code, out := post(t, site.URL+"/api/v1/next", "tok", `{"repo":"acme/app","agent":"b1"}`)
	if code != http.StatusOK || out["status"] != "assigned" ||
		out["instructions"] != "Do #6 in acme/app, then stop. Your claim lasts 45 minutes: renew it about every 22 minutes while you work." {
		t.Fatalf("next: %d %v", code, out)
	}
	exp, _ := time.Parse(time.RFC3339Nano, out["lease"].(map[string]any)["expires"].(string))
	if d := exp.Sub(start); d < 44*time.Minute || d > 46*time.Minute {
		t.Fatalf("claim lasts %v, want 45m", d)
	}
	// Renewing uses the repository's claim length too.
	id := out["lease"].(map[string]any)["id"].(string)
	code, out = post(t, site.URL+"/api/v1/renew", "tok", `{"lease_id":"`+id+`"}`)
	exp, _ = time.Parse(time.RFC3339Nano, str(out["expires"]))
	if d := time.Until(exp); code != http.StatusOK || d < 44*time.Minute || d > 46*time.Minute {
		t.Fatalf("renew: %d %v (%v)", code, out, d)
	}
	// A task the agent chose gets the instructions as well.
	code, out = post(t, site.URL+"/api/v1/claim", "tok", `{"repo":"acme/app","agent":"b2","task":"tidy","paths":["docs/**"]}`)
	if code != http.StatusOK || !strings.HasPrefix(str(out["instructions"]), "Do tidy in acme/app") {
		t.Fatalf("claim: %d %v", code, out)
	}

	// Bad values are explained and nothing changes.
	bad := goodForm()
	bad.Set("claim_minutes", "x")
	resp, body = sendForm(t, c, site.URL, bad)
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "Type a whole number of claim minutes") {
		t.Fatalf("bad save: %d\n%s", resp.StatusCode, body)
	}
	for _, v := range []string{"0", "-3", "100001", "x"} {
		if resp, body := sendSet(t, c, site.URL, app, setBudget, "daily_starts", v, true); resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "must be from 1 to 100,000") {
			t.Fatalf("starts a day %q: %d", v, resp.StatusCode)
		}
	}
	for _, v := range []string{"two", "NaN", "Inf", ""} {
		bad = goodForm()
		bad.Set("target_merge_hours", v)
		if resp, _ := sendForm(t, c, site.URL, bad); resp.StatusCode != http.StatusUnprocessableEntity {
			t.Fatalf("hours %q: %d", v, resp.StatusCode)
		}
	}
	for _, label := range []string{"a\x00b", "a,b", "a\u202eb"} {
		bad = goodForm()
		bad.Set("label", label)
		if resp, _ := sendForm(t, c, site.URL, bad); resp.StatusCode != http.StatusUnprocessableEntity {
			t.Fatalf("label %q: %d", label, resp.StatusCode)
		}
	}
	if st, _ := app.Settings.Get("acme/app"); st.MinAgents != 1 || st.DailyStarts != 70 {
		t.Fatalf("a bad save changed the settings: %+v", st)
	}

	// Cross-site posts are refused.
	req, _ := http.NewRequest(http.MethodPost, site.URL+"/r/acme/app/settings", strings.NewReader(goodForm().Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "https://evil.example")
	if r, _ := c.Do(req); r.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-site save: %d", r.StatusCode)
	}

	// Back to the defaults: 24 starts a day instead of 70 loosens
	// nothing, so no "Looser:".
	resp, _ = sendForm(t, c, site.URL, url.Values{"repo": {"acme/app"}, "action": {"reset"}})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("reset: %d", resp.StatusCode)
	}
	if _, ok := app.Settings.Get("acme/app"); ok || routerTTL(t, app.Router, "acme/app") != 2*time.Hour {
		t.Fatal("reset didn't bring back the defaults")
	}

	// Until saved settings are read, nothing can be changed.
	app.SettingsReady = func() bool { return false }
	if _, body := get(t, c, site.URL+"/r/acme/app/rules?open=more"); !strings.Contains(body, "still loading") {
		t.Fatal("the page doesn't say settings are loading")
	}
	resp, body = sendForm(t, c, site.URL, goodForm())
	if resp.StatusCode != http.StatusServiceUnavailable || !strings.Contains(body, "Try again in a minute") {
		t.Fatalf("save while loading: %d", resp.StatusCode)
	}
	if _, ok := app.Settings.Get("acme/app"); ok {
		t.Fatal("saved while loading")
	}

}

func TestSettingsClearKeepsReferences(t *testing.T) {
	t.Parallel()

	site, app := settingsSite(t)
	c := noFollow()
	refs := []agentrules.Reference{{Source: "web", Address: "https://docs.example.com/handbook", Title: "Handbook", AddedBy: "42"}}
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.AgentReferences = refs }); err != nil {
		t.Fatal(err)
	}
	resp, _ := sendForm(t, c, site.URL, url.Values{"repo": {"acme/app"}, "action": {"reset"}})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("clear: %d", resp.StatusCode)
	}
	st, ok := app.Settings.Get("acme/app")
	if !ok || !reflect.DeepEqual(st.AgentReferences, refs) {
		t.Fatalf("clear dropped the references: %+v (saved %v)", st.AgentReferences, ok)
	}
}

func TestSettingsOnlyAdminsChange(t *testing.T) {
	t.Parallel()

	for _, perm := range []string{"write", "admin"} {
		t.Run(perm, func(t *testing.T) {
			site, app := connectorApp(t, perm)
			browser, _ := signIn(t, site, "good")
			code, body := get(t, browser, site.URL+"/r/acme/app/rules?open=more")
			if code != http.StatusOK || formDisabled(body) != (perm != "admin") {
				t.Fatalf("form for %s: %d\n%s", perm, code, body)
			}
			resp, _ := sendForm(t, browser, site.URL, goodForm())
			want := http.StatusSeeOther
			if perm != "admin" {
				want = http.StatusForbidden
			}
			if resp.StatusCode != want {
				t.Fatalf("save as %s: %d, want %d", perm, resp.StatusCode, want)
			}
			if perm != "admin" {
				if resp, _ := sendForm(t, browser, site.URL, url.Values{"repo": {"acme/app"}, "action": {"reset"}}); resp.StatusCode != http.StatusForbidden {
					t.Fatalf("reset as %s: %d", perm, resp.StatusCode)
				}
			}
			st, saved := app.Settings.Get("acme/app")
			if saved != (perm == "admin") || (saved && st.UpdatedBy != "octo") {
				t.Fatalf("saved %v %+v", saved, st)
			}
			if saved {
				// renew_claim uses the repository's claim length (45 minutes).
				l, _ := app.Router.Leases.Grant("acme/app", "octo/b1", "#6", nil, time.Minute, time.Now())
				ctx := context.WithValue(context.Background(), mcpUserKey{}, &oauth.User{Login: "octo", ID: 1})
				out, err := app.mcpLeaseOp(ctx, json.RawMessage(`{"lease_id":"`+l.ID+`"}`), false)
				nl, ok := out.(lease.Lease)
				if err != nil || !ok || time.Until(nl.Expires) < 44*time.Minute || time.Until(nl.Expires) > 46*time.Minute {
					t.Fatalf("renew_claim: %+v %v", out, err)
				}
			}
			// Repositories the person can't open are refused either way.
			other := goodForm()
			other.Set("repo", "other/secret")
			if resp, _ := sendForm(t, browser, site.URL, other); resp.StatusCode != http.StatusNotFound {
				t.Fatalf("other repo: %d", resp.StatusCode)
			}
			if code, _ := get(t, browser, site.URL+"/r/other/secret/rules"); code != http.StatusNotFound {
				t.Fatalf("other repo page: %d", code)
			}
		})
	}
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

// Rules › One pull request at a time: empty by default; adding a file saves
// at once at the repository's level; removing one is looser, so it asks
// first and saves only on "Use it"; a file Mergepace can't use and a page
// out of date save nothing.
func TestOneAtATimeFoldSaves(t *testing.T) {
	t.Parallel()
	site, _, fl := levelsOnSite(t)
	c := noFollow()
	if _, page := get(t, c, site.URL+"/r/acme/app/rules?open=more"); !strings.Contains(page, "None yet: a task waits only") || !strings.Contains(page, `id="one-at-a-time-add"`) {
		t.Fatalf("default fold:\n%s", page)
	}
	if code, body := oneAtATimePost(t, c, site.URL, oneAtATimeAdd, "api/*.yaml", ""); code != http.StatusSeeOther {
		t.Fatalf("add: %d\n%s", code, body)
	}
	if l, set := oneAtATimeSaved(fl); !set || !slices.Equal(l, []string{"api/*.yaml"}) {
		t.Fatalf("saved %v (set %v), want [api/*.yaml]", l, set)
	}
	if _, page := get(t, c, site.URL+"/r/acme/app/rules?open=more"); !strings.Contains(page, "<code>api/*.yaml</code>") || !strings.Contains(page, `aria-label="Remove api/*.yaml`) {
		t.Fatalf("after add:\n%s", page)
	}
	// The same file again changes nothing.
	if code, body := oneAtATimePost(t, c, site.URL, oneAtATimeAdd, "api/*.yaml", ""); code != http.StatusOK || !strings.Contains(body, "Nothing changed.") {
		t.Fatalf("add again: %d\n%s", code, body)
	}
	// Remove asks first.
	code, body := oneAtATimePost(t, c, site.URL, oneAtATimeRemove, "api/*.yaml", "")
	if code != http.StatusOK || !strings.Contains(body, "Looser: one pull request at a time: 1 file is no longer on the list") || !strings.Contains(body, ">Use it</button>") {
		t.Fatalf("remove: %d\n%s", code, body)
	}
	if l, _ := oneAtATimeSaved(fl); len(l) != 1 {
		t.Fatalf("saved before Use it: %v", l)
	}
	key := html.UnescapeString(fieldAfter(body[strings.Index(body, `id="one-at-a-time-looser"`):], `name="confirm" value="`, `"`))
	if code, body := oneAtATimePost(t, c, site.URL, oneAtATimeRemove, "api/*.yaml", key); code != http.StatusSeeOther {
		t.Fatalf("use it: %d\n%s", code, body)
	}
	if l, set := oneAtATimeSaved(fl); !set || len(l) != 0 {
		t.Fatalf("after Use it %v (set %v), want none here", l, set)
	}
	// Refused: a path outside the repository, and a page out of date.
	if code, body := oneAtATimePost(t, c, site.URL, oneAtATimeAdd, "/etc/passwd", ""); code != http.StatusUnprocessableEntity || !strings.Contains(body, "Nothing was saved") {
		t.Fatalf("bad path: %d\n%s", code, body)
	}
	resp, body := sendForm(t, c, site.URL, url.Values{"repo": {"acme/app"}, "action": {oneAtATimeAdd}, "path": {"go.sum"}, "v": {"1"}})
	if resp.StatusCode != http.StatusConflict || !strings.Contains(body, "the list changed since the page was shown") {
		t.Fatalf("stale: %d\n%s", resp.StatusCode, body)
	}
	if l, _ := oneAtATimeSaved(fl); len(l) != 0 {
		t.Fatalf("a refused change saved %v", l)
	}
}

// A lock above leaves no control and refuses a post; a file an "only
// stricter" level keeps has no Remove and can't be removed; the list in
// force is what next_task reads.
func TestOneAtATimeFoldLocks(t *testing.T) {
	t.Parallel()
	site, app, fl := levelsOnSite(t)
	c := noFollow()
	fl.set(&fl.org, levelsOrg, levels.OneAtATime, levels.Entry{Value: []string{"go.sum"}, Lock: levels.Stricter})
	_, page := get(t, c, site.URL+"/r/acme/app/rules?open=more")
	if !strings.Contains(page, "go.sum</span><span class=\"ui-row-line\">from the workspace</span>") || strings.Contains(page, `aria-label="Remove go.sum`) {
		t.Fatalf("stricter:\n%s", page)
	}
	if code, body := oneAtATimePost(t, c, site.URL, oneAtATimeRemove, "go.sum", ""); code != http.StatusConflict || !strings.Contains(body, "keeps go.sum on the list") {
		t.Fatalf("remove a kept file: %d\n%s", code, body)
	}
	// Adding keeps the organization's file on top.
	if code, body := oneAtATimePost(t, c, site.URL, oneAtATimeAdd, "api/*.yaml", ""); code != http.StatusSeeOther {
		t.Fatalf("add under stricter: %d\n%s", code, body)
	}
	if l, _ := oneAtATimeSaved(fl); !slices.Equal(l, []string{"api/*.yaml"}) {
		t.Fatalf("saved %v, want only the repository's own", l)
	}
	cfg, err := app.routerEffective("acme/app", app.Config)
	if err != nil || !slices.Equal(cfg.Routing.OneAtATime, []string{"go.sum", "api/*.yaml"}) {
		t.Fatalf("in force for next_task: %v, %v", cfg.Routing.OneAtATime, err)
	}
	fl.set(&fl.org, levelsOrg, levels.OneAtATime, levels.Entry{Value: []string{"go.sum"}, Lock: levels.Locked})
	_, page = get(t, c, site.URL+"/r/acme/app/rules?open=more")
	if !strings.Contains(page, "Set by the workspace, so it can&#39;t be changed here.") || strings.Contains(page, `id="one-at-a-time-add"`) {
		t.Fatalf("locked:\n%s", page)
	}
	resp, body := sendForm(t, c, site.URL, url.Values{"repo": {"acme/app"}, "action": {oneAtATimeAdd}, "path": {"docs/x.md"}, "v": {fieldAfter(page[strings.Index(page, `id="more-one-at-a-time"`):], `name="v" value="`, `"`)}})
	if resp.StatusCode == http.StatusSeeOther || !strings.Contains(body, "Nothing was saved") {
		t.Fatalf("add under a lock: %d\n%s", resp.StatusCode, body)
	}
	if l, _ := oneAtATimeSaved(fl); !slices.Equal(l, []string{"api/*.yaml"}) {
		t.Fatalf("a refused change saved %v", l)
	}
}

// Only an admin may change the list, asked fresh with the code host:
// someone with write access is refused and nothing is saved.
func TestOneAtATimeFoldNeedsAdmin(t *testing.T) {
	t.Parallel()
	srv, app, h, c := signedInMergeSite(t)
	fl := heldLevels(app)
	app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return fl })
	fl.set(&fl.repo, levelsRepo, levels.OneAtATime, levels.Entry{Value: []string{"go.sum"}})
	h.mu.Lock()
	h.octo = "write"
	h.mu.Unlock()
	resp, body := sendForm(t, c, srv.URL, url.Values{"repo": {"acme/app"}, "action": {oneAtATimeRemove}, "path": {"go.sum"},
		"v": {strconv.FormatInt(fl.repo.Version(levels.OneAtATime), 10)}})
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, "Only the repository&#39;s admins can change its settings.") {
		t.Fatalf("not an admin: %d\n%s", resp.StatusCode, body)
	}
	if l, _ := oneAtATimeSaved(fl); !slices.Equal(l, []string{"go.sum"}) {
		t.Fatalf("saved %v after a refusal", l)
	}
}

// Without settings at levels the fold shows the server's list, with no
// control, and a post saves nothing.
func TestOneAtATimeFoldLevelsOff(t *testing.T) {
	t.Parallel()
	site, app := settingsSite(t)
	app.Config.Routing.OneAtATime = []string{"go.sum"}
	c := noFollow()
	_, page := get(t, c, site.URL+"/r/acme/app/rules?open=more")
	if !strings.Contains(page, "Not available yet: settings at levels aren&#39;t in use on this server.") || strings.Contains(page, `id="one-at-a-time-add"`) || !strings.Contains(page, "go.sum") {
		t.Fatalf("levels off:\n%s", page)
	}
	resp, body := sendForm(t, c, site.URL, url.Values{"repo": {"acme/app"}, "action": {oneAtATimeAdd}, "path": {"api.yaml"}, "v": {"0"}})
	if resp.StatusCode != http.StatusServiceUnavailable || !strings.Contains(body, "Nothing was saved") {
		t.Fatalf("post with levels off: %d\n%s", resp.StatusCode, body)
	}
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

// Rules › Handed out first: empty by default; adding a task saves at once
// for 7 days and next_task's settings carry it; adding it again changes
// nothing; a bare number is written "#12"; removing it saves at once; a
// ref Mergepace can't use saves nothing; at most 10 tasks.
func TestFirstFoldSaves(t *testing.T) {
	t.Parallel()
	site, app := settingsSite(t)
	c := noFollow()
	if _, page := get(t, c, site.URL+"/r/acme/app/rules?open=more"); !strings.Contains(page, "None yet: tasks go in the usual order.") || !strings.Contains(page, `id="first-add"`) {
		t.Fatalf("default fold:\n%s", page)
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
