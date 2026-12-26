package web

import (
	"crypto/tls"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/events"
)

func TestCrossSitePostRefusedWithPassword(t *testing.T) {
	t.Parallel()

	app, srv := tokenServer(t)
	app.UIToken = "pw"
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/connect/tokens", strings.NewReader("repo=acme/app"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.SetBasicAuth("", "pw")
	req.Header.Set("Origin", "https://evil.example")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-site post in password mode: %d, want 403", resp.StatusCode)
	}
	req, _ = http.NewRequest(http.MethodPost, srv.URL+"/connect/tokens", strings.NewReader("repo=acme/app"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.SetBasicAuth("", "pw")
	req.Header.Set("Origin", srv.URL)
	resp, _ = http.DefaultClient.Do(req)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("same-site post in password mode: %d, want 200", resp.StatusCode)
	}
}

// Two tokens are made on the page and one is cancelled: only the other
// still works, also after a restart.
func TestCancelOneToken(t *testing.T) {
	t.Parallel()

	app, srv := tokenServer(t)
	made := func(name string) (string, agenttoken.Claims) {
		code, body := tokenForm(t, http.DefaultClient, srv.URL+"/connect/tokens", "", url.Values{"repo": {"acme/app"}, "name": {name}})
		i := strings.Index(body, agenttoken.Prefix)
		if code != http.StatusOK || i < 0 {
			t.Fatalf("make: %d", code)
		}
		tok := body[i : i+strings.IndexAny(body[i:], "<\n ")]
		c, err := app.Tokens.Check(tok, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return tok, c
	}
	keep, _ := made("keep")
	gone, gc := made("gone")

	resp, err := http.Get(srv.URL + "/r/acme/app/agents?open=keys")
	if err != nil {
		t.Fatal(err)
	}
	page, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if n := strings.Count(string(page), `action="/connect/tokens/cancel"`); n != 2 {
		t.Fatalf("%d tokens listed with Cancel, want 2", n)
	}

	// A form from another site is refused.
	if code, _ := tokenForm(t, http.DefaultClient, srv.URL+"/connect/tokens/cancel", "https://evil.example", url.Values{"token": {gc.Nonce}}); code != http.StatusForbidden {
		t.Fatalf("cross-site cancel: %d, want 403", code)
	}
	if code, _ := call(t, "POST", srv.URL+"/api/v1/next", gone, `{"repo":"acme/app","agent":"a1"}`); code != http.StatusOK {
		t.Fatalf("token cancelled by a cross-site form: %d", code)
	}
	if code, _ := tokenForm(t, http.DefaultClient, srv.URL+"/connect/tokens/cancel", "", url.Values{"token": {"no-such-token"}}); code != http.StatusNotFound {
		t.Fatalf("unknown token: %d, want 404", code)
	}
	code, body := tokenForm(t, http.DefaultClient, srv.URL+"/connect/tokens/cancel", "", url.Values{"token": {gc.Nonce}})
	if code != http.StatusOK || !strings.Contains(body, "is cancelled") {
		t.Fatalf("cancel: %d", code)
	}
	if n := strings.Count(body, `action="/connect/tokens/cancel"`); n != 1 {
		t.Fatalf("%d tokens listed after the cancel, want 1", n)
	}

	check := func(srvURL string) {
		t.Helper()
		if code, body := call(t, "POST", srvURL+"/api/v1/next", gone, `{"repo":"acme/app","agent":"a1"}`); code != http.StatusUnauthorized ||
			!strings.Contains(body, "This access key was cancelled. Make a new one on the repository's Agents tab.") {
			t.Fatalf("cancelled token: %d %s", code, body)
		}
		if code, _ := call(t, "POST", srvURL+"/api/v1/next", keep, `{"repo":"acme/app","agent":"a1"}`); code != http.StatusOK {
			t.Fatalf("other token: %d", code)
		}
	}
	check(srv.URL)

	// After a restart, access keys wait until the saved list is read.
	saved := app.Issued.All(time.Now())
	app2, srv2 := tokenServer(t)
	app2.Issued.WaitForSaved()
	req, _ := http.NewRequest(http.MethodPost, srv2.URL+"/api/v1/next", strings.NewReader(`{"repo":"acme/app","agent":"a1"}`))
	req.Header.Set("Authorization", "Bearer "+keep)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Retry-After") == "" {
		t.Fatalf("before the saved list is read: %d Retry-After=%q, want 503 with Retry-After", resp.StatusCode, resp.Header.Get("Retry-After"))
	}
	app2.Issued.Restore(saved)
	check(srv2.URL)
}

