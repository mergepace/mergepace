package web

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
)

// rawClient sends Accept-Encoding as the test sets it and hands back the
// body as it came, compressed or not.
func rawClient(t *testing.T) *http.Client {
	t.Helper()
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.DisableCompression = true
	t.Cleanup(tr.CloseIdleConnections)
	return &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// fetchAE asks for u with Accept-Encoding ae ("" for none) and returns the
// answer and its body, unzipped when it came gzipped.
func fetchAE(t *testing.T, c *http.Client, method, u, ae string, hdr ...string) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest(method, u, nil)
	if ae != "" {
		req.Header.Set("Accept-Encoding", ae)
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	return resp, unzipBody(t, resp.Header, resp.Body)
}

func unzipBody(t *testing.T, h http.Header, body io.Reader) string {
	t.Helper()
	if h.Get("Content-Encoding") == "gzip" {
		zr, err := gzip.NewReader(body)
		if err != nil {
			t.Fatalf("not gzip: %v", err)
		}
		body = zr
	}
	b, err := io.ReadAll(body)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func hasVary(h http.Header) bool {
	for _, v := range h.Values("Vary") {
		if strings.Contains(v, "Accept-Encoding") {
			return true
		}
	}
	return false
}

// A page, a stylesheet and a script come back gzipped when asked, with
// the same content as plain; the static files stay cached for a year, and
// the second ask comes from the kept copy.
func TestCompressPagesStylesScripts(t *testing.T) {
	t.Parallel()
	gh := fakeGitHub(t)
	defer gh.Close()
	srv := newTestServer(t, gh)
	defer srv.Close()
	c := rawClient(t)
	files := embeddedStatic()
	for _, u := range []string{"/docs", files.URL("app.css"), files.URL("app.js"), files.URL("htmx.min.js")} {
		plainResp, plainBody := fetchAE(t, c, http.MethodGet, srv.URL+u, "")
		if plainResp.StatusCode != http.StatusOK || plainResp.Header.Get("Content-Encoding") != "" || len(plainBody) < compressMin {
			t.Fatalf("%s plain: %d %q, %d bytes", u, plainResp.StatusCode, plainResp.Header.Get("Content-Encoding"), len(plainBody))
		}
		for round := range 2 { // the second time from the kept copy, for static files
			resp, body := fetchAE(t, c, http.MethodGet, srv.URL+u, "gzip, deflate, br")
			if resp.Header.Get("Content-Encoding") != "gzip" || !hasVary(resp.Header) {
				t.Fatalf("%s: Content-Encoding %q, Vary %q", u, resp.Header.Get("Content-Encoding"), resp.Header.Values("Vary"))
			}
			if body != plainBody {
				t.Fatalf("%s: the unzipped body differs from the plain one", u)
			}
			if resp.ContentLength >= int64(len(plainBody)) {
				t.Errorf("%s: %d bytes compressed, %d plain", u, resp.ContentLength, len(plainBody))
			}
			if strings.HasPrefix(u, "/static/") {
				if cc := resp.Header.Get("Cache-Control"); !strings.Contains(cc, "immutable") {
					t.Errorf("%s: Cache-Control %q, want immutable", u, cc)
				}
				// The kept copy's length is known; the first, compressed as it
				// goes, has none.
				if n, err := strconv.Atoi(resp.Header.Get("Content-Length")); round == 1 && (err != nil || n == 0) {
					t.Errorf("%s: Content-Length %q", u, resp.Header.Get("Content-Length"))
				}
				// The weak validator still gets a 304.
				again, _ := fetchAE(t, c, http.MethodGet, srv.URL+u, "gzip", "If-None-Match", resp.Header.Get("ETag"))
				if again.StatusCode != http.StatusNotModified {
					t.Errorf("%s with its ETag: %d, want 304", u, again.StatusCode)
				}
			}
		}
	}
}

// serveCompress runs h behind compress for one request.
func serveCompress(t *testing.T, req *http.Request, h http.HandlerFunc) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	compress(h).ServeHTTP(rec, req)
	return rec
}

var bigPage = strings.Repeat("<p>Mergepace hands out tasks.</p>\n", 100)

func pageHandler(body string, set ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		for i := 0; i+1 < len(set); i += 2 {
			w.Header().Set(set[i], set[i+1])
		}
		_, _ = io.WriteString(w, body)
	}
}

func gzipReq(method, target, ae string) *http.Request {
	req := httptest.NewRequest(method, target, nil)
	if ae != "" {
		req.Header.Set("Accept-Encoding", ae)
	}
	return req
}

