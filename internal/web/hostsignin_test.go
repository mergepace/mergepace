package web

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/hostsignin"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/oauthclient"
	"github.com/mergepace/mergepace/internal/integration/safehttp"
	"github.com/mergepace/mergepace/internal/integration/secret"
)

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
	forge := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"access_token":"tok","token_type":"Bearer"}`)
	}))
	t.Cleanup(forge.Close)
	site, _, _ := signinAppWith(t, fakeOAuth(t), func(app *Server, a *auth.Sessions) {
		a.UseDatabase(func() auth.Backend { return db }, sealer)
		app.Launch.Sealer = sealer
		app.MoreSignIns.Hosts = &hostsignin.Handler{Sessions: a, Log: slog.New(slog.DiscardHandler), Hosts: []hostsignin.Host{{
			ID: "forge.example", Title: "Forge", URL: "https://forge.example",
			Identity: func(context.Context, string) (oauthclient.Identity, error) {
				return oauthclient.Identity{ID: "77", Login: "ana"}, nil
			},
			Flow: oauthclient.Config{AuthorizeURL: "https://forge.example/authorize", TokenURL: forge.URL, ClientID: "app",
				RedirectURL: a.PublicURL() + hostsignin.CallbackPath("forge.example"),
				Client:      &integration.Client{Name: "forge", Title: "Forge", HTTP: &safehttp.Client{ConfiguredHost: true, Transport: forge.Client().Transport}}},
		}}}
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