// Signed in: only the maker (or an admin) cancels, and tokens of
// repositories you can't see are neither listed nor cancellable.
func TestCancelTokenSignedIn(t *testing.T) {
	t.Parallel()

	site, _, app := signinApp(t)
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	withPermission(t, app, "write") // making a token needs write access
	c, _ := signIn(t, site, "good") // octo, who can see acme/app only
	now := time.Now()
	_, theirs, _ := listed(t, app)(app.Tokens.Make("acme/app", "someone", now))
	_, hidden, _ := listed(t, app)(app.Tokens.Make("other/secret", "someone", now))
	for _, cl := range []agenttoken.Claims{theirs, hidden} {
		if err := app.Issued.Add(cl, now); err != nil {
			t.Fatal(err)
		}
	}
	code, body := tokenForm(t, c, site.URL+"/connect/tokens", site.URL, url.Values{"repo": {"acme/app"}})
	i := strings.Index(body, agenttoken.Prefix)
	if code != http.StatusOK || i < 0 {
		t.Fatalf("make: %d", code)
	}
	mine, _ := app.Tokens.Check(body[i:i+strings.IndexAny(body[i:], "<\n ")], now)

	resp, err := c.Get(site.URL + "/r/acme/app/agents?open=keys")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	page := string(b)
	if strings.Contains(page, "other/secret") || strings.Contains(page, hidden.Nonce) {
		t.Fatal("another repository's token is listed")
	}
	if !strings.Contains(page, "someone") || strings.Contains(page, theirs.Nonce) || !strings.Contains(page, mine.Nonce) {
		t.Fatal("want both acme/app tokens listed, with Cancel on octo's own only")
	}

	cancel := func(nonce string) int {
		code, _ := tokenForm(t, c, site.URL+"/connect/tokens/cancel", site.URL, url.Values{"token": {nonce}})
		return code
	}
	if code := cancel(hidden.Nonce); code != http.StatusNotFound {
		t.Fatalf("a repository you can't see: %d, want 404", code)
	}
	if code := cancel(theirs.Nonce); code != http.StatusForbidden {
		t.Fatalf("neither maker nor admin: %d, want 403", code)
	}
	if code := cancel(mine.Nonce); code != http.StatusOK {
		t.Fatalf("the maker: %d, want 200", code)
	}
	for nonce, want := range map[string]bool{theirs.Nonce: false, hidden.Nonce: false, mine.Nonce: true} {
		if got, _ := app.Issued.Get(nonce); !got.Cancelled.IsZero() != want {
			t.Errorf("token %s cancelled = %v, want %v", nonce, !got.Cancelled.IsZero(), want)
		}
	}
}

// Only an admin makes a repository-owned key (#388).
func TestOwnedKeyNeedsAdmin(t *testing.T) {
	t.Parallel()

	site, _, app := signinApp(t)
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	withPermission(t, app, "write")
	c, _ := signIn(t, site, "good")
	code, body := tokenForm(t, c, site.URL+"/connect/tokens", site.URL, url.Values{"repo": {"acme/app"}, "owned": {"1"}})
	if code != http.StatusUnprocessableEntity || !strings.Contains(body, "Only an admin of acme/app can make a repository-owned key") {
		t.Fatalf("owned key by a writer: %d", code)
	}
	for _, tk := range app.Issued.All(time.Now()) {
		if tk.Owned {
			t.Fatal("an owned key was made")
		}
	}
}

