package web

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/notify"
)

func TestUIPasswordAndLimits(t *testing.T) {
	t.Parallel()

	gh := fakeGitHub(t)
	defer gh.Close()
	cfg := config.Default()
	app, err := New(&github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	app.UIToken = "pw"
	app.MaxRunning = 1
	srv := serveApp(t, app)

	// Without a password: scripts get 401 (and no browser password box);
	// a browser opening a page goes to the Sign in page.
	resp, err := srv.Client().Get(srv.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized || resp.Header.Get("WWW-Authenticate") != "" {
		t.Fatalf("no password, script: got %d %q, want 401 without WWW-Authenticate", resp.StatusCode, resp.Header.Get("WWW-Authenticate"))
	}
	page, _ := http.NewRequest(http.MethodGet, srv.URL+"/", nil)
	page.Header.Set("Accept", "text/html,application/xhtml+xml,*/*;q=0.8")
	resp, err = noFollow().Do(page)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/login?next=%2F" {
		t.Fatalf("no password, browser: got %d %q, want 302 to /login?next=%%2F", resp.StatusCode, resp.Header.Get("Location"))
	}
	if code, _ := get(t, srv.Client(), srv.URL+"/healthz"); code != 200 {
		t.Fatalf("healthz must stay open, got %d", code)
	}
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/", nil)
	req.SetBasicAuth("any", "pw")
	resp, err = srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("right password: got %d", resp.StatusCode)
	}
	if resp.Header.Get("Content-Security-Policy") == "" {
		t.Error("missing Content-Security-Policy")
	}

	// Dots can't escape the /repos/ path.
	for _, bad := range []string{"../user", "acme/..", "./x"} {
		form := url.Values{"repo": {bad}}
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/replay", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.SetBasicAuth("any", "pw")
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnprocessableEntity {
			t.Errorf("%q: got %d, want 422", bad, resp.StatusCode)
		}
	}
}

