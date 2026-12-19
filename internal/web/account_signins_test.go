package web

// The account page's "Where you're signed in" card (#978;
// docs/design/access, "Screens" and "Sessions"): what it lists, when it
// offers "Sign out everywhere" and when it asks to sign in again first.

import (
	"context"
	"errors"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/notify"
	"github.com/mergepace/mergepace/internal/oauth"
	"github.com/mergepace/mergepace/internal/store"
)

// uaTransport sends every request with a browser's User-Agent.
type uaTransport struct {
	ua   string
	base http.RoundTripper
}

func (u uaTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("User-Agent", u.ua)
	return u.base.RoundTrip(r)
}

// flakySignIns is the database whose list of sign-ins fails while fail
// is set.
type flakySignIns struct {
	*store.DB
	fail atomic.Bool
}

func (f *flakySignIns) AccountSignIns(ctx context.Context, accountID, userID int64, now time.Time) ([]auth.SignIn, error) {
	if f.fail.Load() {
		return nil, errors.New("database down")
	}
	return f.DB.AccountSignIns(ctx, accountID, userID, now)
}

// The card with a database: both browsers and an agent app listed, this
// browser marked, the app's name escaped; the button after a fresh
// sign-in, "Sign in again" after FreshSignIn; the unread hint while the
// list can't be read; pressing the button signs the other browser out.
func TestAccountPageSignIns(t *testing.T) {
	t.Parallel()

	db := sharedDB(t)
	var ahead atomic.Int64 // how far the copy's sign-in clock is ahead
	now := func() time.Time { return time.Now().Add(time.Duration(ahead.Load())) }
	srv, app := sharedCopy(t, db, now)
	flaky := &flakySignIns{DB: db}
	app.Auth.UseDatabase(func() auth.Backend { return flaky }, app.Launch.Sealer)

	firefox := signInAs(t, srv, "Mozilla/5.0 (X11; Linux x86_64; rv:140.0) Gecko/20100101 Firefox/140.0")
	chrome := signInAs(t, srv, "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/140.0 Safari/537.36")

	// An agent app octo (user 1) connected, whose name is outside text.
	n := time.Now()
	if err := db.SpendCode(context.Background(), "code-1", n.Add(time.Minute), "grant-1",
		oauth.Grant{User: 1, Gen: 1, Created: n, Expires: n.Add(30 * 24 * time.Hour), Approved: n, App: `<b>Evil</b> app`},
		n, 10, 20); err != nil {
		t.Fatal(err)
	}

	// An older grant saved with no name, and one with a long multi-byte name.
	long := strings.Repeat("é", 70)
	for i, app := range []string{"", long} {
		id := "grant-" + string(rune('2'+i))
		if err := db.SpendCode(context.Background(), "code-"+string(rune('2'+i)), n.Add(time.Minute), id,
			oauth.Grant{User: 1, Gen: 1, Created: n, Expires: n.Add(30 * 24 * time.Hour), Approved: n, App: app},
			n, 10, 20); err != nil {
			t.Fatal(err)
		}
	}

	st, page := get(t, firefox, srv.URL+"/account")
	if st != http.StatusOK {
		t.Fatalf("account page: %d", st)
	}
	for _, want := range []string{
		"Where you're signed in",
		`<span class="ui-row-title">This browser (Firefox on Linux)</span>`,
		`<span class="ui-row-title">Chrome on Windows</span>`,
		`<span class="ui-row-title">&lt;b&gt;Evil&lt;/b&gt; app</span>`,
		`<form method="post" action="/logout"><button type="submit" class="primary">Sign out of this browser</button></form>`,
		`<form method="post" action="/account/sign-out-everywhere">`,
		"Sign out everywhere</button>",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("fresh sign-in: page lacks %q", want)
		}
	}
	if strings.Count(page, "An agent app you connected") != 1 || !strings.Contains(page, "Connected <time") {
		t.Errorf("unnamed app: the generic title isn't there exactly once, or the line doesn't say Connected:\n%s", page)
	}
	if !strings.Contains(page, `<span class="ui-row-title">`+strings.Repeat("é", 60)+`</span>`) || strings.Contains(page, strings.Repeat("é", 61)) {
		t.Errorf("long name: the title isn't cut to exactly 60 letters:\n%s", page)
	}
	if strings.Contains(page, "<b>Evil</b>") {
		t.Error("the app's name isn't escaped")
	}
	if strings.Contains(page, "asks you to sign in first") || strings.Contains(page, "couldn't read where") || strings.Contains(page, "sign in again first") {
		t.Error("fresh sign-in: asks to sign in first, or says the list is unread")
	}
	if strings.Count(page, "This browser") != 1 {
		t.Errorf("one browser should be marked as this one:\n%s", page)
	}
	// Chrome sees its own browser marked.
	if _, page := get(t, chrome, srv.URL+"/account"); !strings.Contains(page, `<span class="ui-row-title">This browser (Chrome on Windows)</span>`) || !strings.Contains(page, `<span class="ui-row-title">Firefox on Linux</span>`) {
		t.Errorf("Chrome's page doesn't mark Chrome as this browser")
	}

	// The list can't be read: the hint, and the button still there.
	flaky.fail.Store(true)
	_, page = get(t, firefox, srv.URL+"/account")
	if !strings.Contains(page, "Mergepace couldn&#39;t read where you&#39;re signed in just now") || strings.Contains(page, "Chrome on Windows") {
		t.Errorf("list unread: no hint, or a list shown")
	}
	if !strings.Contains(page, "Sign out everywhere</button>") {
		t.Error("list unread: the button is gone")
	}
	flaky.fail.Store(false)

	// FreshSignIn later: the same button, saying it asks for a sign-in
	// first, and no separate "Sign in again" step.
	ahead.Store(int64(auth.FreshSignIn + time.Minute))
	_, page = get(t, firefox, srv.URL+"/account")
	if !strings.Contains(page, "Sign out everywhere</button>") || !strings.Contains(page, "GitHub asks you to sign in first, so no one using a browser you left signed in can do it.") {
		t.Errorf("older sign-in: no button, or no sentence on why it asks to sign in")
	}
	if strings.Contains(page, "Sign in again with") || strings.Contains(page, "sign in again first") {
		t.Error("older sign-in: still a separate \"sign in again first\" step")
	}
	if !strings.Contains(page, "Chrome on Windows") {
		t.Error("older sign-in: the list is gone")
	}
	ahead.Store(0)

	// Pressed after a fresh sign-in: Chrome is signed out too.
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/logout", strings.NewReader(url.Values{"everywhere": {"1"}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", srv.URL)
	resp, err := firefox.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != auth.SignedOutEverywherePath {
		t.Fatalf("sign out everywhere: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	resp, err = chrome.Get(srv.URL + "/account")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		t.Error("the other browser is still signed in after signing out everywhere")
	}
}

