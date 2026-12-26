package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/oauth"
	"github.com/mergepace/mergepace/internal/store"
)

// Without a database the button isn't offered and pressing it deletes
// nothing; without sign-in with GitHub the page and its link aren't there.
func TestAccountPageWithout(t *testing.T) {
	t.Parallel()

	site, _ := signinServer(t)
	c, _ := signIn(t, site, "good")
	if st, page := get(t, c, site.URL+"/settings?open=delme"); st != http.StatusOK || strings.Contains(page, `action="/account/delete"`) ||
		!strings.Contains(page, html.EscapeString("needs Mergepace's database")) {
		t.Fatalf("no database: %d\n%s", st, page)
	}
	if resp := pressDelete(t, c, site.URL, "/account/delete"); resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("no database, delete: %d", resp.StatusCode)
	}
	if st, _ := get(t, c, site.URL+"/settings?open=signin"); st != http.StatusOK {
		t.Fatalf("still signed in: %d", st)
	}

	srv, _, _ := mergeSite(t) // no sign-in with GitHub
	local := noFollow()
	for _, p := range []string{"/account", accountDeletedPath} {
		if st, _ := get(t, local, srv.URL+p); st != http.StatusNotFound {
			t.Errorf("%s without sign-in with GitHub: %d, want 404", p, st)
		}
	}
	if resp := pressDelete(t, local, srv.URL, "/account/delete"); resp.StatusCode != http.StatusNotFound {
		t.Errorf("delete without sign-in with GitHub: %d, want 404", resp.StatusCode)
	}
	if _, page := get(t, local, srv.URL+"/notifications"); strings.Contains(page, `href="/account"`) {
		t.Error("account link shown without sign-in with GitHub")
	}
}

// Which repositories may be named on the account page (#1977), and which
// a page may show (visible): each is asked once, whatever its case; one
// that can't be checked (an error, or out of time) counts as hidden and
// the error says which (#1994).
func TestCheckAll(t *testing.T) {
	t.Parallel()

	var mu sync.Mutex
	asked := map[string]int{}
	check := func(_ context.Context, repo string) (bool, error) {
		mu.Lock()
		asked[repo]++
		mu.Unlock()
		switch repo {
		case "acme/down":
			return false, errors.New("502")
		case "acme/app", "Acme/App":
			return true, nil
		}
		return false, nil
	}
	got, err := checkAll(context.Background(), []string{"acme/app", "Acme/App", "acme/secret"}, check)
	if err != nil || !got["acme/app"] || got["acme/secret"] || asked["Acme/App"] != 0 {
		t.Errorf("all checked: %v %v, asked %v", got, err, asked)
	}
	got, err = checkAll(context.Background(), []string{"acme/app", "acme/down"}, check)
	if err == nil || !strings.Contains(err.Error(), "acme/down") || !got["acme/app"] || got["acme/down"] {
		t.Errorf("one failed: %v %v, want acme/down hidden and named in the error", got, err)
	}
	done, cancel := context.WithCancel(context.Background())
	cancel()
	if got, err := checkAll(done, []string{"acme/app"}, check); err == nil || got["acme/app"] {
		t.Errorf("out of time: %v %v, want hidden with an error", got, err)
	}
}