func TestOpenModeRefusesForeignHost(t *testing.T) {
	t.Parallel()

	gh := fakeGitHub(t)
	defer gh.Close()
	newApp := func() *Server {
		app, err := New(&github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
		if err != nil {
			t.Fatal(err)
		}
		return app
	}
	// do sends a request to h with the given Host header, without following redirects.
	do := func(h http.Handler, host string, pass string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Host = host
		if pass != "" {
			req.SetBasicAuth("any", pass)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// Open mode: no sign-in, no password.
	open := newApp().Handler()
	for _, host := range []string{"evil.example", "evil.example:8080", "localhost.evil.example", "127.0.0.1.evil.example"} {
		rec := do(open, host, "")
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "localhost") {
			t.Errorf("open mode, Host %q: got %d %q, want 403 with an explanation", host, rec.Code, rec.Body.String())
		}
	}
	for _, host := range []string{"localhost", "localhost:8080", "LOCALHOST:1", "127.0.0.1", "127.0.0.1:7070", "[::1]:7070"} {
		if rec := do(open, host, ""); rec.Code != http.StatusOK {
			t.Errorf("open mode, Host %q: got %d, want 200", host, rec.Code)
		}
	}
	// healthz stays reachable from anywhere, for load balancers.
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	req.Host = "evil.example"
	rec := httptest.NewRecorder()
	open.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("healthz with foreign Host: got %d, want 200", rec.Code)
	}

	// With a password the Host header isn't checked.
	pw := newApp()
	pw.UIToken = "pw"
	if rec := do(pw.Handler(), "mergepace.example", "pw"); rec.Code != http.StatusOK {
		t.Errorf("password mode, foreign Host: got %d, want 200", rec.Code)
	}

	// With sign-in the Host header isn't checked either: a signed-out visit
	// is sent to sign in, as before.
	si := newApp()
	a, err := auth.New(auth.Config{ClientID: "cid", ClientSecret: "sec", PublicURL: "https://mergepace.example", GitHubURL: gh.URL, APIURL: gh.URL, HTTP: githubtest.HTTP(gh)})
	if err != nil {
		t.Fatal(err)
	}
	si.Auth = a
	if rec := do(si.Handler(), "mergepace.example", ""); rec.Code != http.StatusFound {
		t.Errorf("sign-in mode, foreign Host: got %d, want 302 to sign in", rec.Code)
	}
}

func TestWhenIsUTCInATimeElement(t *testing.T) {
	t.Parallel()

	toronto := time.FixedZone("EDT", -4*3600)
	at := time.Date(2026, 10, 31, 19, 45, 0, 0, toronto) // 23:45 UTC
	want := `<time datetime="2026-10-31T23:45:00Z">Sat Oct 31, 23:45 UTC</time>`
	if got := string(when(at)); got != want {
		t.Fatalf("when = %s, want %s", got, want)
	}
	if got := whenText(at); got != "Sat Oct 31, 23:45 UTC" {
		t.Fatalf("whenText = %q", got)
	}
}

// After a boosted page swap, focus moves to the main part so screen readers
// and keyboard users start at the new page (#3083).
func TestBoostedSwapFocusesMain(t *testing.T) {
	t.Parallel()

	js, err := os.ReadFile("static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	has(t, string(js), `getElementById("main")`, `setAttribute("tabindex", "-1")`, `main.focus(`)
	gh := fakeGitHub(t)
	defer gh.Close()
	srv := newTestServer(t, gh)
	defer srv.Close()
	_, body := get(t, srv.Client(), srv.URL+"/")
	has(t, body, `<main id="main">`)
}

// #3106: the header's bell updates after Mark all read without a reload:
// the htmx answer carries the new bell for htmx to swap into the header
// (hx-swap-oob, inside a template so a whole page doesn't show it twice).
func TestBellUpdatesAfterMarkAllRead(t *testing.T) {
	t.Parallel()

	srv, app, c, st := notifySite(t)
	withMyRepos(t, app)
	if _, err := st.AddItems(context.Background(), []notify.Item{{Person: 1, Repo: "acme/app", Kind: notify.KindMainRed, Text: "Tests fail on main", Key: "main-red", At: time.Now()}}); err != nil {
		t.Fatal(err)
	}
	app.orgLast.put("acme/app", orgBlankRow("acme/app"), []orgNeed{{Text: "acme/app: tests are failing on main", Link: "/r/acme/app", red: true}}, time.Now())
	const before = `<a id="bell" class="needs-pill" href="/notifications" aria-label="1 thing needs you in all your repositories: open the list" title="In all your repositories">1 needs you</a>`
	if _, page := get(t, c, srv.URL+"/notifications"); !strings.Contains(page, `<header class="top appbar" hx-boost="true">`) || !strings.Contains(page, before) {
		t.Fatalf("the header's bell doesn't count 1 new:\n%s", page)
	}
	resp, b := hxPost(t, c, srv.URL, "/notifications/read", url.Values{})
	// Open items stay open: marking lines read leaves the count alone.
	const after = `<template><a id="bell" hx-swap-oob="true" class="needs-pill" href="/notifications" aria-label="1 thing needs you in all your repositories: open the list" title="In all your repositories">1 needs you</a></template>`
	if resp.StatusCode != http.StatusOK || strings.Contains(b, "<header") || !strings.Contains(b, after) {
		t.Fatalf("mark all read: %d, want the new bell for the header\n%s", resp.StatusCode, b)
	}
}

// #3106: Sign in with the password and the CLI sign-in pages load htmx
// with the same settings as every page (nothing kept for Back) and boost
// their forms, so the next step swaps in without a reload; the forms whose
// answer leaves Mergepace's pages (Sign in with GitHub, approving a
// mergepace login, which goes to the terminal's own address) aren't
// boosted. app.js swaps in a boosted post's answer as the browser shows it
// without script, and says a plain-text problem at the top of the page.
func TestSignInAndCLIPagesWithoutReloads(t *testing.T) {
	t.Parallel()

	const config = `<meta name="htmx-config" content='{"historyCacheSize":0,"refreshOnHistoryMiss":true}'>`
	scripted := func(what, page string) {
		t.Helper()
		i, j := strings.Index(page, config), strings.Index(page, `<script src="`+embeddedStatic().URL("htmx.min.js")+`" defer></script>`)
		if i < 0 || j < 0 || i > j || !strings.Contains(page, `<script src="`+embeddedStatic().URL("app.js")+`" defer></script>`) {
			t.Errorf("%s: htmx isn't loaded with every page's settings first\n%s", what, page)
		}
	}

	// The password's Sign in page.
	_, pw, _ := pwServer(t)
	_, page := get(t, pw.Client(), pw.URL+"/login")
	scripted("password sign-in", page)
	if !strings.Contains(page, `<form method="post" action="/login" hx-boost="true">`) {
		t.Errorf("the password form isn't boosted:\n%s", page)
	}
	// A wrong password still answers the whole page saying so, which a
	// boosted post swaps in.
	req, _ := http.NewRequest(http.MethodPost, pw.URL+"/login", strings.NewReader("password=wrong"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", pw.URL)
	req.Header.Set("HX-Request", "true")
	req.Header.Set("HX-Boosted", "true")
	resp, err := pw.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized || !strings.Contains(string(b), `<body class="plain signin">`) || !strings.Contains(string(b), `role="alert"`) {
		t.Errorf("wrong password, boosted: %d\n%s", resp.StatusCode, b)
	}

	// Sign in with GitHub: the link isn't boosted.
	gh, _ := signinServer(t)
	_, page = get(t, githubtest.HTTP(gh), gh.URL+"/login")
	scripted("GitHub sign-in", page)
	if !strings.Contains(page, "<main>\n") || !strings.Contains(page, `<a class="button primary github" href="/login/github`) || strings.Count(page, `hx-boost="true"`) > 1 {
		t.Errorf("Sign in with GitHub sits in a boosted part:\n%s", page)
	}

	// The CLI's pages.
	srv, app, h, c := signedInMergeSite(t)
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	h.mu.Lock()
	h.perm = "write"
	h.mu.Unlock()
	forgetPerms(app)
	_, page = get(t, c, srv.URL+"/cli/device")
	scripted("device code", page)
	if !strings.Contains(page, `<main hx-boost="true">`) || !strings.Contains(page, `<form method="post" action="/cli/device">`) {
		t.Errorf("the device code page isn't boosted:\n%s", page)
	}
	q := url.Values{"port": {"54321"}, "state": {"state-0123456789abcdef"}, "challenge": {pkce(strings.Repeat("v", 43))}}
	_, page = get(t, c, srv.URL+"/cli/login?"+q.Encode())
	scripted("mergepace login", page)
	if !strings.Contains(page, `<form method="post" action="/cli/login" hx-boost="false">`) {
		t.Errorf("approving a mergepace login is boosted, but it goes to the terminal's own address:\n%s", page)
	}
	_, page = get(t, c, srv.URL+"/cli/setup")
	scripted("setup code", page)
	if !strings.Contains(page, `<main class="wide" hx-boost="true">`) {
		t.Errorf("the setup code page isn't boosted:\n%s", page)
	}

	js, err := os.ReadFile("static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`function boostedPost(d)`, `d.isError = false`, `d.shouldSwap = true`, `box.textContent = text`, `document.body.className = next`} {
		if !strings.Contains(string(js), want) {
			t.Errorf("app.js lacks %q", want)
		}
	}
}
