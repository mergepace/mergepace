package web

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/oauth"
	"github.com/mergepace/mergepace/internal/store"
)

// twoGitHubUsers is fakeOAuth with a second person: the code "two" signs
// in octo-two (user 2).
func twoGitHubUsers(t *testing.T) *httptest.Server {
	t.Helper()
	base := fakeOAuth(t)
	t.Cleanup(base.Close)
	u, _ := url.Parse(base.URL)
	proxy := httputil.NewSingleHostReverseProxy(u)
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/login/oauth/access_token":
			b, _ := io.ReadAll(r.Body)
			if v, _ := url.ParseQuery(string(b)); v.Get("code") == "two" && v.Get("client_secret") == "sec" {
				io.WriteString(w, `{"access_token":"ghu_two","expires_in":28800}`)
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(b))
		case "/user":
			if r.Header.Get("Authorization") == "Bearer ghu_two" {
				io.WriteString(w, `{"login":"octo-two","id":2}`)
				return
			}
		}
		proxy.ServeHTTP(w, r)
	}))
}

// linkSite is companySite with a second GitHub person and a sign-in
// clock ahead of the real one by *ahead.
func linkSite(t *testing.T) (*httptest.Server, *store.DB, *atomic.Int64) {
	t.Helper()
	var ahead atomic.Int64
	site, db, _ := companySiteOn(t, twoGitHubUsers(t), func() time.Time { return time.Now().Add(time.Duration(ahead.Load())) })
	return site, db, &ahead
}