// When which repositories the person can open couldn't be read, the
// confirmation names no repository or host and says Mergepace couldn't
// check (#1977).
func TestAccountPageUnchecked(t *testing.T) {
	t.Parallel()

	_, app, _ := mergeSite(t)
	for name, v := range map[string]*accountView{
		"unchecked": {Login: "octo", CanDelete: true, UnsureUnchecked: true},
		"hidden":    {Login: "octo", CanDelete: true, UnsureHidden: 2},
		"more":      {Login: "octo", CanDelete: true, UnsureUnchecked: true, UnsureMore: 3},
	} {
		body, err := app.partial("account", "deletegoes", v) // what the panel Delete your account lists
		if err != nil {
			t.Fatal(err)
		}
		page := string(body)
		want := map[string][]string{
			// #1978: the reload checks again; it doesn't promise names.
			"unchecked": {"Mergepace couldn't check which of these connections' repositories you can open, so it doesn't name them. Reload this page in a minute to check again."},
			// #1978: single sign-on not yet authorized counts as can't open.
			"hidden": {"2 connections in repositories you can't open", "requires single sign-on counts as one you can't open until you authorize on GitHub"},
			// #1978: the list past its cap is counted.
			"more": {"And 3 more connections under that login"},
		}[name]
		for _, w := range want {
			if !strings.Contains(page, w) {
				t.Errorf("%s: want %q\n%s", name, w, page)
			}
		}
		if strings.Contains(page, "/team") || strings.Contains(page, "remove them on Team") || strings.Contains(page, "to see them") {
			t.Errorf("%s: a repository named, or names promised\n%s", name, page)
		}
	}
}

func (failDeleteAccount) DeleteAccount(context.Context, store.Account) (store.AccountDeleted, error) {
	return store.AccountDeleted{}, errors.New("database down")
}

func (f failOldLaunchersOnce) OldAccountLaunchers(ctx context.Context, a store.Account) ([]launcher.Launcher, int, error) {
	if f.armed.CompareAndSwap(true, false) {
		return nil, 0, errors.New("database down")
	}
	return f.DB.OldAccountLaunchers(ctx, a)
}

// While GitHub can't say which repositories the person can open, the
// account page names none of the launchers saved by login, and says so
// (#1978; UnsureUnchecked end to end).
func TestAccountPageUncheckedLive(t *testing.T) {
	t.Parallel()

	db := sharedDB(t)
	ctx := context.Background()
	srv, app, _ := mergeSite(t)
	base := app.GitHub.BaseURL
	// GitHub, except that reading a repository fails.
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/repos/") {
			http.Error(w, "oops", http.StatusBadGateway)
			return
		}
		u, _ := url.Parse(base)
		proxy := httputil.NewSingleHostReverseProxy(u)
		proxy.Transport = app.GitHub.HTTP.Transport
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(down.Close)
	a, err := auth.New(auth.Config{ClientID: "cid", ClientSecret: "sec", PublicURL: srv.URL, GitHubURL: down.URL, APIURL: down.URL, HTTP: down.Client()})
	if err != nil {
		t.Fatal(err)
	}
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	app.Launch.Sealer, _ = secret.NewSealer(testKey)
	app.Launch.Store = db
	app.SignIns = func() SignInStore { return db }
	a.UseDatabase(func() auth.Backend { return db }, app.Launch.Sealer)
	app.Auth = a
	mountApp(t, srv, app)
	host, gh := newAccountsHost(t)
	app.GitHub = gh
	host.set("octo", 3, false)
	if err := db.SaveLauncher(ctx, launcher.Launcher{ID: "l-old", Repo: "acme/app", Kind: "webhook", Role: launcher.RoleBuilder,
		URL: "https://agents.example/l-old", Sealed: app.Launch.Sealer.Seal("l-old", "whsec"), Created: time.Now(), CreatedBy: "octo"}); err != nil {
		t.Fatal(err)
	}
	c, _ := signIn(t, srv, "good")
	st, page := get(t, c, srv.URL+"/settings?open=delme")
	if st != http.StatusOK || !strings.Contains(page, "Mergepace couldn't check which of these connections' repositories you can open") {
		t.Fatalf("account page, GitHub down: %d\n%s", st, page)
	}
	for _, private := range []string{"acme/app", "agents.example", "l-old", "/agents"} {
		if strings.Contains(page, private) {
			t.Errorf("account page names %q though access couldn't be checked", private)
		}
	}
}

// renamedPending says whether octo's key pause waiting to be written
// reads "a deleted account": the delete renamed copy A's events.
func renamedPending(l *events.Log) bool {
	es, _ := l.Pending()
	for _, e := range es {
		if e.Kind == events.AgentPaused && e.Agent == store.DeletedAccount+" (access key)" {
			return true
		}
	}
	return false
}