// Without a database the card says signing out everywhere needs one, and
// offers no button.
func TestAccountPageSignInsWithoutDatabase(t *testing.T) {
	t.Parallel()

	site, _ := signinServer(t)
	c, _ := signIn(t, site, "good")
	st, page := get(t, c, site.URL+"/account")
	if st != http.StatusOK {
		t.Fatalf("account page: %d", st)
	}
	if !strings.Contains(page, html.EscapeString("Signing out everywhere needs Mergepace's database, and this server has none.")) {
		t.Error("no database: the card doesn't say so")
	}
	if strings.Contains(page, "/account/sign-out-everywhere") || strings.Contains(page, "Sign out everywhere</button>") {
		t.Error("no database: the card offers signing out everywhere")
	}
	if !strings.Contains(page, `<form method="post" action="/logout"><button type="submit" class="primary">Sign out of this browser</button></form>`) {
		t.Error("no database: no Sign out of this browser")
	}
}

// signInAs signs in on site from a browser that names itself ua.
func signInAs(t *testing.T, site *httptest.Server, ua string) *http.Client {
	t.Helper()
	c := noFollowT(t)
	c.Transport = uaTransport{ua: ua, base: c.Transport}
	resp, err := c.Get(site.URL + "/login/github?next=" + url.QueryEscape("/account"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	loc, _ := url.Parse(resp.Header.Get("Location"))
	resp, err = c.Get(site.URL + "/auth/callback?code=good&state=" + loc.Query().Get("state"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther && resp.StatusCode != http.StatusFound {
		t.Fatalf("sign-in as %q: %d", ua, resp.StatusCode)
	}
	return c
}

// #2774: a plain Sign out ends this browser only; Sign out everywhere with
// an old sign-in goes straight to GitHub and finishes when it comes back,
// but only for the browser and account that pressed it, and only after a
// fresh sign-in.
func TestSignOutEverywhereInOneStep(t *testing.T) {
	t.Parallel()

	db := sharedDB(t)
	var ahead atomic.Int64
	now := func() time.Time { return time.Now().Add(time.Duration(ahead.Load())) }
	srv, app := sharedCopy(t, db, now)
	app.Auth.UseDatabase(func() auth.Backend { return db }, app.Launch.Sealer)
	const ff = "Mozilla/5.0 (X11; Linux x86_64; rv:140.0) Gecko/20100101 Firefox/140.0"
	firefox := signInAs(t, srv, ff)
	chrome := signInAs(t, srv, "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/140.0 Safari/537.36")

	do := func(c *http.Client, method, path string) *http.Response {
		t.Helper()
		req, _ := http.NewRequest(method, srv.URL+path, nil)
		if method == http.MethodPost {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("Origin", srv.URL)
		}
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp
	}
	signedIn := func(c *http.Client) bool {
		t.Helper()
		st, _ := get(t, c, srv.URL+"/account")
		return st == http.StatusOK
	}
	// signInAgain walks GitHub's sign-in from loc and returns where it
	// comes back to.
	signInAgain := func(c *http.Client, loc string) string {
		t.Helper()
		resp := do(c, http.MethodGet, loc)
		u, _ := url.Parse(resp.Header.Get("Location"))
		resp = do(c, http.MethodGet, "/auth/callback?code=good&state="+url.QueryEscape(u.Query().Get("state")))
		return resp.Header.Get("Location")
	}

	// Plain Sign out: this browser only.
	other := signInAs(t, srv, ff)
	if resp := do(other, http.MethodPost, "/logout"); resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/signed-out" {
		t.Fatalf("sign out: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	if signedIn(other) || !signedIn(firefox) || !signedIn(chrome) {
		t.Fatal("Sign out didn't end this browser only")
	}

	// Coming back without the button pressed in this browser: nothing.
	if resp := do(firefox, http.MethodGet, signOutEverywherePath); resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/account" {
		t.Fatalf("finish without pressing: %d %s, want /account", resp.StatusCode, resp.Header.Get("Location"))
	}
	if !signedIn(chrome) {
		t.Fatal("finish without pressing signed out everywhere")
	}

	// Old sign-in: the button goes straight to GitHub.
	ahead.Store(int64(auth.FreshSignIn + time.Minute))
	resp := do(firefox, http.MethodPost, signOutEverywherePath)
	want := "/login/github?next=" + url.QueryEscape(signOutEverywherePath)
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != want {
		t.Fatalf("old sign-in: %d %s, want %s", resp.StatusCode, resp.Header.Get("Location"), want)
	}
	if !signedIn(chrome) {
		t.Fatal("old sign-in: signed out everywhere before signing in again")
	}
	// Another account's mark isn't this one's.
	u, _ := url.Parse(srv.URL + signOutEverywherePath)
	firefox.Jar.SetCookies(u, []*http.Cookie{{Name: everywhereCookie, Value: "999", Path: signOutEverywherePath}})
	if resp := do(firefox, http.MethodGet, signOutEverywherePath); resp.Header.Get("Location") != "/account" || !signedIn(chrome) {
		t.Fatalf("another account's mark: %s, or signed out", resp.Header.Get("Location"))
	}
	// Back without a fresh sign-in (it didn't finish): nothing, and the
	// page says so.
	resp = do(firefox, http.MethodPost, signOutEverywherePath)
	if resp := do(firefox, http.MethodGet, signOutEverywherePath); resp.Header.Get("Location") != auth.SignInAgainPath || !signedIn(chrome) {
		t.Fatalf("no fresh sign-in: %s, or signed out", resp.Header.Get("Location"))
	}
	if _, page := get(t, firefox, srv.URL+auth.SignInAgainPath); !strings.Contains(page, "Nothing was signed out: GitHub didn&#39;t confirm a new sign-in. Press Sign out everywhere to try again.") {
		t.Errorf("no fresh sign-in: the page doesn't say nothing was signed out:\n%s", page)
	}
	// The mark is single use: pressing again, then GitHub's sign-in,
	// finishes it in one go.
	resp = do(firefox, http.MethodPost, signOutEverywherePath)
	back := signInAgain(firefox, resp.Header.Get("Location"))
	if back != signOutEverywherePath {
		t.Fatalf("sign-in came back to %q, want %q", back, signOutEverywherePath)
	}
	resp = do(firefox, http.MethodGet, back)
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != auth.SignedOutEverywherePath {
		t.Fatalf("finish: %d %s, want %s", resp.StatusCode, resp.Header.Get("Location"), auth.SignedOutEverywherePath)
	}
	if signedIn(chrome) || signedIn(firefox) {
		t.Error("finish: a browser is still signed in")
	}

	// Fresh sign-in: one click, no trip to GitHub.
	c := signInAs(t, srv, ff)
	d := signInAs(t, srv, ff)
	if resp := do(c, http.MethodPost, signOutEverywherePath); resp.Header.Get("Location") != auth.SignedOutEverywherePath || signedIn(d) {
		t.Fatalf("fresh sign-in: %s, or the other browser still signed in", resp.Header.Get("Location"))
	}

	// From another site: refused.
	e := signInAs(t, srv, ff)
	req, _ := http.NewRequest(http.MethodPost, srv.URL+signOutEverywherePath, nil)
	req.Header.Set("Origin", "https://evil.example")
	if resp, err := e.Do(req); err != nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("from another site: %v %v", resp, err)
	}
}

// #3249: Sign out on each other browser's row ends only that sign-in and
// says so; this browser's row has none; a row that's gone, someone else's
// sign-in and a made-up ID answer 404 with the same plain line, ending
// nothing.
func TestAccountSignOutOneBrowser(t *testing.T) {
	t.Parallel()

	db := sharedDB(t)
	srv, _ := sharedCopy(t, db, time.Now)
	firefox := signInAs(t, srv, "Mozilla/5.0 (X11; Linux x86_64; rv:140.0) Gecko/20100101 Firefox/140.0")
	chrome := signInAs(t, srv, "Mozilla/5.0 (Macintosh; Intel Mac OS X 14_0) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/140.0 Safari/537.36")
	safari := signInAs(t, srv, "Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.0 Mobile/15E148 Safari/604.1")

	// Someone else (user 2) signed in on the same server.
	n := time.Now()
	theirs := strings.Repeat("ab", 32)
	if _, err := db.SaveSignIn(context.Background(), auth.SavedSession{ID: theirs, User: auth.User{ID: 2, Login: "hubot"}, Token: []byte("sealed"),
		Created: n, Expires: n.Add(time.Hour), IdleUntil: n.Add(time.Hour), Device: "Chrome on Mac",
		Identity: auth.Identity{Provider: auth.ProviderGitHub, Issuer: "https://github.com", Subject: "2", Display: "hubot"}}, 10); err != nil {
		t.Fatal(err)
	}

	signedIn := func(c *http.Client) bool {
		t.Helper()
		st, _ := get(t, c, srv.URL+"/account")
		return st == http.StatusOK
	}
	press := func(c *http.Client, id string) (int, string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, srv.URL+signOutBrowserPath, strings.NewReader(url.Values{"id": {id}}.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", srv.URL)
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		// Without script the answer is a redirect to the page (so a
		// reload doesn't send the form again): follow it, the page says
		// what happened. The status returned is the press's own.
		if resp.StatusCode == http.StatusSeeOther {
			loc := resp.Header.Get("Location")
			if !strings.HasPrefix(loc, "/account?signed-out=") {
				t.Fatalf("redirected to %q, want /account?signed-out=…", loc)
			}
			_, page := get(t, c, srv.URL+loc)
			return resp.StatusCode, page
		}
		var b strings.Builder
		if _, err := io.Copy(&b, resp.Body); err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, b.String()
	}

	// The page: a Sign out on Chrome's and Safari's rows, none on this
	// browser's.
	list, err := db.AccountSignIns(context.Background(), 0, 1, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]string{}
	for _, s := range list {
		ids[s.Where] = s.ID
	}
	_, page := get(t, firefox, srv.URL+"/account")
	for _, want := range []string{
		`<input type="hidden" name="id" value="` + ids["Chrome on Mac"] + `"><button type="submit" aria-label="Sign out of Chrome on Mac">Sign out</button>`,
		`<input type="hidden" name="id" value="` + ids["Safari on iPhone"] + `"><button type="submit" aria-label="Sign out of Safari on iPhone">Sign out</button>`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("account page lacks %q", want)
		}
	}
	if strings.Contains(page, `value="`+ids["Firefox on Linux"]+`"`) || strings.Count(page, `action="/account/sign-out-browser"`) != 2 {
		t.Error("this browser's row has its own Sign out, or the count is off")
	}

	// Someone else's, a made-up ID, nothing: the same line, nothing
	// ended.
	for name, id := range map[string]string{"someone else's": theirs, "made up": strings.Repeat("cd", 32), "empty": "", "not an ID": "<b>x</b>"} {
		st, page := press(firefox, id)
		if st != http.StatusSeeOther || !strings.Contains(page, "That browser isn&#39;t signed in any more, so there was nothing to sign out.") {
			t.Errorf("%s: %d, or no plain line", name, st)
		}
	}
	if _, ok, err := db.LoadSignIn(context.Background(), theirs, time.Now()); err != nil || !ok {
		t.Fatalf("someone else's sign-in ended: %v %v", ok, err)
	}
	if !signedIn(chrome) || !signedIn(safari) {
		t.Fatal("a refused press signed a browser out")
	}
	// This browser's own row: refused, pointing at the page's Sign out.
	if st, page := press(firefox, ids["Firefox on Linux"]); st != http.StatusSeeOther || !strings.Contains(page, "top of the page to sign out here") || !signedIn(firefox) {
		t.Errorf("this browser's row: %d, or signed out", st)
	}

	// Chrome's row: only Chrome is signed out, and the page says so.
	st, page := press(firefox, ids["Chrome on Mac"])
	if st != http.StatusSeeOther || !strings.Contains(page, `<div class="ui-notice" role="status"><p>Signed out of that browser.</p></div>`) {
		t.Fatalf("sign out Chrome: %d\n%s", st, page)
	}
	if strings.Contains(page, `value="`+ids["Chrome on Mac"]+`"`) {
		t.Error("Chrome is still listed after signing it out")
	}
	if signedIn(chrome) {
		t.Error("Chrome is still signed in")
	}
	if !signedIn(firefox) || !signedIn(safari) {
		t.Error("signing out Chrome ended another browser")
	}
	// Pressed again (the row was already gone): said plainly.
	if st, page := press(firefox, ids["Chrome on Mac"]); st != http.StatusSeeOther || !strings.Contains(page, "That browser isn&#39;t signed in any more") {
		t.Errorf("again: %d", st)
	}

	// From another site: refused.
	req, _ := http.NewRequest(http.MethodPost, srv.URL+signOutBrowserPath, strings.NewReader(url.Values{"id": {ids["Safari on iPhone"]}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "https://evil.example")
	if resp, err := firefox.Do(req); err != nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("from another site: %v %v", resp, err)
	}
	if !signedIn(safari) {
		t.Error("a press from another site signed Safari out")
	}
}

// #3324: the page in the design's order: the answer card with Sign out of
// this browser (the page's only filled button), Where you're signed in,
// Messages from Mergepace, then More, whose folds start closed and say in
// their summary what they hold, with Sign out everywhere and Delete my
// account inside them.
func TestAccountPageOrderAndMore(t *testing.T) {
	t.Parallel()

	db := sharedDB(t)
	srv, _ := sharedCopy(t, db, time.Now)
	firefox := signInAs(t, srv, "Mozilla/5.0 (X11; Linux x86_64; rv:140.0) Gecko/20100101 Firefox/140.0")
	signInAs(t, srv, "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/140.0 Safari/537.36")
	_, page := get(t, firefox, srv.URL+"/account")

	at := -1
	for _, want := range []string{
		`<h1>Account</h1>`,
		`<h2 id="account-title">Signed in as octo</h2>`,
		`<button type="submit" class="primary">Sign out of this browser</button>`,
		`<h2 id="signins-title">Where you're signed in</h2>`,
		`<h2 id="messages-title">Messages from Mergepace</h2>`,
		`<h2 id="more-title">More</h2>`,
		`<details class="card" id="everywhere">`,
		`<summary><strong>Sign out everywhere</strong> · <span class="hint">2 places</span></summary>`,
		`Sign out everywhere</button>`,
		`<details class="card ask-first" id="delete-account">`,
		`<summary><span class="ask-go"><strong>Delete my account</strong> · <span class="hint">Asks first and lists what goes</span></span><span class="ask-back"><strong>Keep my account</strong></span></summary>`,
		`<form method="post" action="/account/delete"`,
	} {
		i := strings.Index(page, want)
		if i < 0 {
			t.Fatalf("account page lacks %q\n%s", want, page)
		}
		if i < at {
			t.Fatalf("account page has %q out of order\n%s", want, page)
		}
		at = i
	}
	if n := strings.Count(page, `class="primary"`); n != 1 {
		t.Errorf("%d filled buttons, want only Sign out of this browser", n)
	}
	// Both actions are inside More, not before it.
	more := strings.Index(page, `<h2 id="more-title">More</h2>`)
	for _, a := range []string{`action="/account/sign-out-everywhere"`, `action="/account/delete"`} {
		if i := strings.Index(page, a); i < more {
			t.Errorf("%s isn't inside More", a)
		}
	}
	if strings.Contains(page, `id="everywhere" open`) || strings.Contains(page, `id="delete-account" open`) {
		t.Error("a fold in More opens by itself")
	}
}

// #3324: Messages from Mergepace counts new notifications (the bell counts
// open items instead, #3629), and Open goes to Notifications; without notifications on this
// server, the row says so and still opens the page that explains it.
// Account counts what needs the person, as the bell does: lines nobody
// needs to act on (here, main is not red now) are not counted (#3245).
func TestAccountMessagesCount(t *testing.T) {
	t.Parallel()

	srv, _, c, st := notifySite(t)
	row := func(says string) string {
		return `<span class="ui-row-title">Notifications</span><span class="ui-row-line">` + says + `</span></div><div class="ui-row-side"><a class="button ui-act" href="/notifications">Open</a>`
	}
	add := func(keys ...string) {
		t.Helper()
		var items []notify.Item
		for _, k := range keys {
			items = append(items, notify.Item{Person: 1, Repo: "acme/app-" + k, Kind: notify.KindMainRed, Text: "Tests fail on main", Key: "main-red", At: time.Now()})
		}
		if _, err := st.AddItems(context.Background(), items); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		add  []string
		says string
		bell string
	}{
		{nil, "Nothing needs you", `<a id="bell" class="needs-pill" href="/notifications" hidden></a>`},
		{[]string{"a"}, "Nothing needs you", `<a id="bell" class="needs-pill" href="/notifications" hidden></a>`},
		{[]string{"b", "c", "d"}, "Nothing needs you", `<a id="bell" class="needs-pill" href="/notifications" hidden></a>`},
	} {
		add(tc.add...)
		_, page := get(t, c, srv.URL+"/account")
		if !strings.Contains(page, row(tc.says)) || !strings.Contains(page, tc.bell) {
			t.Errorf("%q: the row or the bell is wrong\n%s", tc.says, page)
		}
	}

	site, _ := signinServer(t)
	other, _ := signIn(t, site, "good")
	if _, page := get(t, other, site.URL+"/account"); !strings.Contains(page, row("Off on this server")) {
		t.Errorf("notifications off: the row doesn't say so\n%s", page)
	}
}
