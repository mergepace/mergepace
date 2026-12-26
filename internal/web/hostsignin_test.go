package web

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/groupconnect"
	"github.com/mergepace/mergepace/internal/hostconnect"
	"github.com/mergepace/mergepace/internal/hosthooks"
	"github.com/mergepace/mergepace/internal/hostsignin"
	"github.com/mergepace/mergepace/internal/hosttoken"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/oauthclient"
	"github.com/mergepace/mergepace/internal/integration/safehttp"
	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/store"
)

// forgeSignIn is "Sign in with Forge", where everyone is ana (77).
func forgeSignIn(t *testing.T, a *auth.Sessions) *hostsignin.Handler {
	t.Helper()
	forge := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"access_token":"tok","token_type":"Bearer"}`)
	}))
	t.Cleanup(forge.Close)
	return &hostsignin.Handler{Sessions: a, Log: slog.New(slog.DiscardHandler), Hosts: []hostsignin.Host{{
		ID: "forge.example", Title: "Forge", URL: "https://forge.example",
		Identity: func(context.Context, string) (oauthclient.Identity, error) {
			return oauthclient.Identity{ID: "77", Login: "ana"}, nil
		},
		Flow: oauthclient.Config{AuthorizeURL: "https://forge.example/authorize", TokenURL: forge.URL, ClientID: "app",
			RedirectURL: a.PublicURL() + hostsignin.CallbackPath("forge.example"),
			Client:      &integration.Client{Name: "forge", Title: "Forge", HTTP: &safehttp.Client{ConfiguredHost: true, Transport: forge.Client().Transport}}},
	}}}
}

// Sign in with another code host, from the button to the account: the same
// account next time, with no GitHub sign-in and no role, so no repository
// opens and the page says why.
func TestSignInWithAnotherHost(t *testing.T) {
	t.Parallel()
	db := sharedDB(t)
	sealer, err := secret.NewSealer(testKey)
	if err != nil {
		t.Fatal(err)
	}
	site, _, _ := signinAppWith(t, fakeOAuth(t), func(app *Server, a *auth.Sessions) {
		a.UseDatabase(func() auth.Backend { return db }, sealer)
		app.Launch.Sealer = sealer
		app.MoreSignIns.Hosts = forgeSignIn(t, a)
	})
	read := func(c *http.Client, path string) (*http.Response, string) {
		t.Helper()
		resp, err := c.Get(site.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp, string(b)
	}
	signIn := func(c *http.Client) auth.SavedSession {
		t.Helper()
		resp, _ := read(c, "/login/host/forge.example?next=%2Fconnect")
		loc, _ := url.Parse(resp.Header.Get("Location"))
		resp, body := read(c, "/auth/host/forge.example/callback?code=good&state="+url.QueryEscape(loc.Query().Get("state")))
		if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/connect" {
			t.Fatalf("back from the host: %d %s\n%s", resp.StatusCode, resp.Header.Get("Location"), body)
		}
		return sessionOf(t, site, db, c)
	}

	c := noFollowT(t)
	if _, page := read(c, "/login?next=%2Fconnect"); !strings.Contains(page, `href="/login/host/forge.example?next=%2Fconnect">Sign in with Forge</a>`) ||
		strings.Contains(page, "signed in with Forge") {
		t.Fatalf("the Sign in page:\n%s", page)
	}
	first := signIn(c)
	if first.User.ID != 0 || first.User.Login != "" || len(first.Token) != 0 || first.User.AccountID == 0 {
		t.Errorf("session %+v: want an account, and no GitHub sign-in or token", first.User)
	}
	if len(first.SignIns) != 1 || first.SignIns[0].Provider != "forge.example" || first.SignIns[0].Org.ID != "" {
		t.Errorf("sign-ins %+v", first.SignIns)
	}
	// It opens nothing: every page leads back to signing in, which says why.
	for _, path := range []string{"/", "/r/acme/app", "/account"} {
		if resp, _ := read(c, path); resp.StatusCode != http.StatusFound || !strings.HasPrefix(resp.Header.Get("Location"), "/login") {
			t.Errorf("%s: %d %s", path, resp.StatusCode, resp.Header.Get("Location"))
		}
	}
	if _, page := read(c, "/login"); !strings.Contains(page, "signed in with Forge. Mergepace can&#39;t open repositories there yet.") || !strings.Contains(page, `action="/logout"`) {
		t.Errorf("signed in, the Sign in page:\n%s", page)
	}
	if again := signIn(noFollowT(t)); again.User.AccountID != first.User.AccountID {
		t.Errorf("another browser got account %d, want %d", again.User.AccountID, first.User.AccountID)
	}
	// A return this browser didn't start signs nobody in.
	stranger := noFollowT(t)
	if resp, page := read(stranger, "/auth/host/forge.example/callback?code=good&state=x"); resp.StatusCode != http.StatusBadRequest ||
		!strings.Contains(page, "Sign in with Forge again.") {
		t.Errorf("a return nobody started: %d\n%s", resp.StatusCode, page)
	}
}

// Without another host nothing changes: no button, and its addresses are any
// other unknown page (signed out, that is the Sign in page).
func TestSignInPageWithoutOtherHosts(t *testing.T) {
	t.Parallel()
	site, _, _ := signinAppWith(t, fakeOAuth(t), nil)
	c := noFollowT(t)
	for path, code := range map[string]int{"/login": http.StatusOK, "/login/host/gitlab.com": http.StatusFound, "/auth/host/gitlab.com/callback": http.StatusFound} {
		resp, err := c.Get(site.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if to := resp.Header.Get("Location"); resp.StatusCode != code || strings.Contains(string(b), `href="/login/host/`) || (to != "" && !strings.HasPrefix(to, "/login?")) {
			t.Errorf("%s: %d\n%s", path, resp.StatusCode, b)
		}
	}
}