// linkPost sends the account page's form at path from c, with origin as
// its Origin ("" for none): the answer's status, where it goes and its
// page.
func linkPost(t *testing.T, c *http.Client, site, path string, v url.Values, origin string) (int, string, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, site+path, strings.NewReader(v.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header.Get("Location"), string(b)
}

// comeBack follows a link's start (an answer sending the browser to the
// second sign-in with a state) back to callback with code, from c.
func comeBack(t *testing.T, c *http.Client, site, start, callback, code string) *http.Response {
	t.Helper()
	loc, err := url.Parse(start)
	if err != nil || loc.Query().Get("state") == "" {
		t.Fatalf("no sign-in to come back from: %q", start)
	}
	resp, err := c.Get(site + callback + "?code=" + code + "&state=" + url.QueryEscape(loc.Query().Get("state")))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp
}

// identities is account's sign-in methods.
func identities(t *testing.T, db *store.DB, account int64) []store.LinkedIdentity {
	t.Helper()
	list, err := db.AccountIdentities(context.Background(), account)
	if err != nil {
		t.Fatal(err)
	}
	return list
}

// Linking a second GitHub account: only a same-origin POST starts it, the
// second sign-in comes back to the confirmation (signing nobody in and
// making no account), a same-origin POST links it once, the next
// sign-in shows the notice once, and the linked account then signs in to
// the same Mergepace account. Unlink ends its sign-ins; the one in use
// stays.
func TestLinkSecondGitHub(t *testing.T) {
	t.Parallel()
	site, db, _ := linkSite(t)
	c, _ := signIn(t, site, "good")
	before := sessionOf(t, site, db, c)
	acc := before.User.AccountID

	_, page := get(t, c, site.URL+"/settings?open=signin")
	for _, want := range []string{"Sign-in methods", "octo (GitHub)", "You&#39;re signed in with it here", "Link a GitHub account", "Link your company's sign-in"} {
		if !strings.Contains(page, want) {
			t.Errorf("account page: no %q", want)
		}
	}

	// Another site can't start one.
	if code, _, _ := linkPost(t, c, site.URL, linkGitHubPath, nil, "https://evil.example"); code != http.StatusForbidden {
		t.Fatalf("a link started from another site: %d", code)
	}
	// The form is boosted: htmx is told to open GitHub, since a background
	// request to another site is blocked by the browser.
	hx, _ := http.NewRequest(http.MethodPost, site.URL+linkGitHubPath, nil)
	hx.Header.Set("Origin", site.URL)
	hx.Header.Set("HX-Request", "true")
	hx.Header.Set("HX-Boosted", "true")
	boosted, err := c.Do(hx)
	if err != nil {
		t.Fatal(err)
	}
	boosted.Body.Close()
	if to := boosted.Header.Get("HX-Redirect"); boosted.StatusCode != http.StatusOK || !strings.Contains(to, "/login/oauth/authorize") {
		t.Fatalf("Link a GitHub account, boosted: %d, HX-Redirect %q", boosted.StatusCode, to)
	}
	code, start, _ := linkPost(t, c, site.URL, linkGitHubPath, nil, site.URL)
	if code != http.StatusSeeOther || !strings.Contains(start, "/login/oauth/authorize") || !strings.Contains(start, "prompt=select_account") {
		t.Fatalf("Link a GitHub account: %d %s", code, start)
	}
	resp := comeBack(t, c, site.URL, start, "/auth/callback", "two")
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != auth.LinkPath {
		t.Fatalf("the second sign-in: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	if now := sessionOf(t, site, db, c); now.ID != before.ID || now.User.ID != 1 {
		t.Fatalf("the second sign-in replaced the session: %+v", now.User)
	}
	_, page = get(t, c, site.URL+auth.LinkPath)
	// No "Move it here": octo-two has no account of its own.
	if !strings.Contains(page, "Link octo-two (GitHub) to your Mergepace account?") || strings.Contains(page, "Move it here") {
		t.Fatalf("confirmation page:\n%s", page)
	}
	if len(identities(t, db, acc)) != 1 {
		t.Fatal("linked before the confirmation")
	}

	// Confirming needs the same origin too.
	if code, _, _ := linkPost(t, c, site.URL, auth.LinkPath, nil, ""); code != http.StatusForbidden || len(identities(t, db, acc)) != 1 {
		t.Fatalf("a confirmation without an origin: %d", code)
	}
	if code, to, body := linkPost(t, c, site.URL, auth.LinkPath, nil, site.URL); code != http.StatusSeeOther || to != "/settings?open=signin&changed=linked" {
		t.Fatalf("Link: %d %s %s", code, to, body)
	}
	list := identities(t, db, acc)
	if len(list) != 2 || list[1].Identity.Subject != "2" || list[1].Identity.Display != "octo-two" {
		t.Fatalf("after linking: %+v", list)
	}
	// The proof is used up.
	if code, _, body := linkPost(t, c, site.URL, auth.LinkPath, nil, site.URL); code != http.StatusBadRequest || !strings.Contains(body, "has expired") {
		t.Fatalf("confirming again: %d", code)
	}

	// The next sign-in shows the notice first, once, then goes on.
	c2, resp := signIn(t, site, "good")
	if resp.Header.Get("Location") != "/account?next=%2Fconnect" {
		t.Fatalf("next sign-in goes to %q", resp.Header.Get("Location"))
	}
	_, page = get(t, c2, site.URL+"/settings?next=%2Fconnect&open=signin") // where /account leads
	if !strings.Contains(page, "GitHub octo-two was linked on") || !strings.Contains(page, "Not you? Unlink it and sign out everywhere.") ||
		!strings.Contains(page, `href="/connect"`) {
		t.Fatalf("no notice on the next sign-in:\n%s", page)
	}
	if _, page = get(t, c2, site.URL+"/settings?open=signin"); strings.Contains(page, "was linked on") {
		t.Fatal("the notice showed twice")
	}

	// octo-two now signs in to the same account.
	c3, _ := signIn(t, site, "two")
	if got := sessionOf(t, site, db, c3).User.AccountID; got != acc {
		t.Fatalf("octo-two signed in to account %d, want %d", got, acc)
	}

	// Unlink: not the one this browser uses; octo-two's sign-ins end.
	if code, _, body := linkPost(t, c, site.URL, unlinkPath, url.Values{"id": {strconv.FormatInt(list[0].ID, 10)}}, site.URL); code != http.StatusConflict ||
		!strings.Contains(body, "You&#39;re signed in with this method") {
		t.Fatalf("unlinking the method in use: %d", code)
	}
	if code, to, _ := linkPost(t, c, site.URL, unlinkPath, url.Values{"id": {strconv.FormatInt(list[1].ID, 10)}}, site.URL); code != http.StatusSeeOther || to != "/settings?open=signin&changed=unlinked" {
		t.Fatalf("Unlink: %d %s", code, to)
	}
	if len(identities(t, db, acc)) != 1 {
		t.Fatal("still linked")
	}
	if code, _ := get(t, c3, site.URL+"/settings?open=signin"); code == http.StatusOK {
		t.Fatal("octo-two's session outlived the unlink")
	}
}

// Linking a company's sign-in: a return in another browser never links;
// an identity on its own lone, empty account moves only when confirmed,
// that account and its sessions going; the company sign-in then lands on
// the account it moved to.
func TestLinkCompanyAndMove(t *testing.T) {
	t.Parallel()
	site, db, _ := linkSite(t)
	ana := noFollowT(t)
	if resp := companySignInFlow(t, site, ana, "fabrikam"); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("Ana's company sign-in: %d", resp.StatusCode)
	}
	anaAcc := sessionOf(t, site, db, ana).User.AccountID

	c, _ := signIn(t, site, "good")
	acc := sessionOf(t, site, db, c).User.AccountID
	code, start, _ := linkPost(t, c, site.URL, linkCompanyPath, url.Values{"org": {"fabrikam"}}, site.URL)
	if code != http.StatusSeeOther || !strings.HasPrefix(start, "https://idp.example/") {
		t.Fatalf("Link your company's sign-in: %d %s", code, start)
	}
	// A boosted press that goes wrong gets the page with the problem,
	// as 200: htmx swaps in no other answer.
	req, _ := http.NewRequest(http.MethodPost, site.URL+linkCompanyPath, strings.NewReader("org=nowhere"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", site.URL)
	req.Header.Set("HX-Request", "true")
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(b), "nowhere has no company sign-in on Mergepace") {
		t.Fatalf("a boosted press with an unknown organization: %d", resp.StatusCode)
	}
	// Brought back in another browser: no link, no proof.
	other := noFollowT(t)
	if resp := comeBack(t, other, site.URL, start, companyCallbackPath, "the-code"); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("a return in another browser: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	if resp := comeBack(t, c, site.URL, start, companyCallbackPath, "the-code"); resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != auth.LinkPath {
		t.Fatalf("the company sign-in: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	_, page := get(t, c, site.URL+auth.LinkPath)
	if !strings.Contains(page, "Link Ana Lima (fabrikam&#39;s company sign-in) to your Mergepace account?") ||
		!strings.Contains(page, "Move it here: your other Mergepace account (made") {
		t.Fatalf("confirmation page:\n%s", page)
	}
	// Link without confirming the move moves nothing.
	if code, _, body := linkPost(t, c, site.URL, auth.LinkPath, nil, site.URL); code != http.StatusConflict || !strings.Contains(body, "Confirm moving it here") {
		t.Fatalf("Link without the move: %d", code)
	}
	if code, to, _ := linkPost(t, c, site.URL, auth.LinkPath, url.Values{"move": {"1"}}, site.URL); code != http.StatusSeeOther || to != "/settings?open=signin&changed=moved" {
		t.Fatalf("Move it here: %d %s", code, to)
	}
	if len(identities(t, db, anaAcc)) != 0 || len(identities(t, db, acc)) != 2 {
		t.Fatal("not moved")
	}
	if code, _ := get(t, ana, site.URL+"/settings?open=signin"); code == http.StatusOK {
		t.Fatal("the moved account's session outlived it")
	}
	again := noFollowT(t)
	companySignInFlow(t, site, again, "fabrikam")
	if got := sessionOf(t, site, db, again).User.AccountID; got != acc {
		t.Fatalf("the company sign-in landed on account %d, want %d", got, acc)
	}
}

// Without a sign-in less than 10 minutes old in this browser, Link
// another, Unlink, the confirmation and Delete my account change nothing:
// each goes to a new GitHub sign-in, back to the account page.
func TestAccountChangesNeedFreshSignIn(t *testing.T) {
	t.Parallel()
	site, db, ahead := linkSite(t)
	c, _ := signIn(t, site, "good")
	acc := sessionOf(t, site, db, c).User.AccountID
	ahead.Store(int64(auth.FreshSignIn + time.Minute))

	_, page := get(t, c, site.URL+"/settings?open=signin")
	if !strings.Contains(page, "Changing them asks you to sign in with GitHub first") {
		t.Error("the account page doesn't say a new sign-in comes first")
	}
	again := "/login/github?next=%2Fsettings%3Fopen%3Dsignin"
	for _, f := range []struct {
		path string
		v    url.Values
	}{
		{linkGitHubPath, nil},
		{linkCompanyPath, url.Values{"org": {"fabrikam"}}},
		{unlinkPath, url.Values{"id": {"1"}}},
		{auth.LinkPath, nil},
		{"/account/delete", url.Values{"confirm": {"octo"}}},
	} {
		want := again
		if f.path == "/account/delete" {
			want = "/login/github?next=%2Fsettings%3Fopen%3Ddelme"
		}
		if code, to, _ := linkPost(t, c, site.URL, f.path, f.v, site.URL); code != http.StatusSeeOther || to != want {
			t.Errorf("%s with an old sign-in: %d %s; want a new sign-in first", f.path, code, to)
		}
	}
	if len(identities(t, db, acc)) != 1 {
		t.Fatal("changed with an old sign-in")
	}
	// A new sign-in, then it works.
	c2, _ := signIn(t, site, "good")
	if code, to, _ := linkPost(t, c2, site.URL, linkGitHubPath, nil, site.URL); code != http.StatusSeeOther || !strings.Contains(to, "/login/oauth/authorize") {
		t.Fatalf("after a new sign-in: %d %s", code, to)
	}
}

// A company-only account: its page, linking its first GitHub account
// through its company, nothing else through the company alone, and
// deleting itself.
func TestCompanyOnlyAccount(t *testing.T) {
	t.Parallel()
	site, db, _ := linkSite(t)
	ana := noFollowT(t)
	companySignInFlow(t, site, ana, "fabrikam")
	acc := sessionOf(t, site, db, ana).User.AccountID

	code, page := get(t, ana, site.URL+"/settings?open=signin")
	if code != http.StatusOK {
		t.Fatalf("company-only account page: %d\n%s", code, page)
	}
	has(t, page, "Signed in as Ana Lima", "Ana Lima (fabrikam&#39;s company sign-in)", "Link a GitHub account",
		"Signing out everywhere needs a sign-in with GitHub")
	lacks(t, page, "Link your company's sign-in")
	// Where it's signed in is listed, with no Sign out it can't do.
	if !strings.Contains(page, "This browser") || strings.Contains(page, "couldn&#39;t read where you&#39;re signed in") {
		t.Errorf("company-only account page: where it's signed in isn't listed")
	}
	// Nothing but GitHub through the company alone.
	if code, to, _ := linkPost(t, ana, site.URL, linkCompanyPath, url.Values{"org": {"fabrikam"}}, site.URL); code != http.StatusSeeOther || to != "/login/github?next=%2Fsettings%3Fopen%3Dsignin" {
		t.Fatalf("linking a company through the company: %d %s", code, to)
	}
	code, start, _ := linkPost(t, ana, site.URL, linkGitHubPath, nil, site.URL)
	if code != http.StatusSeeOther || !strings.Contains(start, "/login/oauth/authorize") {
		t.Fatalf("Link a GitHub account: %d %s", code, start)
	}
	if resp := comeBack(t, ana, site.URL, start, "/auth/callback", "good"); resp.Header.Get("Location") != auth.LinkPath {
		t.Fatalf("GitHub sign-in: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	if code, to, _ := linkPost(t, ana, site.URL, auth.LinkPath, nil, site.URL); code != http.StatusSeeOther || to != "/settings?open=signin&changed=linked" {
		t.Fatalf("Link: %d %s", code, to)
	}
	if list := identities(t, db, acc); len(list) != 2 || list[1].Identity.Provider != auth.ProviderGitHub {
		t.Fatalf("after linking GitHub: %+v", list)
	}
	// A second GitHub account through the company alone is refused.
	_, start, _ = linkPost(t, ana, site.URL, linkGitHubPath, nil, site.URL)
	comeBack(t, ana, site.URL, start, "/auth/callback", "two")
	if code, _, body := linkPost(t, ana, site.URL, auth.LinkPath, nil, site.URL); code != http.StatusConflict ||
		!strings.Contains(body, "you can link your first GitHub account and nothing else") {
		t.Fatalf("a second GitHub account through the company: %d", code)
	}
	// Unlinking is never through the company alone.
	if code, to, _ := linkPost(t, ana, site.URL, unlinkPath, url.Values{"id": {"1"}}, site.URL); code != http.StatusSeeOther || to != "/login/github?next=%2Fsettings%3Fopen%3Dsignin" {
		t.Fatalf("unlink through the company: %d %s", code, to)
	}

	// Deleting a company-only account: another one, fresh, then old.
	bo := noFollowT(t)
	companySignInFlow(t, site, bo, "fabrikam") // the same person: now on octo's account
	if got := sessionOf(t, site, db, bo).User.AccountID; got != acc {
		t.Fatalf("company sign-in after linking: account %d, want %d", got, acc)
	}
	if code, _, body := linkPost(t, bo, site.URL, "/account/delete", url.Values{"confirm": {"Ana Lima"}}, site.URL); code != http.StatusConflict ||
		!strings.Contains(body, "This account has a GitHub sign-in") {
		t.Fatalf("deleting an account with GitHub through the company: %d", code)
	}
}

// A company-only account deletes itself with a fresh sign-in through its
// company and its name typed; with an old one it goes to sign in first.
func TestCompanyOnlyDelete(t *testing.T) {
	t.Parallel()
	site, db, ahead := linkSite(t)
	ana := noFollowT(t)
	companySignInFlow(t, site, ana, "fabrikam")
	acc := sessionOf(t, site, db, ana).User.AccountID

	if code, _, body := linkPost(t, ana, site.URL, "/account/delete", url.Values{"confirm": {"someone"}}, site.URL); code != http.StatusBadRequest ||
		!strings.Contains(body, "Type Ana Lima to delete your account.") {
		t.Fatalf("wrong name: %d", code)
	}
	ahead.Store(int64(auth.FreshSignIn + time.Minute))
	if code, to, _ := linkPost(t, ana, site.URL, "/account/delete", url.Values{"confirm": {"Ana Lima"}}, site.URL); code != http.StatusSeeOther || to != "/login?next=%2Fsettings%3Fopen%3Ddelme" {
		t.Fatalf("old sign-in: %d %s", code, to)
	}
	ahead.Store(0)
	if code, to, _ := linkPost(t, ana, site.URL, "/account/delete", url.Values{"confirm": {"Ana Lima"}}, site.URL); code != http.StatusSeeOther || to != accountDeletedPath {
		t.Fatalf("delete: %d %s", code, to)
	}
	if len(identities(t, db, acc)) != 0 {
		t.Fatal("the account was kept")
	}
}

// A company-only account tied to a GitHub user's agent key (through an
// agent app allowed while it had that GitHub sign-in) isn't deleted: the
// page says what to do first.
func TestCompanyOnlyDeleteMade(t *testing.T) {
	t.Parallel()
	site, db, _ := linkSite(t)
	ana := noFollowT(t)
	companySignInFlow(t, site, ana, "fabrikam")
	acc := sessionOf(t, site, db, ana).User.AccountID
	// The account had GitHub user 9, allowed an agent app with it, which
	// made a key, and then GitHub was unlinked.
	n := time.Now()
	ctx := context.Background()
	gh := auth.Identity{Provider: auth.ProviderGitHub, Issuer: "https://github.com", Subject: "9", Display: "ana-gh"}
	if _, err := db.LinkIdentity(ctx, store.LinkRequest{Account: acc, Identity: gh, Now: n}); err != nil {
		t.Fatal(err)
	}
	if err := db.SpendCode(context.Background(), "code-ana", n.Add(time.Minute), "grant-ana",
		oauth.Grant{User: 9, Gen: 1, Created: n, Expires: n.Add(24 * time.Hour), Approved: n, Account: acc}, n, 10, 20); err != nil {
		t.Fatal(err)
	}
	if err := db.Keys().Insert(context.Background(), agenttoken.Issued{Nonce: "n-ana", Repo: "acme/app", By: "ana-gh",
		Issued: n, Expires: n.Add(24 * time.Hour), MakerID: 9}, n); err != nil {
		t.Fatal(err)
	}
	list := identities(t, db, acc)
	if len(list) != 2 {
		t.Fatalf("identities: %+v", list)
	}
	if _, err := db.UnlinkIdentity(ctx, acc, list[1].ID, list[0].Identity, n); err != nil {
		t.Fatal(err)
	}
	if code, _, body := linkPost(t, ana, site.URL, "/account/delete", url.Values{"confirm": {"Ana Lima"}}, site.URL); code != http.StatusConflict ||
		!strings.Contains(body, "Sign in with that GitHub account once") {
		t.Fatalf("deleting an account tied to a key: %d", code)
	}
	if len(identities(t, db, acc)) != 1 {
		t.Fatal("the refused account was deleted")
	}
}
