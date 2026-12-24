package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/identity/oidc"
	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/workspaces"
)

// fakeIdP is an organization's sign-in provider: its sign-in link carries
// the state, and Finish signs in subject (with groups) only for the
// sign-in it last started, with the code "the-code".
type fakeIdP struct {
	mu      sync.Mutex
	started oidc.Pending
	subject string
	groups  []string
	// asked records the organization sign-ins the site made it for.
	asked []string
}

func (f *fakeIdP) SignInLink(_ context.Context, p oidc.Pending) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.started = p
	return "https://idp.example/authorize?state=" + url.QueryEscape(p.State), nil
}

func (f *fakeIdP) Finish(_ context.Context, p oidc.Pending, state, code string) (oidc.Identity, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if p.State == "" || p != f.started || state != p.State || code != "the-code" {
		return oidc.Identity{}, errors.New("This sign-in wasn't started here, or has ended. Start the sign-in again from Mergepace.")
	}
	return oidc.Identity{Issuer: "https://login.example.com/t1/v2.0", Tenant: "t1", Subject: f.subject, Name: "Ana Lima",
		Groups: oidc.Groups{Known: true, IDs: f.groups}}, nil
}

// companySite is a site with sign-in with GitHub, sessions in a database,
// organization fabrikam with its own sign-in (provider p-fabrikam, the fake) and
// organization beta without one.
func companySite(t *testing.T) (*httptest.Server, *store.DB, *fakeIdP) {
	t.Helper()
	return companySiteOn(t, fakeOAuth(t), nil)
}

