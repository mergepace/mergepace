package web

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/route"
)

// fakeOAuth plays GitHub's sign-in endpoints and a user who can open
// acme/app but not other/secret.
func fakeOAuth(t *testing.T) *httptest.Server { return fakeOAuthWith(t, true) }

// fakeOAuthWith is fakeOAuth; with installed false the user has no
// installations (and so no repositories).
func fakeOAuthWith(t *testing.T, installed bool) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/login/oauth/access_token":
			r.ParseForm()
			if r.Form.Get("code") != "good" || r.Form.Get("client_secret") != "sec" {
				io.WriteString(w, `{"error":"bad_verification_code"}`)
				return
			}
			io.WriteString(w, `{"access_token":"ghu_user","expires_in":28800}`)
		case "/user":
			if r.Header.Get("Authorization") != "Bearer ghu_user" {
				http.Error(w, "no", http.StatusUnauthorized)
				return
			}
			io.WriteString(w, `{"login":"octo","id":1}`)
		case "/user/installations":
			if !installed {
				io.WriteString(w, `{"installations":[]}`)
				return
			}
			io.WriteString(w, `{"installations":[{"id":7}]}`)
		case "/user/installations/7/repositories":
			io.WriteString(w, `{"repositories":[{"full_name":"acme/app"}]}`)
		case "/repos/acme/app":
			if r.Header.Get("Authorization") != "Bearer ghu_user" {
				http.Error(w, "no", http.StatusUnauthorized)
				return
			}
			io.WriteString(w, `{"default_branch":"main"}`)
		default:
			http.NotFound(w, r)
		}
	}))
}

func signinServer(t *testing.T) (site *httptest.Server, gh *httptest.Server) {
	site, gh, _ = signinApp(t)
	return site, gh
}

func signinApp(t *testing.T) (site *httptest.Server, gh *httptest.Server, app *Server) {
	t.Helper()
	return signinAppOn(t, fakeOAuth(t))
}

// signinAppOn is signinApp with gh as GitHub's sign-in endpoints.
func signinAppOn(t *testing.T, gh *httptest.Server) (site *httptest.Server, _ *httptest.Server, app *Server) {
	t.Helper()
	return signinAppWith(t, gh, nil)
}

