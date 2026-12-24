package web

import (
	"crypto/sha256"
	"encoding/base64"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
)

// Every page runs the time script, and the Content-Security-Policy lets
// exactly that inline script run.
func TestTimeScriptOnEveryPage(t *testing.T) {
	t.Parallel()

	gh := fakeGitHub(t)
	defer gh.Close()
	srv := newTestServer(t, gh)
	defer srv.Close()
	resp, err := srv.Client().Get(srv.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(b), "<script>"+timeScript+"</script>") {
		t.Error("page doesn't carry the time script as written")
	}
	sum := sha256.Sum256([]byte(timeScript))
	hash := "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
	if csp := resp.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "script-src 'self' "+hash+";") {
		t.Errorf("CSP %q doesn't allow the time script by its hash", csp)
	}
}

// Issue #148: /healthz says which commit runs, and the page footer links it
// when the docs live outside the private repository (MERGEPACE_DOCS_URL,
// #1881); plain text otherwise.
func TestRunningCommit(t *testing.T) {
	t.Parallel()

	gh := fakeGitHub(t)
	defer gh.Close()
	const hex = "0123456789abcdef0123456789abcdef01234567"
	for _, c := range []struct{ commit, docs, health, footer string }{
		{hex, "https://docs.example/docs", "ok " + hex, `Running <a href="https://github.com/mergepace/mergepace/commit/` + hex + `" rel="noopener noreferrer">0123456</a>`},
		{hex, "", "ok " + hex, "Running 0123456"},
		{"", "", "ok unknown", "Running unknown"},
	} {
		commit := c.commit
		app, err := New(&github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
		if err != nil {
			t.Fatal(err)
		}
		app.Commit, app.DocsBase = commit, c.docs
		srv := serveApp(t, app)
		_, body := get(t, srv.Client(), srv.URL+"/healthz")
		if strings.TrimSpace(body) != c.health {
			t.Errorf("healthz for %q: got %q, want %q", commit, body, c.health)
		}
		_, page := get(t, srv.Client(), srv.URL+"/")
		if !strings.Contains(page, c.footer) {
			t.Errorf("footer for %q: %q not found", commit, c.footer)
		}
		srv.Close()
	}
}

// #1884: Strict-Transport-Security goes out with every response over
// https, and never over plain http (a local server).
func TestHSTSOnlyOverHTTPS(t *testing.T) {
	t.Parallel()
	gh := fakeGitHub(t)
	defer gh.Close()
	app, err := New(&github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	h := app.Handler()
	for _, tc := range []struct {
		name, public, proto string
		tls, want           bool
	}{
		{name: "local, plain http"},
		{name: "local public address", public: "http://localhost:8080"},
		{name: "proxy says http", public: "https://mergepace.example", proto: "http"},
		{name: "proxy says https", proto: "https", want: true},
		{name: "https public address", public: "https://mergepace.example", want: true},
		{name: "direct TLS", tls: true, want: true},
	} {
		app.PublicURL = tc.public
		for _, path := range []string{"/healthz", "/no-such-page"} {
			target := path
			if tc.tls {
				target = "https://mergepace.example" + path // sets r.TLS
			}
			r := httptest.NewRequest(http.MethodGet, target, nil)
			if tc.proto != "" {
				r.Header.Set("X-Forwarded-Proto", tc.proto)
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			got := w.Header().Get("Strict-Transport-Security")
			if want := map[bool]string{true: "max-age=31536000"}[tc.want]; got != want {
				t.Errorf("%s %s: Strict-Transport-Security = %q, want %q", tc.name, path, got, want)
			}
		}
	}
}

// Routes sends pages asked for on another address to MERGEPACE_PUBLIC_URL
// (#2918), and leaves health addresses and webhooks alone; without it,
// every address is served as before.
func TestRoutesPublicAddress(t *testing.T) {
	t.Parallel()
	gh := githubtest.NewServer(t, http.NotFoundHandler())
	defer gh.Close()
	handler := func(public string) http.Handler {
		app, err := New(&github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
		if err != nil {
			t.Fatal(err)
		}
		app.runReport = func(*job) {}
		app.PublicURL = public
		h, err := app.Routes()
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	do := func(h http.Handler, method, target string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, target, nil)
		r.Host = "mergepace-1.us-central1.run.app"
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	h := handler("https://app.mergepace.com")
	if w := do(h, "GET", "/docs?q=1"); w.Code != http.StatusPermanentRedirect || w.Header().Get("Location") != "https://app.mergepace.com/docs?q=1" {
		t.Errorf("a page on another address: %d to %q, want 308 to the public address", w.Code, w.Header().Get("Location"))
	}
	if w := do(h, "GET", "/healthz"); w.Code == http.StatusPermanentRedirect {
		t.Errorf("/healthz on another address was redirected")
	}
	if w := do(h, "POST", "/webhooks/github"); w.Code == http.StatusPermanentRedirect {
		t.Errorf("a webhook on another address was redirected")
	}
	if w := do(handler(""), "GET", "/docs"); w.Code == http.StatusPermanentRedirect {
		t.Errorf("without MERGEPACE_PUBLIC_URL a page was redirected")
	}
}

// The site files and headers every visitor gets, with no sign-in.
func TestSiteFilesAndHeaders(t *testing.T) {
	t.Parallel()
	gh := githubtest.NewServer(t, http.NotFoundHandler())
	t.Cleanup(gh.Close)
	srv := newTestServer(t, gh)
	t.Cleanup(srv.Close)
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

	resp, err := client.Get(srv.URL + "/favicon.ico")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/static/favicon.svg" {
		t.Errorf("favicon.ico: got %d to %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	if code, body := get(t, client, srv.URL+"/static/favicon.svg"); code != 200 || !strings.Contains(body, "<svg") {
		t.Errorf("favicon.svg: got %d", code)
	}
	if _, body := get(t, client, srv.URL+"/docs"); !strings.Contains(body, `rel="icon"`) {
		t.Error("the layout has no icon link")
	}

	code, body := get(t, client, srv.URL+"/robots.txt")
	if code != 200 || !strings.Contains(body, "Allow: /login") || !strings.Contains(body, "Allow: /docs") || !strings.Contains(body, "Disallow: /\n") {
		t.Errorf("robots.txt: got %d %q", code, body)
	}

	resp, err = client.Get(srv.URL + "/.well-known/security.txt")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(b), "Contact: https://github.com/mergepace/mergepace/security/advisories/new\n") || !strings.Contains(string(b), "Expires: 20") {
		t.Errorf("security.txt: got %d %q", resp.StatusCode, b)
	}

	// Every response, even one that goes to sign-in.
	for _, path := range []string{"/", "/login", "/robots.txt", "/static/app.css"} {
		resp, err := client.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		csp := resp.Header.Get("Content-Security-Policy")
		for _, want := range []string{"base-uri 'none'", "form-action 'self'"} {
			if !strings.Contains(csp, want) {
				t.Errorf("%s: CSP %q lacks %s", path, csp, want)
			}
		}
		pp := resp.Header.Get("Permissions-Policy")
		for _, want := range []string{"camera=()", "microphone=()", "geolocation=()"} {
			if !strings.Contains(pp, want) {
				t.Errorf("%s: Permissions-Policy %q lacks %s", path, pp, want)
			}
		}
	}
}

// The consent page and the CLI sign-in page post a form and are answered
// with a redirect to another origin, which form-action 'self' would block.
func TestFormActionLeftOffForRedirectingForms(t *testing.T) {
	t.Parallel()
	for path, want := range map[string]bool{"/oauth/authorize": false, "/cli/login": false, "/connect/host/gitlab.com": false, "/connect/host": true, "/login": true, "/": true} {
		rec := httptest.NewRecorder()
		h := (&Server{}).securityHeaders(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
		h.ServeHTTP(rec, httptest.NewRequest("POST", path, nil))
		csp := rec.Header().Get("Content-Security-Policy")
		if got := strings.Contains(csp, "form-action 'self'"); got != want {
			t.Errorf("%s: form-action 'self' present = %v, want %v (CSP %q)", path, got, want, csp)
		}
		if !strings.Contains(csp, "base-uri 'none'") {
			t.Errorf("%s: CSP %q lacks base-uri", path, csp)
		}
	}
}

// and never its value.
func TestNoteProxy(t *testing.T) {
	t.Parallel()
	send := func(s *Server, h http.Header) {
		r := httptest.NewRequest("GET", "/", nil)
		for k, v := range h {
			r.Header[k] = v
		}
		s.noteProxy(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).ServeHTTP(httptest.NewRecorder(), r)
	}
	s := &Server{}
	send(s, http.Header{"User-Agent": {"x"}})
	if got := s.proxySeen(); got != "" {
		t.Fatalf("no proxy header: saw %q", got)
	}
	send(s, http.Header{"X-Forwarded-For": {"203.0.113.9"}})
	if got := s.proxySeen(); got != "X-Forwarded-For" {
		t.Fatalf("saw %q, want X-Forwarded-For", got)
	}
	set := &Server{ClientIPHeader: "X-Forwarded-For"}
	send(set, http.Header{"X-Forwarded-For": {"203.0.113.9"}})
	if got := set.proxySeen(); got != "" {
		t.Fatalf("setting set: saw %q", got)
	}
	s.ClientIPHeader = "Fly-Client-IP"
	if got := s.proxySeen(); got != "" {
		t.Fatalf("setting set later: saw %q", got)
	}
}