// Plain when the browser doesn't ask for gzip, refuses it, or the body is
// short; gzipped when it asks, "*" included.
func TestCompressOnlyWhenAskedAndWorthIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, ae, body string
		gz             bool
	}{
		{"asked", "gzip", bigPage, true},
		{"asked among others", "br;q=1.0, gzip;q=0.8", bigPage, true},
		{"any", "*", bigPage, true},
		{"not asked", "", bigPage, false},
		{"only others", "br, deflate", bigPage, false},
		{"refused", "gzip;q=0", bigPage, false},
		{"refused with any", "*, gzip;q=0", bigPage, false},
		{"any refused", "*;q=0", bigPage, false},
		{"weight unreadable", "gzip;q=x", bigPage, false},
		{"short", "gzip", strings.Repeat("a", compressMin-1), false},
	} {
		rec := serveCompress(t, gzipReq(http.MethodGet, "/r/acme/app/today", tc.ae), pageHandler(tc.body))
		if got := rec.Header().Get("Content-Encoding") == "gzip"; got != tc.gz {
			t.Errorf("%s: gzipped %v, want %v", tc.name, got, tc.gz)
		}
		if !hasVary(rec.Header()) {
			t.Errorf("%s: no Vary: Accept-Encoding", tc.name)
		}
		if body := unzipBody(t, rec.Header(), rec.Body); body != tc.body {
			t.Errorf("%s: body changed", tc.name)
		}
	}
}

// The live stream is never compressed or held back: its first event
// arrives before the handler ends.
func TestCompressNeverHoldsTheLiveStream(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	srv := httptest.NewServer(compress(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: first\n\n")
		w.(http.Flusher).Flush()
		<-release
	})))
	defer srv.Close()
	defer close(release)
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/r/acme/app/changes", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	resp, err := rawClient(t).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if ce := resp.Header.Get("Content-Encoding"); ce != "" {
		t.Fatalf("Content-Encoding %q on the live stream", ce)
	}
	line := make([]byte, len("data: first\n\n"))
	if _, err := io.ReadFull(resp.Body, line); err != nil || string(line) != "data: first\n\n" {
		t.Fatalf("first event: %q %v", line, err)
	}
}

// A flush while still deciding sends the answer plain at once; a flush
// while compressing sends what was compressed so far.
func TestCompressFlushWorks(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		first string
		gz    bool
	}{
		{"short start", "<p>loading</p>", false},
		{"long start", bigPage, true},
	} {
		release := make(chan struct{})
		srv := httptest.NewServer(compress(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			_, _ = io.WriteString(w, tc.first)
			http.NewResponseController(w).Flush() // through Unwrap and Flush both
			<-release
			_, _ = io.WriteString(w, "<p>done</p>")
		})))
		req, _ := http.NewRequest(http.MethodGet, srv.URL+"/r/acme/app/today", nil)
		req.Header.Set("Accept-Encoding", "gzip")
		resp, err := rawClient(t).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		if got := resp.Header.Get("Content-Encoding") == "gzip"; got != tc.gz {
			t.Fatalf("%s: gzipped %v, want %v", tc.name, got, tc.gz)
		}
		var body io.Reader = resp.Body
		if tc.gz {
			zr, err := gzip.NewReader(resp.Body)
			if err != nil {
				t.Fatal(err)
			}
			body = zr
		}
		first := make([]byte, len(tc.first))
		if _, err := io.ReadFull(body, first); err != nil || string(first) != tc.first {
			t.Fatalf("%s: the flushed start didn't arrive before the end: %v", tc.name, err)
		}
		close(release)
		rest, _ := io.ReadAll(body)
		if string(rest) != "<p>done</p>" {
			t.Fatalf("%s: rest %q", tc.name, rest)
		}
		resp.Body.Close()
		srv.Close()
	}
}

