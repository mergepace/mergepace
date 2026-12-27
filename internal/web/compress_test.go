package web

// Compression through the real routes (internal/web/compress has the rest).

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/web/compress"
)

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
	var body io.Reader = resp.Body
	if resp.Header.Get("Content-Encoding") == "gzip" {
		zr, err := gzip.NewReader(resp.Body)
		if err != nil {
			t.Fatalf("not gzip: %v", err)
		}
		body = zr
	}
	b, err := io.ReadAll(body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, string(b)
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
	c := noFollowT(t)
	c.Transport.(*http.Transport).DisableCompression = true
	files := embeddedStatic()
	for _, u := range []string{"/docs", files.URL("app.css"), files.URL("app.js"), files.URL("htmx.min.js")} {
		plainResp, plainBody := fetchAE(t, c, http.MethodGet, srv.URL+u, "")
		if plainResp.StatusCode != http.StatusOK || plainResp.Header.Get("Content-Encoding") != "" || len(plainBody) < compress.Min {
			t.Fatalf("%s plain: %d %q, %d bytes", u, plainResp.StatusCode, plainResp.Header.Get("Content-Encoding"), len(plainBody))
		}
		for round := range 2 { // the second time from the kept copy, for static files
			resp, body := fetchAE(t, c, http.MethodGet, srv.URL+u, "gzip, deflate, br")
			if resp.Header.Get("Content-Encoding") != "gzip" || !strings.Contains(strings.Join(resp.Header.Values("Vary"), ","), "Accept-Encoding") {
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

// Through the real routes: the agent access key a press makes, in the
// htmx answer and on the Agents page that shows it once, goes out plain.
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
	plainWithKey(t, "htmx press", resp, b)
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
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/r/acme/app/agents", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	req.AddCookie(&http.Cookie{Name: ck.Name, Value: ck.Value})
	page, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer page.Body.Close()
	pb, _ := io.ReadAll(page.Body)
	plainWithKey(t, "Agents page", page, pb)
}

// plainWithKey fails unless the answer came back plain (no Content-Encoding)
// and shows the new key.
func plainWithKey(t *testing.T, what string, resp *http.Response, body []byte) {
	t.Helper()
	shown := bytes.Contains(body, []byte(agenttoken.Prefix))
	if enc := resp.Header.Get("Content-Encoding"); enc != "" || !shown {
		t.Fatalf("%s: %d, Content-Encoding %q, key shown %v", what, resp.StatusCode, enc, shown)
	}
}