// The last-repository cookie is Secure when the public address is https
// (in any case) or the request came over TLS.
func TestLastRepoCookieSecure(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		public string
		tls    bool
		secure bool
	}{
		{"https://mergepace.example", false, true},
		{"HTTPS://Mergepace.example", false, true},
		{"http://mergepace.example", false, false},
		{"http://mergepace.example", true, true},
	} {
		s := &Server{PublicURL: tc.public}
		r := httptest.NewRequest(http.MethodGet, "http://mergepace.example/", nil)
		if tc.tls {
			r.TLS = &tls.ConnectionState{}
		}
		rec := httptest.NewRecorder()
		s.rememberRepo(rec, r, "acme/app")
		var ck *http.Cookie
		for _, c := range rec.Result().Cookies() {
			if c.Name == lastRepoCookie {
				ck = c
			}
		}
		if ck == nil || ck.Secure != tc.secure || !ck.HttpOnly {
			t.Errorf("public %q, tls %v: cookie %+v, want Secure %v", tc.public, tc.tls, ck, tc.secure)
		}
	}
}

// A key made on the page keeps the name typed (trimmed), or "Access key"
// when none is; a name that can't be kept makes no key and says why.
func TestMakeTokenTakesName(t *testing.T) {
	t.Parallel()

	app, srv := tokenServer(t)
	for in, want := range map[string]string{"  laptop-1 ": "laptop-1", "": agenttoken.DefaultName} {
		code, body := tokenForm(t, http.DefaultClient, srv.URL+"/connect/tokens", "", url.Values{"repo": {"acme/app"}, "name": {in}})
		i := strings.Index(body, agenttoken.Prefix)
		if code != http.StatusOK || i < 0 {
			t.Fatalf("make %q: %d", in, code)
		}
		c, err := app.Tokens.Check(body[i:i+strings.IndexAny(body[i:], "<\n ")], time.Now())
		if err != nil {
			t.Fatal(err)
		}
		got, _ := app.Issued.Get(c.Nonce)
		if got.Name != want || got.Shown != c.Nonce[:agenttoken.ShownLen] {
			t.Fatalf("name %q: kept %q shown %q", in, got.Name, got.Shown)
		}
	}
	// Each key made is one audit event: who (no sign-in here), the role
	// and repository, never the key or anything of it (#5085).
	made := kindEvents(app, events.WorkerKeyMade)
	if len(made) != 2 {
		t.Fatalf("%d access key events, want 2: %+v", len(made), made)
	}
	for _, e := range made {
		if e.Agent != "someone on the pages" || e.Detail != "access key for acme/app" || strings.Contains(e.Detail, agenttoken.Prefix) {
			t.Errorf("access key event %+v", e)
		}
	}
	before := len(app.Issued.All(time.Now()))
	for _, bad := range []string{strings.Repeat("a", 61), "two\nlines"} {
		code, body := tokenForm(t, http.DefaultClient, srv.URL+"/connect/tokens", "", url.Values{"repo": {"acme/app"}, "name": {bad}})
		if code != http.StatusUnprocessableEntity || !strings.Contains(body, "up to 60 characters on one line") || strings.Contains(body, agenttoken.Prefix) {
			t.Fatalf("bad name %q: %d", bad, code)
		}
	}
	if n := len(app.Issued.All(time.Now())); n != before {
		t.Fatalf("%d keys made with bad names", n-before)
	}
	if n := len(kindEvents(app, events.WorkerKeyMade)); n != 2 {
		t.Fatalf("a refused key added an event: %d", n)
	}
}