// Downloads, answers already encoded, 204, 304, HEAD and Range requests
// are passed on as they are.
func TestCompressLeavesOthersAlone(t *testing.T) {
	t.Parallel()
	encoded := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Header().Set("Content-Encoding", "br")
		_, _ = io.WriteString(w, bigPage)
	}
	status := func(code int) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(code)
		}
	}
	rangeReq := gzipReq(http.MethodGet, "/static/app.css", "gzip")
	rangeReq.Header.Set("Range", "bytes=0-99")
	for _, tc := range []struct {
		name string
		req  *http.Request
		h    http.HandlerFunc
		enc  string
	}{
		{"download", gzipReq(http.MethodGet, "/r/acme/app/export", "gzip"), pageHandler(bigPage, "Content-Type", "text/csv", "Content-Disposition", `attachment; filename="a.csv"`), ""},
		{"text download", gzipReq(http.MethodGet, "/r/acme/app/export", "gzip"), pageHandler(bigPage, "Content-Disposition", `attachment; filename="a.html"`), ""},
		{"binary", gzipReq(http.MethodGet, "/r/acme/app/file", "gzip"), pageHandler(bigPage, "Content-Type", "application/octet-stream"), ""},
		{"already encoded", gzipReq(http.MethodGet, "/r/acme/app/today", "gzip"), encoded, "br"},
		{"204", gzipReq(http.MethodGet, "/r/acme/app/today", "gzip"), status(http.StatusNoContent), ""},
		{"304", gzipReq(http.MethodGet, "/r/acme/app/today", "gzip"), status(http.StatusNotModified), ""},
		{"HEAD", gzipReq(http.MethodHead, "/r/acme/app/today", "gzip"), pageHandler(bigPage), ""},
		{"Range", rangeReq, pageHandler(bigPage), ""},
	} {
		rec := serveCompress(t, tc.req, tc.h)
		if got := rec.Header().Get("Content-Encoding"); got != tc.enc {
			t.Errorf("%s: Content-Encoding %q, want %q", tc.name, got, tc.enc)
		}
		if tc.req.Method == http.MethodHead || tc.name == "Range" {
			if hasVary(rec.Header()) {
				t.Errorf("%s: Vary added to an answer left alone", tc.name)
			}
		}
		if want := http.StatusOK; tc.name == "204" || tc.name == "304" {
			if rec.Code == want {
				t.Errorf("%s: status %d", tc.name, rec.Code)
			}
		}
	}
}

// Content-Length is right when the answer is plain and left out when it
// is compressed.
func TestCompressContentLength(t *testing.T) {
	t.Parallel()
	withLen := func(body string) http.HandlerFunc {
		return pageHandler(body, "Content-Length", strconv.Itoa(len(body)))
	}
	rec := serveCompress(t, gzipReq(http.MethodGet, "/r/acme/app/today", "gzip"), withLen(bigPage))
	if rec.Header().Get("Content-Encoding") != "gzip" || rec.Header().Get("Content-Length") != "" {
		t.Fatalf("compressed: encoding %q, length %q", rec.Header().Get("Content-Encoding"), rec.Header().Get("Content-Length"))
	}
	for _, body := range []string{"short", bigPage} {
		ae := "gzip"
		if body == bigPage {
			ae = ""
		}
		rec := serveCompress(t, gzipReq(http.MethodGet, "/r/acme/app/today", ae), withLen(body))
		if rec.Header().Get("Content-Encoding") != "" || rec.Header().Get("Content-Length") != strconv.Itoa(len(body)) || rec.Body.String() != body {
			t.Fatalf("plain %d bytes: encoding %q, length %q", len(body), rec.Header().Get("Content-Encoding"), rec.Header().Get("Content-Length"))
		}
	}
}