// oneHook is a host with one repository's webhook.
type oneHook struct{ at, secret string }

func (h *oneHook) EnsureWebhook(_ context.Context, _, at string, secret []byte, _ bool) (bool, error) {
	h.at, h.secret = at, string(secret)
	return true, nil
}

func (h *oneHook) RemoveWebhook(context.Context, string, string) error {
	*h = oneHook{}
	return nil
}

// Connect a group, from the Sign in page to the database: the person picks
// it, the host asks them, and its repositories and sealed tokens are kept.
func TestConnectAGroup(t *testing.T) {
	t.Parallel()
	db := sharedDB(t)
	sealer, err := secret.NewSealer(testKey)
	if err != nil {
		t.Fatal(err)
	}
	forge := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"access_token":"tok","token_type":"Bearer","refresh_token":"r"}`)
	}))
	t.Cleanup(forge.Close)
	hooks := &oneHook{}
	const host = "groups.example" // of this test alone: the database is shared
	who := func(context.Context, string) (oauthclient.Identity, error) {
		return oauthclient.Identity{ID: "7701", Login: "ana"}, nil
	}
	site, _, _ := signinAppWith(t, fakeOAuth(t), func(app *Server, a *auth.Sessions) {
		a.UseDatabase(func() auth.Backend { return db }, sealer)
		app.Launch.Sealer = sealer
		flow := func(back string) oauthclient.Config {
			return oauthclient.Config{AuthorizeURL: "https://groups.example/authorize", TokenURL: forge.URL, ClientID: "app", RedirectURL: a.PublicURL() + back,
				Client: &integration.Client{Name: "forge", Title: "Forge", HTTP: &safehttp.Client{ConfiguredHost: true, Transport: forge.Client().Transport}}}
		}
		in := &hostsignin.Handler{Sessions: a, Log: slog.New(slog.DiscardHandler), Hosts: []hostsignin.Host{{
			ID: host, Title: "Forge", URL: "https://groups.example", Identity: who, Flow: flow(hostsignin.CallbackPath(host))}}}
		app.MoreSignIns.Hosts = in
		conns := &hosttoken.Keeper{Store: db.HostConnectionTokens(), Sealer: sealer, Flow: in.Flow}
		app.MoreSignIns.Hooks = &hosthooks.Keeper{PublicURL: a.PublicURL(), Store: func() hosthooks.Store { return db }, Tokens: conns, Sealer: sealer, Log: slog.New(slog.DiscardHandler),
			Hosts: []hosthooks.Host{{ID: host, Open: func(string) (hosthooks.Hooks, error) { return hooks, nil },
				EventRepo: func(b []byte) string { return string(b) },
				Check: func(h http.Header, _, secret []byte) error {
					if h.Get("Secret") != string(secret) {
						return errors.New("wrong")
					}
					return nil
				}}}}
		app.MoreSignIns.Groups = &groupconnect.Handler{GroupTokens: conns, Hooks: app.MoreSignIns.Hooks, Sessions: a, Log: slog.New(slog.DiscardHandler), Sealer: sealer,
			Tokens: &hosttoken.Keeper{Store: db, Sealer: sealer, Flow: in.Flow}, Store: func() groupconnect.Store { return db },
			Hosts: []groupconnect.Host{{ID: host, Title: "Forge", Identity: who, Flow: flow(groupconnect.CallbackPath(host)),
				Groups: func(context.Context, string) ([]groupconnect.Group, error) {
					return []groupconnect.Group{{ID: "5", Path: "groupsite", TopID: "5", TopPath: "groupsite"}}, nil
				},
				Owns: func(context.Context, string, string) (bool, error) { return true, nil },
				Repos: func(context.Context, string, string) ([]hostconnect.Repo, error) {
					return []hostconnect.Repo{{ID: "70", Path: "groupsite/<web>"}, {ID: "71", Path: "groupsite/api"}}, nil
				}}}}
	})
	c := noFollowT(t)
	send := func(method, path string, form url.Values) (*http.Response, string) {
		t.Helper()
		req, _ := http.NewRequest(method, site.URL+path, strings.NewReader(form.Encode()))
		if strings.Contains(path, "/part") {
			req.Header.Set("HX-Request", "true")
		}
		if form != nil {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("Origin", form.Get("from"))
		}
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp, string(b)
	}
	state := func(resp *http.Response) string {
		loc, _ := url.Parse(resp.Header.Get("Location"))
		return url.QueryEscape(loc.Query().Get("state"))
	}
	const page = "/connect/host/" + host
	// open is the page at path: its frame, then the part it loads.
	open := func(path, part string) string {
		t.Helper()
		resp, frame := send("GET", path, nil)
		if resp.StatusCode != http.StatusOK || !strings.Contains(frame, `hx-get="`+part+`"`) || !strings.Contains(frame, "Reading ") {
			t.Fatalf("%s: not the frame: %d\n%s", path, resp.StatusCode, frame)
		}
		resp, body := send("GET", strings.ReplaceAll(part, "&amp;", "&"), nil)
		if resp.StatusCode != http.StatusOK || strings.Contains(body, "<body") || !strings.HasPrefix(body, `<div id="connect-group">`) {
			t.Fatalf("%s: its part: %d\n%s", path, resp.StatusCode, body)
		}
		return body
	}

	// Signed out, it asks for that sign-in, not GitHub's.
	if resp, body := send("GET", page, nil); resp.StatusCode != http.StatusOK || !strings.Contains(body, `href="/login/host/groups.example?next=%2Fconnect%2Fhost%2Fgroups.example">Sign in with Forge</a>`) {
		t.Fatalf("signed out: %d\n%s", resp.StatusCode, body)
	}
	resp, _ := send("GET", "/login/host/"+host+"?next="+url.QueryEscape(page), nil)
	if resp, body := send("GET", "/auth/host/"+host+"/callback?code=c&state="+state(resp), nil); resp.Header.Get("Location") != page {
		t.Fatalf("signing in: %d %s\n%s", resp.StatusCode, resp.Header.Get("Location"), body)
	}
	if _, body := send("GET", "/login", nil); !strings.Contains(body, `<a href="/connect/host/groups.example">Connect a Forge group</a>`) {
		t.Errorf("the Sign in page doesn't lead there:\n%s", body)
	}
	if body := open(page, page+"/part"); !strings.Contains(body, "groupsite") || !strings.Contains(body, `href="/connect/host/groups.example?group=5"`) {
		t.Fatalf("the list:\n%s", body)
	}
	body := open(page+"?group=5", page+"/part?group=5")
	for _, want := range []string{`name="repo" value="70" checked> groupsite/&lt;web&gt;`, "act on Forge as you (ana)", "makes a workspace on Mergepace for groupsite", "Continue on Forge"} {
		if !strings.Contains(body, want) {
			t.Errorf("the group's page lacks %q:\n%s", want, body)
		}
	}
	picked := url.Values{"group": {"5"}, "repo": {"70"}, "from": {"https://evil.example"}}
	if resp, _ := send("POST", page, picked); resp.StatusCode != http.StatusForbidden {
		t.Errorf("a form from another site: %d", resp.StatusCode)
	}
	picked.Set("from", site.URL)
	resp, body = send("POST", page, picked)
	if !strings.HasPrefix(resp.Header.Get("Location"), "https://groups.example/authorize?") {
		t.Fatalf("connect: %d %s\n%s", resp.StatusCode, resp.Header.Get("Location"), body)
	}
	resp, body = send("GET", "/auth/host/"+host+"/connected?code=c&state="+state(resp), nil)
	if resp.Header.Get("Location") != page+"?done=5" {
		t.Fatalf("back: %d %s\n%s", resp.StatusCode, resp.Header.Get("Location"), body)
	}
	if body := open(page+"?done=5", page+"/part?done=5"); !strings.Contains(body, "groupsite is connected, with 1 repository.") || !strings.Contains(body, `<span class="connected">Connected</span> by ana · 1 repository<`) {
		t.Errorf("after:\n%s", body)
	}
	conn, ok, err := db.HostConnectionOfRepo(context.Background(), host, "70")
	if err != nil || !ok || conn.GroupID != "5" || len(conn.Repos) != 1 {
		t.Fatalf("kept %+v, %v, %v", conn, ok, err)
	}
	keeper := &hosttoken.Keeper{Store: db.HostConnectionTokens(), Sealer: sealer, Flow: func(string) (oauthclient.Config, bool) { return oauthclient.Config{}, true }}
	if tok, err := keeper.Token(context.Background(), "5", host); err != nil || tok != "tok" {
		t.Errorf("its token: %q, %v", tok, err)
	}
	// Its webhook was added, and only what that sends is taken.
	event := func(secret string) int {
		req, _ := http.NewRequest("POST", site.URL+"/webhooks/host/"+host, strings.NewReader("70"))
		req.Header.Set("Secret", secret)
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if hooks.at != site.URL+"/webhooks/host/"+host || event(hooks.secret) != http.StatusNoContent || event("another") != http.StatusUnauthorized {
		t.Errorf("its webhook at %q", hooks.at)
	}
	if _, body := send("POST", page+"/disconnect", url.Values{"group": {"5"}, "from": {site.URL}}); !strings.Contains(body, "groupsite is disconnected.") {
		t.Errorf("disconnect:\n%s", body)
	}
	if hooks.at != "" {
		t.Error("its webhook is left")
	}
	if _, ok, err := db.HostConnectionOfRepo(context.Background(), host, "70"); ok || err != nil {
		t.Errorf("still connected: %v, %v", ok, err)
	}
}

// Link another, with another code host: the person proves the sign-in there,
// confirms, and it is on their account. One that had an account of its own
// moves only when they confirm that.
func TestLinkAnotherHost(t *testing.T) {
	t.Parallel()
	for _, own := range []bool{false, true} {
		site, db, _ := companySiteOn(t, twoGitHubUsers(t), nil, func(app *Server) {
			app.MoreSignIns.Hosts = forgeSignIn(t, app.Auth)
			app.MoreSignIns.Hosts.Keep = func(ctx context.Context, session string, account int64, a auth.AccountSignIn) (bool, error) {
				return app.CompanySignIns.(*store.DB).AddHostSignIn(ctx, session, account, a.Identity, a.SignIn, app.Launch.Sealer.Seal("x", a.HostToken))
			}
		})
		if own { // ana signed in with the host first, which made an account
			resp, err := signInThere(t, noFollowT(t), site.URL+"/login/host/forge.example")
			if err != nil || resp.StatusCode != http.StatusSeeOther {
				t.Fatalf("sign in with the host first: %v", err)
			}
		}
		c, _ := signIn(t, site, "good")
		account := sessionOf(t, site, db, c).User.AccountID
		if _, page := get(t, c, site.URL+"/settings?open=signin"); !strings.Contains(page, `action="/account/link/host/forge.example"`) || !strings.Contains(page, "Link a Forge account") {
			t.Fatalf("the account page doesn't offer it:\n%s", page)
		}
		const link, callback = "/account/link/host/forge.example", "/auth/host/forge.example/callback"
		if code, _, _ := linkPost(t, c, site.URL, link, nil, "https://evil.example"); code != http.StatusForbidden {
			t.Errorf("from another site: %d", code)
		}
		if code, _, _ := linkPost(t, c, site.URL, "/account/link/host/gone.example", nil, site.URL); code != http.StatusNotFound {
			t.Errorf("a host that isn't listed: %d", code)
		}
		code, start, _ := linkPost(t, c, site.URL, link, nil, site.URL)
		if code != http.StatusSeeOther || !strings.HasPrefix(start, "https://forge.example/authorize?") {
			t.Fatalf("Link a Forge account: %d %s", code, start)
		}
		if resp := comeBack(t, c, site.URL, start, callback, "good"); resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != auth.LinkPath {
			t.Fatalf("back from the host: %d %s", resp.StatusCode, resp.Header.Get("Location"))
		}
		_, page := get(t, c, site.URL+auth.LinkPath)
		if !strings.Contains(page, "Link ana (forge.example) to your Mergepace account?") || strings.Contains(page, "Move it here") != own {
			t.Fatalf("confirmation (own account %v):\n%s", own, page)
		}
		if got := len(identities(t, db, account)); got != 1 {
			t.Fatalf("%d sign-in methods before confirming", got)
		}
		form, changed := url.Values{}, "linked"
		if own {
			form, changed = url.Values{"move": {"1"}}, "moved"
		}
		code, to, _ := linkPost(t, c, site.URL, auth.LinkPath, form, site.URL)
		if want := "/login/host/forge.example?next=" + url.QueryEscape("/settings?open=signin&changed="+changed); code != http.StatusSeeOther || to != want {
			t.Fatalf("confirmed: %d %s, want %s", code, to, want)
		}
		// Which signs in with the host too, keeping this session.
		if resp, err := signInThere(t, c, site.URL+to); err != nil || resp.Header.Get("Location") != "/settings?open=signin&changed="+changed {
			t.Fatalf("signing in with it too: %v, %v", resp, err)
		}
		have := identities(t, db, account)
		if len(have) != 2 || have[1].Identity != (auth.Identity{Provider: "forge.example", Issuer: "https://forge.example", Subject: "77", Display: "ana"}) || have[1].Method != "forge.example" {
			t.Errorf("sign-in methods %+v", have)
		}
		s := sessionOf(t, site, db, c)
		if s.User.ID != 1 || s.User.AccountID != account {
			t.Errorf("the session changed: %+v", s.User)
		}
		if _, ok, err := db.HostToken(context.Background(), hosttoken.ID(s.ID, "forge.example")); !ok || err != nil {
			t.Errorf("the host's sign-in isn't kept with the session: %v", err)
		}
	}
}

// signInThere signs c in with the host whose sign-in starts at start.
func signInThere(t *testing.T, c *http.Client, start string) (*http.Response, error) {
	t.Helper()
	resp, err := c.Get(start)
	if err != nil {
		return nil, err
	}
	resp.Body.Close()
	site, _, _ := strings.Cut(start, "/login/")
	return comeBack(t, c, site, resp.Header.Get("Location"), "/auth/host/forge.example/callback", "good"), nil
}