// companySiteOn is companySite with gh as GitHub's sign-in endpoints,
// when set, now as the sign-ins' clock, and more setting up the server
// before it starts.
func companySiteOn(t *testing.T, gh *httptest.Server, now func() time.Time, more ...func(*Server)) (*httptest.Server, *store.DB, *fakeIdP) {
	t.Helper()
	db := sharedDB(t)
	ctx := context.Background()
	sealer, err := secret.NewSealer(testKey)
	if err != nil {
		t.Fatal(err)
	}
	o, err := db.MakeWorkspace(ctx, "fabrikam", "fabrikam", workspaces.Person{ID: "7", Login: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.MakeWorkspace(ctx, "beta", "beta", workspaces.Person{ID: "7", Login: "owner"}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SaveCompanySignIn(ctx, store.CompanySignIn{Org: o.ID, Provider: "p-fabrikam", Kind: store.CompanySignInKind,
		Options:      map[string]string{"issuer": "https://login.example.com/t1/v2.0", "client_id": "mergepace-app", "tenants": "t1"},
		SealedSecret: sealer.Seal("p-fabrikam", "s3cret-client"), SetBy: store.Who{ID: "7", Login: "owner"}, SetAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	idp := &fakeIdP{subject: "oid-ana", groups: []string{"g-eng"}}
	site, _, _ := signinAppWith(t, gh, func(app *Server, a *auth.Sessions) {
		if now != nil {
			na, err := auth.New(auth.Config{ClientID: "cid", ClientSecret: "sec", PublicURL: a.PublicURL(),
				GitHubURL: gh.URL, APIURL: gh.URL, HTTP: gh.Client(), Now: now})
			if err != nil {
				t.Fatal(err)
			}
			app.Auth, a = na, na
		}
		a.UseDatabase(func() auth.Backend { return db }, sealer)
		app.Launch.Sealer = sealer
		app.CompanySignIns = db
		app.MoreSignIns.Company = &oidc.Kind{}
		app.companyIdPFor = func(c store.CompanySignIn) (companyIdP, error) {
			idp.mu.Lock()
			idp.asked = append(idp.asked, c.Provider)
			idp.mu.Unlock()
			return idp, nil
		}
		for _, f := range more {
			f(app)
		}
	})
	return site, db, idp
}

// companyPost sends "Sign in with your company" for org from c.
func companyPost(t *testing.T, site *httptest.Server, c *http.Client, org string) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, site.URL+"/login/company", strings.NewReader(url.Values{"org": {org}, "next": {"/connect"}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", site.URL)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return resp, string(b)
}

// companySignIn runs "Sign in with your company" for org from c, comes
// back from the provider, and returns the callback's answer.
func companySignInFlow(t *testing.T, site *httptest.Server, c *http.Client, org string) *http.Response {
	t.Helper()
	resp, body := companyPost(t, site, c, org)
	loc, _ := url.Parse(resp.Header.Get("Location"))
	if resp.StatusCode != http.StatusSeeOther || loc.Host != "idp.example" || loc.Query().Get("state") == "" {
		t.Fatalf("start: %d %s %s", resp.StatusCode, loc, body)
	}
	resp, err := c.Get(site.URL + companyCallbackPath + "?code=the-code&state=" + url.QueryEscape(loc.Query().Get("state")))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp
}

// sessionOf is the saved session of c's cookie on site.
func sessionOf(t *testing.T, site *httptest.Server, db *store.DB, c *http.Client) auth.SavedSession {
	t.Helper()
	u, _ := url.Parse(site.URL)
	for _, ck := range c.Jar.Cookies(u) {
		if ck.Name == "mp_session" {
			sum := sha256.Sum256([]byte(ck.Value))
			s, ok, err := db.LoadSignIn(context.Background(), hex.EncodeToString(sum[:]), time.Now())
			if err != nil || !ok {
				t.Fatalf("the session isn't saved: %v %v", ok, err)
			}
			return s
		}
	}
	t.Fatal("no session cookie")
	return auth.SavedSession{}
}

// Sign in with your company asks only for the organization's name, goes
// to its sign-in, and comes back signed in to the account of the identity
// the provider verified: the same account next time, with the groups the
// provider gave, and no GitHub sign-in (so no repository opens and the
// page says how to get them).
func TestSignInWithYourCompany(t *testing.T) {
	t.Parallel()
	site, db, idp := companySite(t)
	c := noFollowT(t)

	resp, err := c.Get(site.URL + "/login")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	page := string(b)
	if !strings.Contains(page, "Sign in with your company") || !strings.Contains(page, `name="org"`) || strings.Contains(page, "OIDC") {
		t.Fatalf("the sign-in page doesn't offer company sign-in with one field:\n%s", page)
	}

	resp = companySignInFlow(t, site, c, "FABRIKAM") // any letter case
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/connect" {
		t.Fatalf("back from the provider: %d to %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	first := sessionOf(t, site, db, c)
	if first.User.ID != 0 || first.User.Login != "" || len(first.Token) != 0 || first.User.AccountID == 0 {
		t.Fatalf("the session: %+v; want an account and no GitHub sign-in", first.User)
	}
	if len(first.SignIns) != 1 || first.SignIns[0].Provider != "p-fabrikam" || first.SignIns[0].Tenant != "t1" ||
		first.SignIns[0].Org.Name != "fabrikam" || !slices.Equal(first.SignIns[0].Groups, []string{"g-eng"}) {
		t.Fatalf("the session's sign-in: %+v", first.SignIns)
	}

	// No GitHub sign-in: pages that need one send the person to the
	// sign-in page, which says what they're signed in with and offers
	// GitHub and Sign out.
	resp, err = c.Get(site.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound || !strings.HasPrefix(resp.Header.Get("Location"), "/login") {
		t.Fatalf("home with a company sign-in only: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	resp, err = c.Get(site.URL + "/login")
	if err != nil {
		t.Fatal(err)
	}
	b, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if page := string(b); !strings.Contains(page, "signed in with your company (fabrikam)") || !strings.Contains(page, `action="/logout"`) ||
		!strings.Contains(page, "Sign in with GitHub") {
		t.Fatalf("the sign-in page for a company sign-in:\n%s", page)
	}

	// Another browser, the same person: the same account. Another person
	// at the same company: another account, though the name is the same.
	other := noFollowT(t)
	companySignInFlow(t, site, other, "fabrikam")
	if again := sessionOf(t, site, db, other); again.User.AccountID != first.User.AccountID {
		t.Fatalf("the same person's second sign-in: account %d, want %d", again.User.AccountID, first.User.AccountID)
	}
	idp.mu.Lock()
	idp.subject = "oid-bob"
	idp.mu.Unlock()
	bob := noFollowT(t)
	companySignInFlow(t, site, bob, "fabrikam")
	if s := sessionOf(t, site, db, bob); s.User.AccountID == first.User.AccountID || s.User.AccountID == 0 {
		t.Fatalf("another person with the same name got account %d", s.User.AccountID)
	}
}

// From the boosted form (htmx), the browser itself goes to the provider:
// the answer names it in HX-Redirect rather than redirecting the request.
func TestSignInWithYourCompanyBoosted(t *testing.T) {
	t.Parallel()
	site, _, _ := companySite(t)
	c := noFollowT(t)
	req, _ := http.NewRequest(http.MethodPost, site.URL+"/login/company", strings.NewReader("org=fabrikam"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", site.URL)
	req.Header.Set("HX-Request", "true")
	req.Header.Set("HX-Boosted", "true")
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	loc, _ := url.Parse(resp.Header.Get("HX-Redirect"))
	if resp.StatusCode != http.StatusOK || loc == nil || loc.Host != "idp.example" || resp.Header.Get("Location") != "" {
		t.Fatalf("boosted start: %d, HX-Redirect %q, Location %q", resp.StatusCode, resp.Header.Get("HX-Redirect"), resp.Header.Get("Location"))
	}
}

// An unknown organization and one without company sign-in get the same
// answer, saying what to do next; an empty name asks for one. None goes
// to a provider.
func TestSignInWithYourCompanyRefused(t *testing.T) {
	t.Parallel()
	site, _, idp := companySite(t)
	c := noFollowT(t)
	for _, tc := range []struct {
		org, want string
		code      int
	}{
		{"nobody", "nobody has no company sign-in on Mergepace. Check the name, or sign in with GitHub.", http.StatusNotFound},
		{"beta", "beta has no company sign-in on Mergepace. Check the name, or sign in with GitHub.", http.StatusNotFound},
		{"  ", msgCompanyName, http.StatusBadRequest},
		{strings.Repeat("x", companyNameMax+1), msgCompanyName, http.StatusBadRequest},
	} {
		resp, body := companyPost(t, site, c, tc.org)
		if resp.StatusCode != tc.code || !strings.Contains(body, strings.ReplaceAll(tc.want, "'", "&#39;")) {
			t.Errorf("%q: %d, want %d with %q:\n%s", tc.org, resp.StatusCode, tc.code, tc.want, body)
		}
	}
	idp.mu.Lock()
	defer idp.mu.Unlock()
	if len(idp.asked) != 0 {
		t.Fatalf("a provider was asked for %v", idp.asked)
	}
}

// Coming back without the sign-in this browser started, with another
// state, or after the provider said no never signs in.
func TestCompanyCallbackRefused(t *testing.T) {
	t.Parallel()
	site, _, _ := companySite(t)
	noSession := func(c *http.Client) bool {
		u, _ := url.Parse(site.URL)
		for _, ck := range c.Jar.Cookies(u) {
			if ck.Name == "mp_session" {
				return false
			}
		}
		return true
	}
	get := func(c *http.Client, query string) (int, string) {
		resp, err := c.Get(site.URL + companyCallbackPath + "?" + query)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return resp.StatusCode, string(b)
	}

	// Never started in this browser.
	c := noFollowT(t)
	if code, body := get(c, "code=the-code&state=x"); code != http.StatusBadRequest || !strings.Contains(body, "This sign-in has expired") || !noSession(c) {
		t.Fatalf("no sign-in started: %d\n%s", code, body)
	}

	// Started, but back with another state.
	c = noFollowT(t)
	resp, _ := companyPost(t, site, c, "fabrikam")
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("start: %d", resp.StatusCode)
	}
	if code, body := get(c, "code=the-code&state=another"); code != http.StatusForbidden || !strings.Contains(body, "Start the sign-in again") || !noSession(c) {
		t.Fatalf("another state: %d\n%s", code, body)
	}
	// The cookie went with that try: the right state doesn't work now.
	if code, _ := get(c, "code=the-code&state=x"); code != http.StatusBadRequest || !noSession(c) {
		t.Fatalf("a second try with the same sign-in: %d", code)
	}

	// Cancelled at the provider.
	c = noFollowT(t)
	companyPost(t, site, c, "fabrikam")
	if code, body := get(c, "error=access_denied&state=x"); code != http.StatusForbidden || !strings.Contains(body, "cancelled") || !noSession(c) {
		t.Fatalf("cancelled: %d\n%s", code, body)
	}
}

// Without company sign-in set up on the server, the page doesn't offer
// it, and a form sent anyway says to sign in with GitHub.
func TestCompanySignInOff(t *testing.T) {
	t.Parallel()
	site, _ := signinServer(t)
	c := noFollowT(t)
	resp, err := c.Get(site.URL + "/login")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if strings.Contains(string(b), "Sign in with your company") {
		t.Fatal("offered company sign-in on a server without it")
	}
	resp, body := companyPost(t, site, c, "fabrikam")
	if resp.StatusCode != http.StatusNotFound || !strings.Contains(body, "isn&#39;t available on this server. Sign in with GitHub.") {
		t.Fatalf("a form sent anyway: %d\n%s", resp.StatusCode, body)
	}
}
