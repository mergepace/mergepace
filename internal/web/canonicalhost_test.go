package web

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// served is a handler that answers 200 "served", to tell a request let
// through from one redirected.
var served = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
	w.Write([]byte("served"))
})

// canonicalDo sends method target with Host host through canonicalHost for
// public, and returns the answer.
func canonicalDo(public, method, host, target string) *httptest.ResponseRecorder {
	s := &Server{PublicURL: public}
	r := httptest.NewRequest(method, target, nil)
	r.Host = host
	w := httptest.NewRecorder()
	s.canonicalHost(served).ServeHTTP(w, r)
	return w
}

// A GET or HEAD on another address goes to the same path and query on the
// public address with a 308; the public address itself (any case, its
// default port), other methods, the health addresses and addresses only
// reachable from inside are served as they were.
func TestCanonicalHost(t *testing.T) {
	t.Parallel()
	const public = "https://app.mergepace.com"
	const other = "mergepace-123456789012.us-central1.run.app"
	for _, c := range []struct {
		name, method, host, target string
		to                         string // "": served
	}{
		{"GET elsewhere", "GET", other, "/r/acme/app/setup?tab=x&y=1", "https://app.mergepace.com/r/acme/app/setup?tab=x&y=1"},
		{"HEAD elsewhere", "HEAD", other, "/", "https://app.mergepace.com/"},
		{"a path that looks like an address", "GET", other, "//evil.example/x", "https://app.mergepace.com//evil.example/x"},
		{"POST elsewhere", "POST", other, "/webhooks/github", ""},
		{"PUT elsewhere", "PUT", other, "/api/v1/x", ""},
		{"public address", "GET", "app.mergepace.com", "/r/acme/app", ""},
		{"public address, other case and default port", "GET", "App.Mergepace.com:443", "/", ""},
		{"public address, another port", "GET", "app.mergepace.com:8443", "/", "https://app.mergepace.com/"},
		{"/health", "GET", other, "/health", ""},
		{"/healthz", "GET", other, "/healthz", ""},
		{"/healthz/deep", "GET", other, "/healthz/deep", ""},
		{"/healthz/app", "GET", other, "/healthz/app", ""},
		{"/ready", "GET", other, "/ready", ""},
		{"/readyz", "GET", other, "/readyz", ""},
		{"localhost", "GET", "localhost:8080", "/", ""},
		{"127.0.0.1", "GET", "127.0.0.1:8080", "/", ""},
		{"::1", "GET", "[::1]:8080", "/", ""},
		{"a private address (a proxy passing its own)", "GET", "10.0.0.5:8080", "/", ""},
		{"a name without a dot", "GET", "mergepace:8080", "/", ""},
		{"a public address", "GET", "203.0.113.7", "/x", "https://app.mergepace.com/x"},
		{"no Host", "GET", "", "/", ""},
	} {
		w := canonicalDo(public, c.method, c.host, c.target)
		if c.to == "" {
			if w.Code != http.StatusOK || w.Body.String() != "served" {
				t.Errorf("%s: %d %q, want it served", c.name, w.Code, w.Body.String())
			}
			continue
		}
		if w.Code != http.StatusPermanentRedirect || w.Header().Get("Location") != c.to {
			t.Errorf("%s: %d to %q, want 308 to %q", c.name, w.Code, w.Header().Get("Location"), c.to)
		}
	}
}

// Without a public address, or with one Mergepace can't use, nothing is
// redirected; an http one compares its own default port, and a path on it
// is kept in front.
func TestCanonicalHostSetting(t *testing.T) {
	t.Parallel()
	for _, public := range []string{"", "  ", "app.mergepace.com", "ftp://app.mergepace.com", "https://", "https://user:pw@app.mergepace.com"} {
		if w := canonicalDo(public, "GET", "other.example", "/x"); w.Code != http.StatusOK {
			t.Errorf("public address %q: %d, want served", public, w.Code)
		}
	}
	if w := canonicalDo("http://mp.local:80/", "GET", "MP.local", "/x"); w.Code != http.StatusOK {
		t.Errorf("http public address without its default port: %d, want served", w.Code)
	}
	w := canonicalDo("https://example.com/mergepace/", "GET", "other.example", "/r/acme/app?x=1")
	if got, want := w.Header().Get("Location"), "https://example.com/mergepace/r/acme/app?x=1"; w.Code != http.StatusPermanentRedirect || got != want {
		t.Errorf("public address with a path: %d to %q, want 308 to %q", w.Code, got, want)
	}
}
