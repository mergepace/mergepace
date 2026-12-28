package web

import (
	"context"
	"fmt"
	"html"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
)

// fakeClock is a time the test moves forward.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *fakeClock) Add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// pwServer runs the app in password mode ("pw").
func pwServer(t *testing.T) (*Server, *httptest.Server, *fakeClock) {
	t.Helper()
	gh := fakeGitHub(t)
	t.Cleanup(gh.Close)
	app, err := New(&github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	clock := &fakeClock{t: time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC)}
	app.Now = clock.Now
	app.UIToken = "pw"
	app.PublicURL = ""
	srv := serveApp(t, app)
	return app, srv, clock
}

// typePassword posts the Sign in form and returns the answer and its body.
func typePassword(t *testing.T, c *http.Client, srv *httptest.Server, password, next string) (*http.Response, string) {
	t.Helper()
	form := url.Values{"password": {password}}
	if next != "" {
		form.Set("next", next)
	}
	resp, err := c.PostForm(srv.URL+"/login", form)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, html.UnescapeString(string(b))
}

func pwCookie(resp *http.Response) *http.Cookie {
	for _, c := range resp.Cookies() {
		if c.Name == "mp_pw" || c.Name == "__Host-mp_pw" {
			return c
		}
	}
	return nil
}

func browserGet(t *testing.T, c *http.Client, u string, hx bool) *http.Response {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, u, nil)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,*/*;q=0.8")
	if hx {
		req.Header.Set("HX-Request", "true")
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp
}

// Whatever the way in, the page says why it shows when another page was
// asked for: a link opened signed out, or a sign-in that ended.
func TestSignInPageSaysWhatOpensNext(t *testing.T) {
	t.Parallel()

	_, password, _ := pwServer(t)
	github, _ := signinServer(t)
	for _, srv := range []*httptest.Server{password, github} {
		const why = "Sign in to open the page you asked for."
		if _, body := get(t, noFollow(), srv.URL+"/login?next="+url.QueryEscape("/r/acme/app/rules")); !strings.Contains(body, why) {
			t.Errorf("a page was asked for, and the sign-in page doesn't say so:\n%s", body)
		}
		if _, body := get(t, noFollow(), srv.URL+"/login"); strings.Contains(body, why) {
			t.Error("no page was asked for, and the sign-in page says one was")
		}
	}
}

func TestPasswordPage(t *testing.T) {
	t.Parallel()

	_, srv, _ := pwServer(t)
	code, body := get(t, srv.Client(), srv.URL+"/login?next="+url.QueryEscape("/connect"))
	body = html.UnescapeString(body)
	if code != http.StatusOK {
		t.Fatalf("sign-in page: %d", code)
	}
	for _, want := range []string{
		"<h1>Sign in or sign up</h1>",
		"This server uses one shared password, set by whoever runs it.",
		`<input type="password" name="password" autocomplete="current-password">`,
		`<button type="submit" class="primary">Sign in</button>`,
		`<input type="hidden" name="next" value="/connect">`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("sign-in page is missing %q", want)
		}
	}
	for _, not := range []string{"Sign in with GitHub", "You're signed out.", `role="alert"`, "/connect\">Add an agent"} {
		if strings.Contains(body, not) {
			t.Errorf("sign-in page shouldn't show %q", not)
		}
	}
	// A next that leaves the site isn't kept.
	if _, body := get(t, srv.Client(), srv.URL+"/login?next="+url.QueryEscape("//evil.example")); strings.Contains(body, "evil") {
		t.Error("the page kept an unsafe next")
	}
}

func TestPasswordSignInAndOut(t *testing.T) {
	t.Parallel()

	_, srv, _ := pwServer(t)
	c := noFollow()

	// Wrong password: the page comes back with 401 and the alert.
	resp, body := typePassword(t, c, srv, "nope", "/connect")
	if resp.StatusCode != http.StatusUnauthorized || pwCookie(resp) != nil {
		t.Fatalf("wrong password: %d, cookie %v", resp.StatusCode, pwCookie(resp))
	}
	for _, want := range []string{
		`<div id="pw-err"><div class="ui-notice bad" role="alert"><p>That password isn't right. Check for a space or capital letters, or ask whoever runs this server.</p></div></div>`,
		`aria-describedby="pw-err"`,
		`<input type="hidden" name="next" value="/connect">`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("wrong-password page is missing %q", want)
		}
	}

	// Right password: a session cookie, then next.
	resp, _ = typePassword(t, c, srv, "pw", "/connect")
	ck := pwCookie(resp)
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/connect" || ck == nil {
		t.Fatalf("right password: %d %q, cookie %v", resp.StatusCode, resp.Header.Get("Location"), ck)
	}
	if ck.Name != "mp_pw" || !ck.HttpOnly || ck.SameSite != http.SameSiteLaxMode || ck.Secure || ck.MaxAge != int((8*time.Hour).Seconds()) || ck.Value == "pw" || len(ck.Value) != 64 {
		t.Errorf("cookie: %+v", ck)
	}
	if code, _ := get(t, c, srv.URL+"/"); code != http.StatusOK {
		t.Fatalf("page with the session: %d", code)
	}

	// Sign out: /signed-out, and the old cookie no longer works.
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/logout", nil)
	req.Header.Set("Origin", srv.URL)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/signed-out" {
		t.Fatalf("logout: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	old := noFollow()
	u, _ := url.Parse(srv.URL)
	old.Jar.SetCookies(u, []*http.Cookie{{Name: ck.Name, Value: ck.Value}})
	if resp := browserGet(t, old, srv.URL+"/connect", false); resp.StatusCode != http.StatusFound {
		t.Fatalf("old cookie after sign-out: %d, want a redirect to sign in", resp.StatusCode)
	}
	code, body := get(t, c, srv.URL+"/signed-out")
	body = html.UnescapeString(body)
	if code != http.StatusOK || !strings.Contains(body, `<div class="ui-notice" role="status"><p>You're signed out.</p></div>`) || !strings.Contains(body, `name="password"`) {
		t.Fatalf("signed-out page: %d\n%s", code, body)
	}

	// A sign-out sent from another site is refused.
	req, _ = http.NewRequest(http.MethodPost, srv.URL+"/logout", nil)
	req.Header.Set("Origin", "https://evil.example")
	if resp, _ := c.Do(req); resp.StatusCode != http.StatusForbidden {
		t.Errorf("cross-site logout: %d, want 403", resp.StatusCode)
	}
}

func TestPasswordNextStaysOnSite(t *testing.T) {
	t.Parallel()

	_, srv, _ := pwServer(t)
	for _, next := range []string{"", "//evil.example", "https://evil.example", "/\\evil.example", "/\t/evil.example"} {
		resp, _ := typePassword(t, noFollow(), srv, "pw", next)
		if got := resp.Header.Get("Location"); resp.StatusCode != http.StatusSeeOther || got != "/" {
			t.Errorf("next=%q sent the browser to %q (%d), want /", next, got, resp.StatusCode)
		}
	}
}

func TestPasswordTryLimit(t *testing.T) {
	t.Parallel()

	_, srv, clock := pwServer(t)
	c := noFollow()
	for i := 1; i < 10; i++ {
		if resp, _ := typePassword(t, c, srv, "nope", ""); resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("wrong try %d: %d, want 401", i, resp.StatusCode)
		}
	}
	resp, body := typePassword(t, c, srv, "nope", "")
	if resp.StatusCode != http.StatusTooManyRequests || !strings.Contains(body, "Wait a minute, then try again.") || !strings.Contains(body, `role="alert"`) {
		t.Fatalf("10th wrong try: %d\n%s", resp.StatusCode, body)
	}
	// Even the right password waits, and so does basic auth.
	if resp, _ := typePassword(t, c, srv, "pw", ""); resp.StatusCode != http.StatusTooManyRequests || pwCookie(resp) != nil {
		t.Fatalf("right password while waiting: %d", resp.StatusCode)
	}
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/", nil)
	req.SetBasicAuth("", "pw")
	if resp, _ := c.Do(req); resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("basic auth while waiting: %d, want 429", resp.StatusCode)
	}
	clock.Add(61 * time.Second)
	if resp, _ := typePassword(t, c, srv, "pw", ""); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("after a minute: %d, want 303", resp.StatusCode)
	}

	// Wrong tries spread over more than a minute don't add up.
	_, srv2, clock2 := pwServer(t)
	for i := 0; i < 15; i++ {
		if resp, _ := typePassword(t, c, srv2, "nope", ""); resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("slow wrong try %d: %d, want 401", i, resp.StatusCode)
		}
		clock2.Add(7 * time.Second)
	}
}

func TestPasswordSessionEnds(t *testing.T) {
	t.Parallel()

	app, srv, clock := pwServer(t)
	c := noFollow()
	typePassword(t, c, srv, "pw", "")
	if code, _ := get(t, c, srv.URL+"/"); code != http.StatusOK {
		t.Fatalf("with the session: %d", code)
	}
	clock.Add(8*time.Hour + time.Second)
	if code, _ := get(t, c, srv.URL+"/connect"); code != http.StatusUnauthorized {
		t.Fatalf("after 8 hours: %d, want 401", code)
	}

	typePassword(t, c, srv, "pw", "")
	app.UIToken = "new"
	if code, _ := get(t, c, srv.URL+"/connect"); code != http.StatusUnauthorized {
		t.Fatalf("after the password changed: %d, want 401", code)
	}
}

func TestPasswordRequestsWithoutSession(t *testing.T) {
	t.Parallel()

	_, srv, _ := pwServer(t)
	c := noFollow()

	// A browser opening a page goes to the Sign in page, keeping where it was.
	resp := browserGet(t, c, srv.URL+"/connect?x=1", false)
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/login?next="+url.QueryEscape("/connect?x=1") {
		t.Fatalf("page: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	if resp.Header.Get("WWW-Authenticate") != "" {
		t.Error("page sent WWW-Authenticate")
	}
	// htmx gets 401 with what to do.
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/replay/x/status", nil)
	req.Header.Set("HX-Request", "true")
	req.Header.Set("Accept", "text/html, */*")
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized || !strings.Contains(string(b), "Your session has ended. Reload the page to sign in again.") || resp.Header.Get("WWW-Authenticate") != "" {
		t.Fatalf("htmx: %d %q", resp.StatusCode, b)
	}
	// Scripts get 401, never the browser's password box.
	resp, err = c.Get(srv.URL + "/connect")
	if err != nil {
		t.Fatal(err)
	}
	b, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized || resp.Header.Get("WWW-Authenticate") != "" || !strings.Contains(string(b), "/login") {
		t.Fatalf("script: %d %q %q", resp.StatusCode, resp.Header.Get("WWW-Authenticate"), b)
	}

	// Basic auth with the password still works; a wrong one is refused
	// without the password box.
	for _, tc := range []struct {
		pass string
		want int
	}{{"pw", http.StatusOK}, {"nope", http.StatusUnauthorized}} {
		req, _ := http.NewRequest(http.MethodGet, srv.URL+"/", nil)
		req.SetBasicAuth("script", tc.pass)
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != tc.want || resp.Header.Get("WWW-Authenticate") != "" {
			t.Errorf("basic auth %q: %d, want %d", tc.pass, resp.StatusCode, tc.want)
		}
	}
}