// A secret is never compressed (BREACH): an answer that shows one, or may,
// goes out plain, whatever the browser asks. Each such page and API
// answer: the press that makes or shows it (any method but GET), the paths
// that hand secrets to people and programs, the pages that show a secret
// made a moment ago (marked no-store), and a handler's noCompress.
func TestCompressNeverASecret(t *testing.T) {
	t.Parallel()
	secretPage := bigPage + `<code id="new-key-value">mp_secret_shown_once</code>`
	plain := pageHandler(secretPage)
	noStore := pageHandler(secretPage, "Cache-Control", "no-store")
	off := func(w http.ResponseWriter, r *http.Request) {
		noCompress(w)
		pageHandler(secretPage)(w, r)
	}
	for _, tc := range []struct {
		method, path string
		h            http.HandlerFunc
	}{
		// Presses that make a secret and show it in their answer.
		{"POST", "/connect/tokens", plain},                                  // an agent access key
		{"POST", "/r/acme/app/agents/ci-file", plain},                       // the CI key
		{"POST", "/r/acme/app/digest/settings", plain},                      // the digest webhook secret
		{"POST", "/r/acme/app/setup/task-sources", plain},                   // a task source's webhook secret
		{"POST", "/w/acme/people", plain},                                   // an invite link
		{"POST", "/w/acme/p/web/people", plain},                             // a project's invite link
		{"POST", "/w/acme/model-key", plain},                                // a model key's answer
		{"POST", "/cli/login", plain},                                       // the CLI's sign-in
		{"POST", "/cli/device", plain},                                      // the CLI's device code
		{"POST", "/cli/setup", plain},                                       // a setup code
		{"POST", "/r/acme/app/stop", plain},                                 // stop using: keys cancelled
		{"POST", "/api/v1/cli/exchange", plain},                             // the CLI's key
		{"POST", "/api/v1/cli/device", plain},                               // a device code
		{"POST", "/api/v1/cli/device/token", plain},                         // the device's key
		{"POST", "/api/v1/cli/setup/token", plain},                          // a setup key
		{"POST", "/api/v1/ci-login", plain},                                 // a CI run's key
		{"POST", "/api/v1/launchers", plain},                                // a launcher's secret
		{"POST", "/api/v1/launchers/l1/set-up-again", plain},                // a launcher's new secret
		{"POST", "/api/v1/levels/people/invites", plain},                    // an invite link
		{"PUT", "/api/v1/repos/acme/app/integrations/digest/secret", plain}, // an integration's secret
		{"POST", "/mcp", plain},                                             // start_info's approval key
		{"POST", "/oauth/register", plain},                                  // a connector's sign-in
		// Pages and answers read with GET that hand out secrets.
		{"GET", "/cli/login?code=ABCD", plain},
		{"GET", "/cli/device", plain},
		{"GET", "/cli/setup", plain},
		{"GET", "/cli/setup/part", plain},
		{"GET", "/invite?t=x", plain},
		{"GET", "/account", plain},
		{"GET", "/account/link", plain},
		{"GET", "/auth/callback?code=x", plain},
		{"GET", "/login", plain},
		{"GET", "/mcp", plain},
		{"GET", "/.well-known/oauth-authorization-server", plain},
		{"GET", "/api/v1/repos/acme/app/integrations", plain},
		{"GET", "/api/v1/work/git", plain},
		// Pages that show a secret made a moment ago, marked no-store.
		{"GET", "/r/acme/app/team", noStore}, // the new agent access key (keepNewKey)
		{"GET", "/r/acme/app/setup", noStore},
		{"GET", "/r/acme/app/digest/part", noStore},
		{"GET", "/w/acme/model-key", noStore},
		{"GET", "/start", noStore},
		{"GET", "/home/part", noStore},
		// A handler that says so.
		{"GET", "/r/acme/app/today", off},
	} {
		rec := serveCompress(t, gzipReq(tc.method, tc.path, "gzip"), tc.h)
		if ce := rec.Header().Get("Content-Encoding"); ce != "" || !strings.Contains(rec.Body.String(), "mp_secret_shown_once") {
			t.Errorf("%s %s: compressed (%q) an answer that shows a secret", tc.method, tc.path, ce)
		}
	}
}

// Through the real routes: the agent access key a press makes, in the
// htmx answer and on the Team page that shows it once, goes out plain.
func TestCompressNeverTheNewKey(t *testing.T) {
	t.Parallel()
	app, srv := tokenServer(t)
	// The server reads the clock from its own goroutines, so it is guarded.
	var mu sync.Mutex
	now := time.Now()
	app.Now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	c := noFollowT(t)
	c.Transport.(*http.Transport).DisableCompression = true
	press := func(hx bool) *http.Response {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/connect/tokens", strings.NewReader("repo=acme/app"))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Accept-Encoding", "gzip")
		if hx {
			req.Header.Set("HX-Request", "true")
		}
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	resp := press(true)
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.Header.Get("Content-Encoding") != "" || !bytes.Contains(b, []byte(agenttoken.Prefix)) {
		t.Fatalf("htmx press: %d, Content-Encoding %q, key shown %v", resp.StatusCode, resp.Header.Get("Content-Encoding"), bytes.Contains(b, []byte(agenttoken.Prefix)))
	}
	mu.Lock()
	now = now.Add(keyAgainWait) // not a double-click
	mu.Unlock()
	resp = press(false)
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("press: %d, want 303", resp.StatusCode)
	}
	var ck *http.Cookie
	for _, k := range resp.Cookies() {
		if k.Name == newKeyCookie {
			ck = k
		}
	}
	if ck == nil {
		t.Fatal("no cookie for the new key")
	}
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/r/acme/app/team", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	req.AddCookie(&http.Cookie{Name: ck.Name, Value: ck.Value})
	page, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer page.Body.Close()
	pb, _ := io.ReadAll(page.Body)
	if page.Header.Get("Content-Encoding") != "" || !bytes.Contains(pb, []byte(agenttoken.Prefix)) {
		t.Fatalf("Team page: %d, Content-Encoding %q, key shown %v", page.StatusCode, page.Header.Get("Content-Encoding"), bytes.Contains(pb, []byte(agenttoken.Prefix)))
	}
}