// "Cancel every key here": every working access key of that repository is
// refused at once, other repositories' keys keep working, one event says
// who and how many; a form from another site is refused.
func TestCancelAllTokens(t *testing.T) {
	t.Parallel()

	app, srv := tokenServer(t)
	now := time.Now()
	var here []string
	for i := 0; i < 2; i++ {
		tok, c, _ := app.Tokens.Make("acme/app", "", now)
		if err := app.Issued.Add(c, now); err != nil {
			t.Fatal(err)
		}
		here = append(here, tok)
	}
	other, oc, _ := app.Tokens.Make("acme/other", "", now)
	if err := app.Issued.Add(oc, now); err != nil {
		t.Fatal(err)
	}
	u := srv.URL + "/r/acme/app/agents/keys/cancel-all"
	if code, _ := tokenForm(t, http.DefaultClient, u, "https://evil.example", nil); code != http.StatusForbidden {
		t.Fatalf("cross-site: %d, want 403", code)
	}
	if code, _ := call(t, "POST", srv.URL+"/api/v1/next", here[0], `{"repo":"acme/app","agent":"a1"}`); code != http.StatusOK {
		t.Fatalf("key cancelled by a cross-site form: %d", code)
	}
	if code, _ := call(t, "POST", u, here[0], ""); code != http.StatusForbidden {
		t.Fatalf("with a key instead of the page: %d, want 403", code)
	}
	code, body := tokenForm(t, http.DefaultClient, u, "", nil)
	if code != http.StatusOK || !strings.Contains(body, "2 access keys for acme/app cancelled") {
		t.Fatalf("cancel all: %d", code)
	}
	for _, tok := range here {
		if code, _ := call(t, "POST", srv.URL+"/api/v1/next", tok, `{"repo":"acme/app","agent":"a1"}`); code != http.StatusUnauthorized {
			t.Fatalf("cancelled key: %d, want 401", code)
		}
	}
	if _, err := app.Issued.Check(app.Tokens, other, time.Now()); err != nil {
		t.Fatalf("another repository's key: %v", err)
	}
	var logged []events.Event
	for _, e := range app.Events.Recent("acme/app", 100) {
		if e.Kind == events.TokenCancelledAll {
			logged = append(logged, e)
		}
	}
	if len(logged) != 1 || logged[0].Detail != "2 access keys" || logged[0].Agent == "" {
		t.Fatalf("events: %+v", logged)
	}
	code, body = tokenForm(t, http.DefaultClient, u, "", nil)
	if code != http.StatusOK || !strings.Contains(body, "nothing to cancel") {
		t.Fatalf("again: %d", code)
	}
	if n := len(app.Events.Recent("acme/app", 100)); n == 0 {
		t.Fatal("no events")
	}
	for _, e := range app.Events.Recent("acme/app", 100) {
		if e.Kind == events.TokenCancelledAll && e.Detail != "2 access keys" {
			t.Fatalf("a second event for nothing cancelled: %+v", e)
		}
	}
}

// Signed in, cancelling every key needs write access, asked fresh; the
// event names who.
func TestCancelAllTokensNeedsWrite(t *testing.T) {
	t.Parallel()

	site, app, h, c := signedInMergeSite(t) // octo
	clock := &firstClock{}
	app.Now = clock.now
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	setPerm := func(perm string) { h.mu.Lock(); h.octo = perm; h.mu.Unlock() }
	setPerm("read")
	now := time.Now()
	_, kc, _ := app.Tokens.Make("acme/app", "someone", now)
	if err := app.Issued.Add(kc, now); err != nil {
		t.Fatal(err)
	}
	u := site.URL + "/r/acme/app/agents/keys/cancel-all"
	if code, body := tokenForm(t, c, u, site.URL, nil); code != http.StatusForbidden || !strings.Contains(body, "Only people with write access to acme/app") {
		t.Fatalf("read only: %d", code)
	}
	if got, _ := app.Issued.Get(kc.Nonce); !got.Cancelled.IsZero() {
		t.Fatal("cancelled by someone who can only read")
	}
	setPerm("write")
	clock.add(time.Minute) // a refusal is kept for a minute (#1643)
	if code, body := tokenForm(t, c, u, site.URL, nil); code != http.StatusOK || !strings.Contains(body, "1 access key for acme/app cancelled") {
		t.Fatalf("write: %d", code)
	}
	if got, _ := app.Issued.Get(kc.Nonce); got.Cancelled.IsZero() || got.CancelledBy != "octo" {
		t.Fatalf("key: %+v", got)
	}
	found := false
	for _, e := range app.Events.Recent("acme/app", 100) {
		found = found || (e.Kind == events.TokenCancelledAll && e.Agent == "octo" && e.Detail == "1 access key")
	}
	if !found {
		t.Fatal("no token_cancelled_all event by octo")
	}
}