func TestPasswordCookieSecureOnHTTPS(t *testing.T) {
	t.Parallel()

	app, _, _ := pwServer(t)
	app.PublicURL = "https://mergepace.example"
	h := app.Handler()
	req := httptest.NewRequest(http.MethodPost, "https://mergepace.example/login", strings.NewReader("password=pw"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "https://mergepace.example")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	ck := pwCookie(rec.Result())
	if rec.Code != http.StatusSeeOther || ck == nil || ck.Name != "__Host-mp_pw" || !ck.Secure || !ck.HttpOnly || ck.SameSite != http.SameSiteLaxMode || ck.Path != "/" {
		t.Fatalf("https cookie: %d %+v", rec.Code, ck)
	}
	// It works on the next page.
	req = httptest.NewRequest(http.MethodGet, "https://mergepace.example/", nil)
	req.AddCookie(&http.Cookie{Name: ck.Name, Value: ck.Value})
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("page with the https cookie: %d", rec.Code)
	}
	// A password form sent from another site is refused.
	req = httptest.NewRequest(http.MethodPost, "https://mergepace.example/login", strings.NewReader("password=pw"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "https://evil.example")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Errorf("cross-site sign-in: %d, want 403", rec.Code)
	}
}

func TestGitHubSignInPage(t *testing.T) {
	t.Parallel()

	site, _ := signinServer(t)
	c := noFollow()
	code, body := get(t, c, site.URL+"/login?next="+url.QueryEscape("/connect?x=1"))
	body = html.UnescapeString(body)
	if code != http.StatusOK {
		t.Fatalf("GitHub sign-in page: %d", code)
	}
	for _, want := range []string{
		"<h1>Sign in or sign up</h1>",
		`<link rel="icon" href="` + embeddedStatic().URL("favicon.svg") + `" type="image/svg+xml">`,
		`<a class="brand" href="https://mergepace.com/"><img src="` + embeddedStatic().URL("favicon.svg") + `" alt="" width="24" height="24"> Mergepace</a>`,
		"Uses your GitHub account. Reads which repositories you can see; changes nothing.",
		`<a class="button primary github" href="/login/github?next=` + url.QueryEscape("/connect?x=1") + `">Sign in with GitHub</a>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("GitHub sign-in page is missing %q\n%s", want, body)
		}
	}
	if strings.Contains(body, `name="password"`) || strings.Contains(body, "You're signed out.") {
		t.Error("GitHub sign-in page shows the password form or the signed-out note")
	}
	// The button starts GitHub's flow and keeps next.
	_, resp := signIn(t, site, "good")
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/connect" {
		t.Fatalf("GitHub flow: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	// Signed out: the note above the GitHub button.
	code, body = get(t, c, site.URL+"/signed-out")
	body = html.UnescapeString(body)
	if code != http.StatusOK || !strings.Contains(body, "You're signed out.") || !strings.Contains(body, "Sign in with GitHub") {
		t.Fatalf("signed-out page: %d", code)
	}
	// There's no password form to post to.
	if resp, _ := c.PostForm(site.URL+"/login", url.Values{"password": {"x"}}); resp.StatusCode != http.StatusNotFound {
		t.Errorf("POST /login with GitHub sign-in: %d, want 404", resp.StatusCode)
	}
}

func TestNoSignInLoginGoesHome(t *testing.T) {
	t.Parallel()

	gh := fakeGitHub(t)
	defer gh.Close()
	app, err := New(&github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	srv := serveApp(t, app)
	for _, page := range []string{"/login", "/signed-out"} {
		resp, err := noFollow().Get(srv.URL + page)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/" {
			t.Errorf("%s without sign-in: %d %q, want 302 to /", page, resp.StatusCode, resp.Header.Get("Location"))
		}
	}
}

// wrongFrom posts a wrong password with one extra header and returns the
// status.
func wrongFrom(t *testing.T, srv *httptest.Server, header, value string) int {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/login", strings.NewReader("password=nope"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if header != "" {
		req.Header.Set(header, value)
	}
	resp, err := noFollow().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

func TestPasswordTryLimitIgnoresFakedHeader(t *testing.T) {
	t.Parallel()

	// Without MERGEPACE_CLIENT_IP_HEADER, a header naming another address
	// changes nothing: every try comes from the connection's address.
	_, srv, _ := pwServer(t)
	for i := 1; i <= 10; i++ {
		got := wrongFrom(t, srv, "Fly-Client-IP", fmt.Sprintf("203.0.113.%d", i))
		want := http.StatusUnauthorized
		if i == 10 {
			want = http.StatusTooManyRequests
		}
		if got != want {
			t.Fatalf("wrong try %d with a faked address: %d, want %d", i, got, want)
		}
	}
}

func TestPasswordTryLimitPerVisitorBehindProxy(t *testing.T) {
	t.Setenv("MERGEPACE_CLIENT_IP_HEADER", "Fly-Client-IP")
	app, srv, _ := pwServer(t)
	if app.ClientIPHeader != "Fly-Client-IP" {
		t.Fatalf("New read ClientIPHeader %q, want Fly-Client-IP", app.ClientIPHeader)
	}
	// Both visitors reach the server through the same proxy (127.0.0.1).
	for i := 1; i <= 10; i++ {
		wrongFrom(t, srv, "Fly-Client-IP", "203.0.113.7")
	}
	if got := wrongFrom(t, srv, "Fly-Client-IP", "203.0.113.7"); got != http.StatusTooManyRequests {
		t.Fatalf("first visitor after 10 wrong tries: %d, want 429", got)
	}
	if got := wrongFrom(t, srv, "Fly-Client-IP", "198.51.100.9"); got != http.StatusUnauthorized {
		t.Fatalf("second visitor: %d, want 401 (its own count)", got)
	}
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/login", strings.NewReader("password=pw"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Fly-Client-IP", "198.51.100.9")
	resp, err := noFollow().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("second visitor, right password: %d, want 303", resp.StatusCode)
	}
}

func TestPasswordTryLimitForwardedForLastEntry(t *testing.T) {
	t.Parallel()

	// With X-Forwarded-For, only the last entry (added by the proxy)
	// counts, so changing the entries before it doesn't help.
	app, srv, _ := pwServer(t)
	app.ClientIPHeader = "X-Forwarded-For"
	for i := 1; i <= 10; i++ {
		got := wrongFrom(t, srv, "X-Forwarded-For", fmt.Sprintf("192.0.2.%d, 203.0.113.7", i))
		want := http.StatusUnauthorized
		if i == 10 {
			want = http.StatusTooManyRequests
		}
		if got != want {
			t.Fatalf("wrong try %d: %d, want %d", i, got, want)
		}
	}
	if got := wrongFrom(t, srv, "X-Forwarded-For", "203.0.113.7, 198.51.100.9"); got != http.StatusUnauthorized {
		t.Fatalf("another visitor: %d, want 401", got)
	}
}

func TestPasswordClientAddr(t *testing.T) {
	t.Parallel()

	plain := &Server{}
	proxied := &Server{ClientIPHeader: "X-Forwarded-For"}
	for _, c := range []struct {
		s      *Server
		remote string
		xff    []string
		want   string
	}{
		{plain, "192.0.2.1:5000", nil, "192.0.2.1"},
		{plain, "192.0.2.1:5000", []string{"203.0.113.7"}, "192.0.2.1"},
		{plain, "[2001:db8:1:2:aaaa::1]:5000", nil, "2001:db8:1:2::/64"},
		{plain, "[2001:db8:1:2:bbbb:cccc:dddd:eeee]:6000", nil, "2001:db8:1:2::/64"},
		{plain, "[2001:db8:1:3::1]:5000", nil, "2001:db8:1:3::/64"},
		{plain, "[::ffff:192.0.2.1]:5000", nil, "192.0.2.1"},
		{proxied, "10.0.0.1:5000", []string{"192.0.2.9, 203.0.113.7"}, "203.0.113.7"},
		{proxied, "10.0.0.1:5000", []string{"192.0.2.9", "203.0.113.8"}, "203.0.113.8"},
		{proxied, "10.0.0.1:5000", []string{"2001:db8:1:2::77"}, "2001:db8:1:2::/64"},
		{proxied, "10.0.0.1:5000", nil, "10.0.0.1"},
		{proxied, "10.0.0.1:5000", []string{" , "}, "10.0.0.1"},
		{proxied, "10.0.0.1:5000", []string{"made-up"}, "10.0.0.1"},
		{proxied, "10.0.0.1:5000", []string{"192.0.2.9, unknown"}, "10.0.0.1"},
		{proxied, "10.0.0.1:5000", []string{"203.0.113.7:4711"}, "203.0.113.7"},
		{proxied, "10.0.0.1:5000", []string{"[2001:db8:1:2::77]:4711"}, "2001:db8:1:2::/64"},
	} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.RemoteAddr = c.remote
		for _, v := range c.xff {
			r.Header.Add("X-Forwarded-For", v)
		}
		if got := c.s.clientAddr(r); got != c.want {
			t.Errorf("clientAddr(%q, %q) = %q, want %q", c.remote, c.xff, got, c.want)
		}
	}
}

func TestPasswordTryLimitParallel(t *testing.T) {
	t.Parallel()

	// Many wrong tries at once: still at most 9 get "wrong password"; the
	// rest have to wait.
	app, _, _ := pwServer(t)
	var wg sync.WaitGroup
	var mu sync.Mutex
	got := map[pwResult]int{}
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res := app.pwTry("192.0.2.1", "nope")
			mu.Lock()
			got[res]++
			mu.Unlock()
		}()
	}
	wg.Wait()
	if got[pwWrong] != pwMaxTries-1 || got[pwWait] != 50-(pwMaxTries-1) {
		t.Fatalf("parallel wrong tries: %d wrong, %d wait; want %d wrong", got[pwWrong], got[pwWait], pwMaxTries-1)
	}
	if app.pwTry("192.0.2.1", "pw") != pwWait {
		t.Fatal("the right password went through while waiting")
	}
}

// Made-up header values don't each get a fresh count: they fall back to
// the connection's address and share its counter.
func TestPasswordTryLimitMadeUpHeader(t *testing.T) {
	t.Parallel()

	app, _, _ := pwServer(t)
	app.ClientIPHeader = "X-Forwarded-For"
	h := app.Handler()
	try := func(header string) int {
		req := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader("password=nope"))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.RemoteAddr = "10.0.0.1:5000"
		req.Header.Set("X-Forwarded-For", header)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}
	for i := 1; i < pwMaxTries; i++ {
		if code := try(fmt.Sprintf("made-up-%d", i)); code != http.StatusUnauthorized {
			t.Fatalf("wrong try %d: %d, want 401", i, code)
		}
	}
	if code := try("another-made-up-value"); code != http.StatusTooManyRequests {
		t.Fatalf("10th wrong try with made-up values: %d, want 429", code)
	}
	if n := len(app.pwTries); n != 1 {
		t.Fatalf("%d counters, want 1 (the connection's address)", n)
	}
}

// The limit counts over a sliding minute: tries straddling the edge of a
// fixed window still add up.
func TestPasswordTryLimitSlidingMinute(t *testing.T) {
	t.Parallel()

	app, _, clock := pwServer(t)
	const addr = "192.0.2.1"
	if app.pwTry(addr, "nope") != pwWrong {
		t.Fatal("first wrong try")
	}
	clock.Add(59 * time.Second)
	for i := 2; i < pwMaxTries; i++ { // tries 2–9, just before the minute ends
		if app.pwTry(addr, "nope") != pwWrong {
			t.Fatalf("wrong try %d", i)
		}
	}
	clock.Add(2 * time.Second) // the first try is now over a minute old: 8 left
	if got := app.pwTry(addr, "nope"); got != pwWrong {
		t.Fatalf("9th try in the last minute: %v, want wrong", got)
	}
	if got := app.pwTry(addr, "nope"); got != pwWait {
		t.Fatalf("10th try in the last minute: %v, want wait", got)
	}
	if got := app.pwTry(addr, "pw"); got != pwWait {
		t.Fatalf("right password while waiting: %v, want wait", got)
	}
	clock.Add(pwBlockFor)
	if got := app.pwTry(addr, "nope"); got != pwWrong {
		t.Fatalf("after the wait: %v, want wrong (a fresh minute)", got)
	}
	if got := app.pwTry(addr, "pw"); got != pwRight {
		t.Fatalf("right password after the wait: %v", got)
	}
}

// A browser form sent without a session goes to the Sign in page; scripts
// and htmx still get 401.
func TestPasswordFormPostWithoutSession(t *testing.T) {
	t.Parallel()

	_, srv, _ := pwServer(t)
	c := noFollow()
	post := func(accept, referer string, hx bool) *http.Response {
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/r/acme/app/settings", strings.NewReader("x=1"))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if accept != "" {
			req.Header.Set("Accept", accept)
		}
		if referer != "" {
			req.Header.Set("Referer", referer)
		}
		if hx {
			req.Header.Set("HX-Request", "true")
		}
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp
	}
	const browser = "text/html,application/xhtml+xml,*/*;q=0.8"
	for _, tc := range []struct {
		name, referer, want string
	}{
		{"same-site page", srv.URL + "/r/acme/app/settings?tab=1", "/login?next=" + url.QueryEscape("/r/acme/app/settings?tab=1")},
		{"no referer", "", "/login"},
		{"another site", "https://evil.example/r/acme/app/settings", "/login"},
		{"unsafe path", srv.URL + "//evil.example/x", "/login"},
	} {
		resp := post(browser, tc.referer, false)
		if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != tc.want {
			t.Errorf("browser POST, %s: %d %q, want 303 %q", tc.name, resp.StatusCode, resp.Header.Get("Location"), tc.want)
		}
	}
	if resp := post("", srv.URL+"/r/acme/app/settings", false); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("script POST: %d, want 401", resp.StatusCode)
	}
	if resp := post(browser, srv.URL+"/r/acme/app/settings", true); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("htmx POST: %d, want 401", resp.StatusCode)
	}
}

// The session cookie is Secure when the request came over TLS, even
// without an https public address, and the public address is read in any
// case.
func TestPasswordCookieSecure(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		public, target string
		secure         bool
	}{
		{"", "https://mergepace.example/login", true},
		{"HTTPS://Mergepace.example", "http://mergepace.example/login", true},
		{"http://mergepace.example", "http://mergepace.example/login", false},
	} {
		app, _, _ := pwServer(t)
		app.PublicURL = tc.public
		req := httptest.NewRequest(http.MethodPost, tc.target, strings.NewReader("password=pw"))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		app.Handler().ServeHTTP(rec, req)
		ck := pwCookie(rec.Result())
		if rec.Code != http.StatusSeeOther || ck == nil || ck.Secure != tc.secure || (ck.Name == "__Host-mp_pw") != tc.secure {
			t.Errorf("public %q, %s: %d %+v, want Secure %v", tc.public, tc.target, rec.Code, ck, tc.secure)
		}
	}
}

func TestPasswordFormTooLarge(t *testing.T) {
	t.Parallel()

	_, srv, _ := pwServer(t)
	resp, err := srv.Client().Post(srv.URL+"/login", "application/x-www-form-urlencoded", strings.NewReader("password="+strings.Repeat("a", 20<<10)))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusRequestEntityTooLarge || !strings.Contains(string(b), "Reload the page and try again.") {
		t.Fatalf("large form: %d %q", resp.StatusCode, b)
	}
}

// lowerPwMaxAddrs makes the wrong-tries table hold n addresses for one test.
func lowerPwMaxAddrs(t *testing.T, n int) {
	t.Helper()
	old := pwMaxAddrs
	pwMaxAddrs = n
	t.Cleanup(func() { pwMaxAddrs = old })
}

// waitOut makes addr wait: pwMaxTries wrong tries in a row.
func waitOut(t *testing.T, app *Server, addr string) {
	t.Helper()
	for i := 1; i <= pwMaxTries; i++ {
		got := app.pwTry(addr, "nope")
		if want := map[bool]pwResult{true: pwWait, false: pwWrong}[i == pwMaxTries]; got != want {
			t.Fatalf("%s, wrong try %d: %v, want %v", addr, i, got, want)
		}
	}
}

// A full table drops an address that isn't waiting, so many addresses
// can't push out one that has to wait.
func TestPasswordFullTableKeepsWaitingAddress(t *testing.T) {
	lowerPwMaxAddrs(t, 5)
	app, _, clock := pwServer(t)
	const waiting = "2001:db8:0:1::"
	waitOut(t, app, waiting)
	for i := 2; i <= 5; i++ {
		clock.Add(time.Second)
		if got := app.pwTry(fmt.Sprintf("2001:db8:0:%x::", i), "nope"); got != pwWrong {
			t.Fatalf("address %d: %v", i, got)
		}
	}
	// The table is full; each new address drops one that isn't waiting
	// (the oldest first), however many there are.
	for i := 6; i <= 40; i++ {
		clock.Add(time.Second)
		if got := app.pwTry(fmt.Sprintf("2001:db8:0:%x::", i), "nope"); got != pwWrong {
			t.Fatalf("address %d: %v", i, got)
		}
		if len(app.pwTries) > 5 {
			t.Fatalf("%d addresses tracked, want at most 5", len(app.pwTries))
		}
		if _, ok := app.pwTries[waiting]; !ok {
			t.Fatalf("address %d pushed out the waiting address", i)
		}
	}
	if _, ok := app.pwTries["2001:db8:0:2::"]; ok {
		t.Fatal("the oldest address that isn't waiting was kept")
	}
	if got := app.pwTry(waiting, "pw"); got != pwWait {
		t.Fatalf("the waiting address, right password: %v, want wait", got)
	}
}

// When every address is waiting, the one whose wait ends first goes.
func TestPasswordFullTableAllWaitingDropsFirstToEnd(t *testing.T) {
	lowerPwMaxAddrs(t, 3)
	app, _, clock := pwServer(t)
	addrs := []string{"192.0.2.1", "192.0.2.2", "192.0.2.3"}
	// Their waits start, and so end, in the order 2, 3, 1.
	for _, a := range []string{addrs[1], addrs[2], addrs[0]} {
		waitOut(t, app, a)
		clock.Add(5 * time.Second)
	}
	if got := app.pwTry("192.0.2.4", "nope"); got != pwWrong {
		t.Fatalf("new address: %v", got)
	}
	if _, ok := app.pwTries[addrs[1]]; ok {
		t.Fatal("kept the address whose wait ends first")
	}
	for _, a := range []string{addrs[0], addrs[2], "192.0.2.4"} {
		if _, ok := app.pwTries[a]; !ok {
			t.Fatalf("dropped %s", a)
		}
	}
	if got := app.pwTry(addrs[0], "pw"); got != pwWait {
		t.Fatalf("still waiting: %v", got)
	}
}

// failingPw is pwStore whose session read tells read once it began, then
// waits for release and fails: the database didn't answer.
type failingPw struct {
	*pwStore
	read, release chan struct{}
}

func (f *failingPw) PasswordSession(ctx context.Context, id string, now time.Time) ([]byte, time.Time, bool, error) {
	f.read <- struct{}{}
	<-f.release
	return nil, time.Time{}, false, fmt.Errorf("down")
}

// A sign-out on this copy while the database read fails keeps the person
// signed out: the outage path checks the sign-outs too (#1320).
func TestPasswordSignOutDuringFailedReadStaysOut(t *testing.T) {
	t.Parallel()

	inner := &pwStore{rows: map[string]pwRow{}}
	db := &failingPw{pwStore: inner}
	app, srv, clock := pwSharedServer(t, db)
	resp, _ := typePassword(t, noFollow(), srv, "pw", "")
	id := pwCookie(resp).Value
	clock.Add(pwRecheck + time.Second) // the next visit reads the database
	db.read, db.release = make(chan struct{}), make(chan struct{})
	got := make(chan bool)
	go func() { got <- app.pwSignedIn(pwRequest(id)) }()
	<-db.read // the session was known here when the read began
	if !app.pwEnd(httptest.NewRecorder(), pwRequest(id)) {
		t.Fatal("sign-out refused")
	}
	close(db.release) // the read fails: no answer from the database
	if <-got {
		t.Fatal("a failed read from before the sign-out answered signed in")
	}
}

// A session removed here while the database read fails (dropped for the
// cap, or ended by another request without a sign-out record) isn't
// answered from the copy read before: fail closed (#1328).
func TestPasswordRemovedDuringFailedReadStaysOut(t *testing.T) {
	t.Parallel()

	inner := &pwStore{rows: map[string]pwRow{}}
	db := &failingPw{pwStore: inner}
	app, srv, clock := pwSharedServer(t, db)
	resp, _ := typePassword(t, noFollow(), srv, "pw", "")
	id := pwCookie(resp).Value
	clock.Add(pwRecheck + time.Second) // the next visit reads the database
	db.read, db.release = make(chan struct{}), make(chan struct{})
	got := make(chan bool)
	go func() { got <- app.pwSignedIn(pwRequest(id)) }()
	<-db.read // the session was known here when the read began
	app.pwMu.Lock()
	delete(app.pwSessions, id)
	app.pwMu.Unlock()
	close(db.release) // the read fails: no answer from the database
	if <-got {
		t.Fatal("a failed read answered signed in for a session removed meanwhile")
	}
}

// countingPw counts the password session reads and deletes that reach the
// database.
type countingPw struct {
	*pwStore
	reads, deletes atomic.Int32
}

func (c *countingPw) PasswordSession(ctx context.Context, id string, now time.Time) ([]byte, time.Time, bool, error) {
	c.reads.Add(1)
	return c.pwStore.PasswordSession(ctx, id, now)
}

func (c *countingPw) DeletePasswordSession(ctx context.Context, id string) error {
	c.deletes.Add(1)
	return c.pwStore.DeletePasswordSession(ctx, id)
}

// A password cookie that isn't an ID Mergepace makes is ignored before
// any work: reading the session, signing out and signing in over it
// neither ask the database nor remember it, however long it is.
func TestPasswordMalformedCookieIgnored(t *testing.T) {
	t.Parallel()

	if !auth.ValidID(pwID()) {
		t.Fatal("an ID pwID makes is refused")
	}
	for _, v := range []string{"sid", strings.Repeat("A", 2*pwIDBytes), strings.Repeat("a", 2*pwIDBytes+1),
		strings.Repeat("a", 2*pwIDBytes-1) + "g", strings.Repeat("x", 1<<20)} {
		db := &countingPw{pwStore: &pwStore{rows: map[string]pwRow{}, delFail: true}}
		app, _, clock := pwSharedServer(t, db)
		app.pwMu.Lock()
		app.pwKeepLocked(v, pwSession{expires: clock.Now().Add(time.Hour), key: pwKey(app.UIToken)}, clock.Now())
		app.pwMu.Unlock()

		if app.pwSignedIn(pwRequest(v)) {
			t.Errorf("%d-byte cookie: read as a session", len(v))
		}
		// The database's delete fails, so a cookie taken for a session
		// would make both refuse.
		if !app.pwEnd(httptest.NewRecorder(), pwRequest(v)) {
			t.Errorf("%d-byte cookie: sign-out refused", len(v))
		}
		if !app.pwStart(httptest.NewRecorder(), pwRequest(v)) {
			t.Errorf("%d-byte cookie: sign-in over it refused", len(v))
		}
		if n, m := db.reads.Load(), db.deletes.Load(); n != 0 || m != 0 {
			t.Errorf("%d-byte cookie: %d database reads and %d deletes, want none", len(v), n, m)
		}
		if app.pwEnded.Has(v, clock.Now()) {
			t.Errorf("%d-byte cookie: sign-out remembered", len(v))
		}
	}
}

// Keeping password sessions drops the ended ones and, past pwMaxSession,
// the ones that end first, whatever order they came in; sessions deleted
// or kept again with another end don't confuse the order, and it stays
// bounded.
func TestPasswordKeepDropsEndedAndFirstEnding(t *testing.T) {
	t.Parallel()

	app := &Server{}
	now := time.Now()
	key := pwKey("x")
	keep := func(id string, ends time.Duration) {
		app.pwKeepLocked(id, pwSession{expires: now.Add(ends), key: key}, now)
	}
	// Sessions read back from the database can end before newer ones:
	// keep them in a mixed order.
	for i := range pwMaxSession {
		keep("s"+strconv.Itoa(i), time.Duration((i*7919)%pwMaxSession+10)*time.Minute)
	}
	if len(app.pwSessions) != pwMaxSession {
		t.Fatalf("%d kept, want %d", len(app.pwSessions), pwMaxSession)
	}
	// The one ending first is s0: (i*7919)%pwMaxSession is 0 only for it.
	keep("new", time.Hour*100)
	if _, ok := app.pwSessions["s0"]; ok {
		t.Fatal("past the cap, the session ending first is still kept")
	}
	if _, ok := app.pwSessions["new"]; !ok || len(app.pwSessions) != pwMaxSession {
		t.Fatalf("new session not kept, or %d kept", len(app.pwSessions))
	}

	// A session deleted elsewhere, and one kept again ending later, leave
	// stale entries that are skipped.
	first := ""
	for id, s := range app.pwSessions {
		if first == "" || s.expires.Before(app.pwSessions[first].expires) {
			first = id
		}
	}
	delete(app.pwSessions, first)
	keep("moved", 1) // not ended yet: ends a nanosecond after now
	second := ""
	for id, s := range app.pwSessions {
		if id != "moved" && (second == "" || s.expires.Before(app.pwSessions[second].expires)) {
			second = id
		}
	}
	keep(second, time.Hour*200) // kept again: it now ends last
	keep("another", time.Hour*100)
	if _, ok := app.pwSessions[second]; !ok {
		t.Fatal("a session kept again with a later end was dropped by its old entry")
	}
	if _, ok := app.pwSessions["moved"]; ok {
		t.Fatal("the session ending first is still kept")
	}
	if len(app.pwSessions) != pwMaxSession {
		t.Fatalf("%d kept, want %d", len(app.pwSessions), pwMaxSession)
	}

	// Once they have ended, keeping one drops them all.
	later := now.Add(1000 * time.Hour)
	app.pwKeepLocked("last", pwSession{expires: later.Add(time.Hour), key: key}, later)
	if len(app.pwSessions) != 1 {
		t.Fatalf("%d kept after the others ended, want 1", len(app.pwSessions))
	}
	if n := app.pwOrder.Len(); n > 2*len(app.pwSessions)+16 {
		t.Fatalf("expiry order holds %d entries for %d sessions", n, len(app.pwSessions))
	}
}

// A session kept again with the same end read from the database (whole
// microseconds, no monotonic reading) adds no entry to the expiry order.
func TestPasswordKeepSameEndFromDatabaseAddsNoEntry(t *testing.T) {
	t.Parallel()

	app := &Server{}
	now := time.Now()
	key := pwKey("x")
	// A monotonic reading and a fixed sub-microsecond part the database
	// drops, so the two ends never match by chance.
	ends := now.Add(time.Hour + time.Duration(123-now.Nanosecond()%1000))
	app.pwKeepLocked("a", pwSession{expires: ends, key: key}, now)
	before := app.pwOrder.Len()
	fromDB := time.UnixMicro(ends.UnixMicro()).UTC()
	app.pwKeepLocked("a", pwSession{expires: fromDB, key: key, saved: true, checked: now}, now)
	if n := app.pwOrder.Len(); n != before {
		t.Fatalf("expiry order holds %d entries, want %d", n, before)
	}
}