func (w *lateWriter) DeleteAccount(ctx context.Context, a store.Account) (store.AccountDeleted, error) {
	got, err := w.DB.DeleteAccount(ctx, a)
	w.calls++
	if w.calls == 1 && err == nil {
		w.err = w.write()
	}
	return got, err
}

func (noEvents) Recent(context.Context, string, int, time.Time) ([]events.Event, error) {
	return nil, nil
}

func (noEvents) KeptLonger(context.Context, string, time.Time) ([]events.Event, error) {
	return nil, nil
}

func (r *renameStore) DeleteAccount(context.Context, store.Account) (store.AccountDeleted, error) {
	r.calls++
	if r.calls <= r.fail {
		return store.AccountDeleted{}, errors.New("database down")
	}
	return store.AccountDeleted{}, nil
}

// downSignIns is the database whose sessions can't be read while down is
// set.
type downSignIns struct {
	*store.DB
	down atomic.Bool
}

func (d *downSignIns) LoadSignIn(ctx context.Context, id string, now time.Time) (auth.SavedSession, bool, error) {
	if d.down.Load() {
		return auth.SavedSession{}, false, errors.New("database down")
	}
	return d.DB.LoadSignIn(ctx, id, now)
}

// #2102: after "Sign out everywhere" the Sign in page says agent apps
// need connecting again; pressed with a sign-in too old, the account page
// says to sign in again first; a form whose session the database can't
// confirm is told to try again in a minute, not to sign in.
func TestSignOutEverywhereSaysWhatHappened(t *testing.T) {
	t.Parallel()

	db := sharedDB(t)
	var ahead atomic.Int64
	now := func() time.Time { return time.Now().Add(time.Duration(ahead.Load())) }
	srv, app := sharedCopy(t, db, now)
	down := &downSignIns{DB: db}
	app.Auth.UseDatabase(func() auth.Backend { return down }, app.Launch.Sealer)
	c := signInAs(t, srv, "Mozilla/5.0 (X11; Linux x86_64; rv:140.0) Gecko/20100101 Firefox/140.0")

	post := func(path string, form url.Values) *http.Response {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, srv.URL+path, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", srv.URL)
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	// The database can't confirm the session: try again, not sign in.
	down.down.Store(true)
	resp := post("/account/delete", url.Values{"confirm": {"octo"}})
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable || strings.TrimSpace(string(body)) != msgSessionUnconfirmed || resp.Header.Get("Retry-After") != "60" {
		t.Fatalf("form during an outage: %d %q, want 503 %q", resp.StatusCode, body, msgSessionUnconfirmed)
	}
	down.down.Store(false)

	// Too old: back to the account page, saying why.
	ahead.Store(int64(auth.FreshSignIn + time.Minute))
	resp = post("/logout", url.Values{"everywhere": {"1"}})
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != auth.SignInAgainPath {
		t.Fatalf("too old: %d %s, want %s", resp.StatusCode, resp.Header.Get("Location"), auth.SignInAgainPath)
	}
	const why = "Nothing was signed out: GitHub didn&#39;t confirm a new sign-in."
	if _, page := get(t, c, srv.URL+auth.SignInAgainPath); !strings.Contains(page, why) {
		t.Error("too old: the account page doesn't say why nothing happened")
	}
	if _, page := get(t, c, srv.URL+"/settings?open=delme"); strings.Contains(page, why) {
		t.Error("the account page says why without the button pressed")
	}
	ahead.Store(0)

	// Fresh: signed out everywhere, and the Sign in page says so.
	resp = post("/logout", url.Values{"everywhere": {"1"}})
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != auth.SignedOutEverywherePath {
		t.Fatalf("sign out everywhere: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	if _, page := get(t, c, srv.URL+auth.SignedOutEverywherePath); !strings.Contains(html.UnescapeString(page), "Signed out everywhere: agent apps need connecting again.") || strings.Contains(html.UnescapeString(page), "You're signed out.") {
		t.Error("signed out everywhere: the Sign in page doesn't say agent apps need connecting again")
	}
	if _, page := get(t, c, srv.URL+"/signed-out"); !strings.Contains(html.UnescapeString(page), "You're signed out.") || strings.Contains(page, "agent apps") {
		t.Error("plain sign-out: the Sign in page's banner changed")
	}
}

func (*fakeAccounts) DeleteAccountLaunchers(context.Context, store.Account, bool) ([]launcher.Launcher, error) {
	return nil, nil
}

func (*fakeAccounts) OldAccountLaunchers(context.Context, store.Account) ([]launcher.Launcher, int, error) {
	return nil, 0, nil
}

func (*fakeAccounts) AccountRepoLaunchers(context.Context, store.Account, bool) ([]launcher.Launcher, bool, error) {
	return nil, false, nil
}

func (f *fakeAccounts) DeleteAccount(context.Context, store.Account) (store.AccountDeleted, error) {
	f.deletes.Add(1)
	return store.AccountDeleted{}, nil
}

// endFails is a sign-in database whose "Sign out everywhere" ends nothing
// while fail is set.
type endFails struct {
	*store.DB
	fail *atomic.Bool
}

func (e endFails) EndAccountSignIns(ctx context.Context, accountID, userID int64, now time.Time) (auth.EndedSignIns, error) {
	if e.fail.Load() {
		return auth.EndedSignIns{}, errors.New("database down")
	}
	return e.DB.EndAccountSignIns(ctx, accountID, userID, now)
}

func (e endFails) EndIdentitySignIns(ctx context.Context, accountID int64, id auth.Identity, now time.Time) (auth.EndedSignIns, error) {
	if e.fail.Load() {
		return auth.EndedSignIns{}, errors.New("database down")
	}
	return e.DB.EndIdentitySignIns(ctx, accountID, id, now)
}

// #3106: Sign out on a browser's row answers an htmx press with the
// "Where you're signed in" block, and "Sign out everywhere" with its fold
// in More (#3324), each carrying the other block out of band (200, never
// kept), saying inside it what the page says without script. Where the
// browser must go to another page (GitHub for a fresh sign-in, the Sign
// in page once signed out everywhere) it goes there whole (HX-Redirect),
// so that page isn't swapped into the block. The forms keep method and
// action for use without script.
func TestSignInsBlockAnswersHTMX(t *testing.T) {
	t.Parallel()

	db := sharedDB(t)
	var ahead atomic.Int64
	now := func() time.Time { return time.Now().Add(time.Duration(ahead.Load())) }
	srv, app := sharedCopy(t, db, now)
	var fail atomic.Bool
	app.Auth.UseDatabase(func() auth.Backend { return endFails{DB: db, fail: &fail} }, app.Launch.Sealer)
	firefox := signInAs(t, srv, "Mozilla/5.0 (X11; Linux x86_64; rv:140.0) Gecko/20100101 Firefox/140.0")
	chrome := signInAs(t, srv, "Mozilla/5.0 (Macintosh; Intel Mac OS X 14_0) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/140.0 Safari/537.36")
	signedIn := func(c *http.Client) bool {
		t.Helper()
		st, _ := get(t, c, srv.URL+"/settings?open=signin")
		return st == http.StatusOK
	}
	block := func(what string, resp *http.Response, b string, want ...string) {
		t.Helper()
		first, oob := `<section class="card" id="signins"`, `<template><details class="card" id="everywhere" hx-swap-oob="true"`
		if strings.Contains(what, "everywhere") {
			first, oob = `<details class="card" id="everywhere" open>`, `<template><section class="card" id="signins" aria-labelledby="signins-title" hx-swap-oob="true">`
		}
		if resp.StatusCode != http.StatusOK || resp.Header.Get("Cache-Control") != "no-store" || strings.Contains(b, "<html") || !strings.HasPrefix(b, first) || !strings.Contains(b, oob) {
			t.Fatalf("%s: %d %q, want the block only\n%s", what, resp.StatusCode, resp.Header.Get("Cache-Control"), b)
		}
		for _, w := range want {
			if !strings.Contains(b, w) {
				t.Errorf("%s: the block lacks %q\n%s", what, w, b)
			}
		}
	}

	_, page := get(t, firefox, srv.URL+"/settings?open=signin")
	for _, want := range []string{
		`<section class="card" aria-labelledby="account-title" hx-boost="true">`,
		`<section class="card" id="signins"`,
		`<form method="post" action="/account/sign-out-browser" hx-post="/account/sign-out-browser" hx-target="#signins" hx-swap="outerHTML"`,
		`<form method="post" action="/account/sign-out-everywhere">`,
		`hx-post="/account/sign-out-everywhere" hx-target="#everywhere" hx-swap="outerHTML"`,
	} {
		if !strings.Contains(page, want) {
			t.Fatalf("account page lacks %q\n%s", want, page)
		}
	}
	m := regexp.MustCompile(`name="id" value="([^"]+)"`).FindStringSubmatch(page)
	if m == nil {
		t.Fatalf("no other browser's row:\n%s", page)
	}

	// A row that's gone: said in the block, nothing ended.
	resp, b := hxPost(t, firefox, srv.URL, signOutBrowserPath, url.Values{"id": {"nope"}})
	block("gone row", resp, b, html.EscapeString(msgBrowserGone))
	// Chrome's row: signed out, said in the block, which lists it no more.
	resp, b = hxPost(t, firefox, srv.URL, signOutBrowserPath, url.Values{"id": {m[1]}})
	block("chrome's row", resp, b, `<div class="ui-notice" role="status"><p>Signed out of`, `<span class="hint">1 place</span>`)
	if strings.Contains(b, m[1]) || signedIn(chrome) || !signedIn(firefox) {
		t.Fatal("chrome's row: not signed out of that browser only")
	}

	other := signInAs(t, srv, "Mozilla/5.0 (X11; Linux x86_64; rv:140.0) Gecko/20100101 Firefox/140.0")
	// The database can't end the sign-ins: its line, in the block.
	fail.Store(true)
	resp, b = hxPost(t, firefox, srv.URL, signOutEverywherePath, url.Values{})
	block("everywhere, database down", resp, b, `<div class="ui-notice bad" role="alert"><p>`+html.EscapeString("Couldn't sign you out everywhere: Mergepace can't reach its database right now. Nothing was ended."))
	if !signedIn(other) || !signedIn(firefox) {
		t.Fatal("database down: signed out")
	}
	fail.Store(false)

	// An old sign-in: the whole browser goes to GitHub's sign-in.
	ahead.Store(int64(auth.FreshSignIn + time.Minute))
	resp, _ = hxPost(t, firefox, srv.URL, signOutEverywherePath, url.Values{})
	if want := "/login/github?next=" + url.QueryEscape(signOutEverywherePath); resp.StatusCode != http.StatusOK || resp.Header.Get("HX-Redirect") != want {
		t.Fatalf("old sign-in: %d HX-Redirect %q, want %q", resp.StatusCode, resp.Header.Get("HX-Redirect"), want)
	}
	if !slices.ContainsFunc(resp.Cookies(), func(c *http.Cookie) bool { return c.Name == everywhereCookie && c.MaxAge > 0 }) {
		t.Error("old sign-in: the browser isn't marked as having pressed the button")
	}
	if !signedIn(other) {
		t.Fatal("old sign-in: signed out everywhere before signing in again")
	}
	ahead.Store(0)

	// Fresh: signed out everywhere, and the whole browser goes to the Sign
	// in page saying so.
	resp, _ = hxPost(t, firefox, srv.URL, signOutEverywherePath, url.Values{})
	if resp.StatusCode != http.StatusOK || resp.Header.Get("HX-Redirect") != auth.SignedOutEverywherePath || resp.Header.Get("Location") != "" {
		t.Fatalf("fresh: %d HX-Redirect %q Location %q", resp.StatusCode, resp.Header.Get("HX-Redirect"), resp.Header.Get("Location"))
	}
	if signedIn(firefox) || signedIn(other) {
		t.Error("fresh: a browser is still signed in")
	}
}

// #3106: without a database, an htmx press of "Sign out everywhere" gets
// the block saying it needs one (200), not a plain answer htmx drops.
func TestSignOutEverywhereHTMXWithoutDatabase(t *testing.T) {
	t.Parallel()

	site, _ := signinServer(t)
	c, _ := signIn(t, site, "good")
	resp, b := hxPost(t, c, site.URL, signOutEverywherePath, url.Values{})
	if resp.StatusCode != http.StatusOK || strings.Contains(b, "<html") || !strings.Contains(b, `id="signins"`) || !strings.Contains(b, html.EscapeString("Signing out everywhere needs Mergepace's database")) {
		t.Fatalf("no database: %d\n%s", resp.StatusCode, b)
	}
	// Without script, as before.
	req, _ := http.NewRequest(http.MethodPost, site.URL+signOutEverywherePath, nil)
	req.Header.Set("Origin", site.URL)
	r, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(r.Body)
	r.Body.Close()
	if r.StatusCode != http.StatusServiceUnavailable || strings.TrimSpace(string(body)) != auth.MsgEverywhereNeedsDB {
		t.Fatalf("no database, no script: %d %q", r.StatusCode, body)
	}
}

func (accountReposDown) AccountRepoLaunchers(context.Context, store.Account, bool) ([]launcher.Launcher, bool, error) {
	return nil, false, errors.New("database down")
}

// #5800: a company-only account's other browsers and agent apps show
// Sign out and Disconnect on Account › Sign-ins, and pressing them ends
// that sign-in only. Another account's sign-in, a company one or a
// GitHub one, is refused (the page says there was nothing to sign out)
// with nothing ended. With htmx the block comes back for a company-only
// account, its Sign out everywhere fold still saying it needs GitHub.
func TestCompanyOnlySignsOutOtherBrowsers(t *testing.T) {
	t.Parallel()
	site, db, idp := companySiteOn(t, twoGitHubUsers(t), nil)
	ctx := context.Background()
	ana, ana2, linker := noFollowT(t), noFollowT(t), noFollowT(t)
	for _, c := range []*http.Client{ana, ana2, linker} {
		companySignInFlow(t, site, c, "fabrikam")
	}
	acc := sessionOf(t, site, db, ana).User.AccountID
	// Ana's account links octo's GitHub account (from another browser),
	// so it can have an agent app; Ana's own browsers stay company-only.
	_, start, _ := linkPost(t, linker, site.URL, linkGitHubPath, nil, site.URL)
	comeBack(t, linker, site.URL, start, "/auth/callback", "good")
	if code, to, _ := linkPost(t, linker, site.URL, auth.LinkPath, nil, site.URL); code != http.StatusSeeOther || to != "/settings?open=signin&changed=linked" {
		t.Fatalf("link GitHub: %d %s", code, to)
	}
	idp.mu.Lock()
	idp.subject = "oid-bob"
	idp.mu.Unlock()
	bob := noFollowT(t)
	companySignInFlow(t, site, bob, "fabrikam")
	if sessionOf(t, site, db, bob).User.AccountID == acc {
		t.Fatal("Bob signed in to Ana's account")
	}
	two, _ := signIn(t, site, "two")
	n := time.Now()
	for _, g := range []struct {
		id      string
		account int64
		user    int64
	}{{"grant-ana", acc, 1}, {"grant-two", 0, 2}} {
		if err := db.SpendCode(ctx, "code-"+g.id, n.Add(time.Minute), g.id,
			oauth.Grant{User: g.user, Account: g.account, Gen: 1, Created: n, Expires: n.Add(24 * time.Hour), Approved: n, App: "Claude"}, n, 10, 20); err != nil {
			t.Fatal(err)
		}
	}
	grantID := func(id string) string { s := sha256.Sum256([]byte(id)); return hex.EncodeToString(s[:]) }

	code, page := get(t, ana, site.URL+"/settings?open=signin")
	if code != http.StatusOK || !strings.Contains(page, `name="id" value="`+sessionOf(t, site, db, ana2).ID+`"><button type="submit" aria-label="Sign out of that browser">Sign out</button>`) ||
		!strings.Contains(page, `name="app" value="`+grantID("grant-ana")+`"><button type="submit" aria-label="Disconnect Claude">Disconnect</button>`) {
		t.Fatalf("company-only account page: want Sign out on the other browser and Disconnect on the app: %d\n%s", code, page)
	}
	if strings.Contains(page, sessionOf(t, site, db, bob).ID) || strings.Contains(page, sessionOf(t, site, db, two).ID) || strings.Contains(page, grantID("grant-two")) {
		t.Fatal("the page lists another account's sign-in")
	}
	press := func(form url.Values) string {
		t.Helper()
		code, to, _ := linkPost(t, ana, site.URL, signOutBrowserPath, form, site.URL)
		if code != http.StatusSeeOther {
			t.Fatalf("%v: %d, want a redirect to the page", form, code)
		}
		return to
	}
	for name, form := range map[string]url.Values{
		"another company account's browser": {"id": {sessionOf(t, site, db, bob).ID}},
		"a GitHub account's browser":        {"id": {sessionOf(t, site, db, two).ID}},
		"a GitHub account's app":            {"app": {grantID("grant-two")}},
	} {
		if to := press(form); to != "/settings?open=signin&signed-out=gone" && to != "/settings?open=signin&signed-out=app-gone" {
			t.Errorf("%s: went to %s, want nothing signed out", name, to)
		}
	}
	for name, c := range map[string]*http.Client{"Bob": bob, "octo-two": two, "Ana's other browser": ana2} {
		if code, _ := get(t, c, site.URL+"/settings?open=signin"); code != http.StatusOK {
			t.Fatalf("a refusal signed out %s: %d", name, code)
		}
	}
	if g, _, _ := db.Grant(ctx, "grant-two", time.Now()); g.Ended {
		t.Fatal("a refusal disconnected another account's app")
	}

	if to := press(url.Values{"id": {sessionOf(t, site, db, ana2).ID}}); to != "/settings?open=signin&signed-out=browser" {
		t.Fatalf("Sign out of the other browser: went to %s", to)
	}
	if code, _ := get(t, ana2, site.URL+"/settings?open=signin"); code == http.StatusOK {
		t.Fatal("the browser signed out still opens the account page")
	}
	if to := press(url.Values{"app": {grantID("grant-ana")}}); to != "/settings?open=signin&signed-out=app" {
		t.Fatalf("Disconnect: went to %s", to)
	}
	if g, _, _ := db.Grant(ctx, "grant-ana", time.Now()); !g.Ended {
		t.Fatal("the app is still connected")
	}
	if code, _ := get(t, ana, site.URL+"/settings?open=signin"); code != http.StatusOK {
		t.Fatal("signing out another browser signed this one out")
	}

	resp, hb := hxPost(t, ana, site.URL, signOutBrowserPath, url.Values{"id": {sessionOf(t, site, db, bob).ID}})
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(hb, `<section class="card" id="signins"`) || !strings.Contains(hb, html.EscapeString(msgBrowserGone)) ||
		!strings.Contains(hb, "Signing out everywhere needs a sign-in with GitHub") {
		t.Fatalf("htmx: %d\n%s", resp.StatusCode, hb)
	}
}