// signinAppWith is signinAppOn; setup, when set, changes the server and
// its sessions before the site starts.
func signinAppWith(t *testing.T, gh *httptest.Server, setup func(app *Server, a *auth.Sessions)) (site *httptest.Server, _ *httptest.Server, app *Server) {
	t.Helper()
	t.Cleanup(gh.Close)
	host := fakeHost(t)
	t.Cleanup(host.Close)
	client := &github.Client{BaseURL: host.URL, HTTP: host.Client()}
	app, err := New(client, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	store, _ := lease.Open("")
	app.Router = &route.Router{Src: client, Leases: store, Config: config.Default(), Now: time.Now}
	site = httptest.NewUnstartedServer(nil)
	a, err := auth.New(auth.Config{ClientID: "cid", ClientSecret: "sec", PublicURL: "http://" + site.Listener.Addr().String(),
		GitHubURL: gh.URL, APIURL: gh.URL, HTTP: gh.Client()})
	if err != nil {
		t.Fatal(err)
	}
	app.Auth = a
	if setup != nil {
		setup(app, a)
	}
	mountApp(t, site, app)
	site.Start()
	t.Cleanup(site.Close)
	return site, gh, app
}

// noFollow is a client that follows no redirect and keeps cookies, with
// its own connections (not http.DefaultTransport's, which every test in
// the package shares): a test's connections never serve another's.
func noFollow() *http.Client {
	jar, _ := cookiejar.New(nil)
	tr := http.DefaultTransport.(*http.Transport).Clone()
	return &http.Client{Jar: jar, Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// noFollowT is noFollow whose connections are closed when t ends.
func noFollowT(t testing.TB) *http.Client {
	c := noFollow()
	t.Cleanup(c.CloseIdleConnections)
	return c
}

// signIn walks the sign-in flow and returns a client holding the session.
func signIn(t *testing.T, site *httptest.Server, code string) (*http.Client, *http.Response) {
	t.Helper()
	c := noFollowT(t)
	resp, err := c.Get(site.URL + "/login/github?next=" + url.QueryEscape("/connect"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	loc, _ := url.Parse(resp.Header.Get("Location"))
	st := loc.Query().Get("state")
	if resp.StatusCode != http.StatusFound || st == "" || loc.Query().Get("client_id") != "cid" {
		t.Fatalf("login redirect: %d %s", resp.StatusCode, loc)
	}
	resp, err = c.Get(site.URL + "/auth/callback?code=" + code + "&state=" + st)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return c, resp
}

func TestSignInFlowAndAccess(t *testing.T) {
	t.Parallel()

	site, _ := signinServer(t)

	// Not signed in: pages send you to sign in; htmx polls get 401.
	c := noFollow()
	resp, _ := c.Get(site.URL + "/connect")
	if resp.StatusCode != http.StatusFound || !strings.HasPrefix(resp.Header.Get("Location"), "/login?next=") {
		t.Fatalf("anonymous page: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	req, _ := http.NewRequest(http.MethodGet, site.URL+"/replay/x/status", nil)
	req.Header.Set("HX-Request", "true")
	if resp, _ := c.Do(req); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anonymous htmx: %d", resp.StatusCode)
	}

	c, resp = signIn(t, site, "good")
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/connect" {
		t.Fatalf("callback: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	code, body := get(t, c, site.URL+"/r/acme/app/today")
	if code != http.StatusOK || !strings.Contains(body, "octo") {
		t.Fatalf("repository page after sign-in: %d", code)
	}

	post := func(repo, origin string) int {
		req, _ := http.NewRequest(http.MethodPost, site.URL+"/replay", strings.NewReader(url.Values{"repo": {repo}}.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if got := post("other/secret", site.URL); got != http.StatusForbidden {
		t.Errorf("replay of a repo the person can't open: %d, want 403", got)
	}
	if got := post("acme/app", "https://evil.example"); got != http.StatusForbidden {
		t.Errorf("cross-site post: %d, want 403", got)
	}
	if got := post("acme/app", site.URL); got != http.StatusSeeOther {
		t.Errorf("replay of an allowed repo: %d, want 303", got)
	}

	// Sign out ends the session.
	req, _ = http.NewRequest(http.MethodPost, site.URL+"/logout", nil)
	req.Header.Set("Origin", site.URL)
	if resp, _ := c.Do(req); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("logout: %d", resp.StatusCode)
	}
	if resp, _ := c.Get(site.URL + "/connect"); resp.StatusCode != http.StatusFound {
		t.Fatalf("after logout: %d, want a redirect to sign in", resp.StatusCode)
	}
}

func TestSignInRefusesBadCallbacks(t *testing.T) {
	t.Parallel()

	site, _ := signinServer(t)

	// A refused code.
	if _, resp := signIn(t, site, "bad"); resp.StatusCode != http.StatusBadGateway {
		t.Errorf("bad code: %d, want 502", resp.StatusCode)
	}
	// A state from another browser (no state cookie).
	c := noFollow()
	resp, _ := c.Get(site.URL + "/login/github")
	loc, _ := url.Parse(resp.Header.Get("Location"))
	st := loc.Query().Get("state")
	other := noFollow()
	if resp, _ := other.Get(site.URL + "/auth/callback?code=good&state=" + st); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("state without its cookie: %d, want 400", resp.StatusCode)
	}
	// The browser that started it signs in once; the same state can't be used again.
	if resp, _ := c.Get(site.URL + "/auth/callback?code=good&state=" + st); resp.StatusCode != http.StatusSeeOther {
		t.Errorf("own state: %d, want 303", resp.StatusCode)
	}
	if resp, _ := c.Get(site.URL + "/auth/callback?code=good&state=" + st); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("spent state: %d, want 400", resp.StatusCode)
	}
	// Open redirects are refused.
	for _, next := range []string{"//evil.example", "https://evil.example", "/\\evil.example", "/\t/evil.example", "/\t\\evil.example"} {
		c := noFollow()
		resp, _ := c.Get(site.URL + "/login/github?next=" + url.QueryEscape(next))
		loc, _ := url.Parse(resp.Header.Get("Location"))
		resp, _ = c.Get(site.URL + "/auth/callback?code=good&state=" + loc.Query().Get("state"))
		if got := resp.Header.Get("Location"); got != "/" {
			t.Errorf("next=%q sent the browser to %q, want /", next, got)
		}
	}
}

func TestPagesShowOnlyYourRepositories(t *testing.T) {
	t.Parallel()

	site, _, app := signinApp(t)
	now := time.Now()
	app.Router.Leases.Grant("acme/app", "mine", "#1", nil, time.Hour, now)
	app.Router.Leases.Grant("other/secret", "theirs", "#2", nil, time.Hour, now)
	app.touch("other/secret")
	c, _ := signIn(t, site, "good")
	for _, page := range []string{"/", "/r/acme/app/agents", "/r/acme/app/today", "/r/acme/app/live", "/r/acme/app/merging", "/r/acme/app/report"} {
		code, body := get(t, c, site.URL+page)
		want := http.StatusOK
		if page == "/" {
			want = http.StatusFound // one repository: the home page opens it
		}
		if code != want || strings.Contains(body, "other/secret") || strings.Contains(body, "theirs") {
			t.Errorf("%s leaked another repository (%d)", page, code)
		}
	}
	for _, page := range []string{"/r/other/secret/today", "/r/other/secret/live", "/r/other/secret/report", "/r/other/secret/report/part", "/r/other/secret/merging", "/r/other/secret/agents",
		"/r/other/secret/history", "/r/other/secret/settings", "/r/other/secret/settings/merge"} {
		code, body := get(t, c, site.URL+page)
		if code != http.StatusNotFound || strings.Contains(body, "theirs") {
			t.Errorf("%s: %d, want 404 without its claims", page, code)
		}
	}
	req, _ := http.NewRequest(http.MethodGet, site.URL+"/r/other/secret/report/part", nil)
	req.Header.Set("HX-Request", "true")
	c.Do(req)
	// All repositories may start your own repository's 7-day report
	// (#1980): only other/secret's count.
	app.mu.Lock()
	n := 0
	for _, j := range app.jobs {
		if strings.EqualFold(j.Repo, "other/secret") {
			n++
		}
	}
	app.mu.Unlock()
	if n != 0 {
		t.Errorf("%d replays started for a repository you can't open", n)
	}
	if _, body := get(t, c, site.URL+"/r/acme/app/live"); !strings.Contains(body, "mine") {
		t.Error("the page doesn't show work in your own repository")
	}
}

func TestYourRepositoriesNeedNoTyping(t *testing.T) {
	t.Parallel()

	site, _, app := signinApp(t)
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	c, _ := signIn(t, site, "good")
	// With only one repository the home page opens it (Set up while that
	// isn't done), so nothing is typed or picked.
	if code, body := get(t, c, site.URL+"/"); code != http.StatusFound || !strings.Contains(body, `<a href="/settings?repo=acme/app&amp;open=setup">Found</a>`) {
		t.Fatalf("home: %d\n%s", code, body)
	}
	code, body := get(t, c, site.URL+"/r/acme/app/today")
	if code != http.StatusOK || !strings.Contains(body, `<a role="menuitem" id="repo-opt-0-0" href="/r/acme/app" data-name="acme/app" title="acme/app" aria-current="page"><span class="menu-name">✓ app</span></a>`) {
		t.Fatalf("switcher: %d\n%s", code, body)
	}
	// The key form knows the repository (see TestAgentsPageStates): the page never asks to type one.
	if _, body := getTeam(t, c, site.URL+"/r/acme/app/agents"); strings.Contains(body, `placeholder="owner/name"`) {
		t.Fatalf("the Agents page asks for the repository:\n%s", body)
	}
}

// Signed in with no installations: the home page still opens, lists no
// repository and offers to open one by name.
func TestHomeSignedInWithNoRepos(t *testing.T) {
	t.Parallel()

	site, _, _ := signinAppOn(t, fakeOAuthWith(t, false))
	c, resp := signIn(t, site, "good")
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("callback: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	code, body := get(t, c, site.URL+"/")
	if code != http.StatusOK || !strings.Contains(body, "All repositories") || !strings.Contains(body, `action="/open"`) {
		t.Fatalf("home: %d %s", code, body)
	}
	if strings.Contains(body, "acme/app") {
		t.Errorf("home lists a repository with no installations: %s", body)
	}
}

// "Sign in with GitHub" is the page's one next step, so it uses the
// primary button style, which reads clearly (#2933).
func TestSignInWithGitHubIsPrimary(t *testing.T) {
	t.Parallel()

	site, _ := signinServer(t)
	st, page := get(t, noFollowT(t), site.URL+"/login")
	if st != http.StatusOK {
		t.Fatalf("sign-in page: %d", st)
	}
	if !regexp.MustCompile(`<a class="[^"]*\bprimary\b[^"]*" href="[^"]*">Sign in with GitHub</a>`).MatchString(page) {
		t.Errorf("Sign in with GitHub is not a primary button:\n%s", page)
	}
}

// After a company sign-in the Sign in page offers the person's
// organization page next to GitHub, and only then (#5608).
func TestSignInCompanyNoticeLinksToOrganization(t *testing.T) {
	t.Parallel()
	_, _, app := signinApp(t)
	render := func(d signinData) string {
		var b strings.Builder
		if err := app.pageTemplates("signin").ExecuteTemplate(&b, "signin", d); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	page := render(signinData{GitHub: true, SignedInCompany: "fabrikam"})
	if !strings.Contains(page, `href="/w/fabrikam"`) || !strings.Contains(page, "Sign in with GitHub") {
		t.Errorf("company sign-in notice lacks the organization link:\n%s", page)
	}
	if page := render(signinData{GitHub: true}); strings.Contains(page, `href="/w/`) {
		t.Errorf("a link to an organization with no company sign-in:\n%s", page)
	}
}
