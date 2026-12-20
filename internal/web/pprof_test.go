package web

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
)

// pprofServer is the app with token as MERGEPACE_DEBUG_TOKEN ("" for none)
// and "the-api-token" as MERGEPACE_API_TOKEN, which must not open them.
func pprofServer(t *testing.T, token string) (*httptest.Server, *Server) {
	t.Helper()
	gh := fakeGitHub(t)
	t.Cleanup(gh.Close)
	app, err := New(&github.Client{BaseURL: gh.URL, HTTP: gh.Client()}, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	app.runReport = func(*job) {}
	app.APIToken = "the-api-token"
	app.DebugToken = token
	srv := serveApp(t, app)
	return srv, app
}

func pprofGet(t *testing.T, url, token string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, url, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestPprofNeedsToken(t *testing.T) {
	t.Parallel()
	srv, app := pprofServer(t, "the-admin-token")
	for _, path := range []string{"/debug/pprof/", "/debug/pprof/heap", "/debug/pprof/stats", "/debug/pprof/profile?seconds=1"} {
		for _, tok := range []string{"", "wrong-token", "the-admin-token-longer", "the-api-token"} {
			code, body := pprofGet(t, srv.URL+path, tok)
			if code != http.StatusUnauthorized {
				t.Errorf("%s with %q: got %d, want 401", path, tok, code)
			}
			if strings.Contains(body, "the-admin-token") {
				t.Errorf("%s: the answer shows the token", path)
			}
		}
	}
	if n := app.errs.total(time.Now()); n != 0 {
		t.Errorf("refusals counted as %d server errors", n)
	}
}

func TestPprofWithToken(t *testing.T) {
	t.Parallel()
	srv, app := pprofServer(t, "the-admin-token")
	const tok = "the-admin-token"
	if code, body := pprofGet(t, srv.URL+"/debug/pprof/", tok); code != 200 || !strings.Contains(body, "goroutine") {
		t.Errorf("index: got %d %.200q", code, body)
	}
	for _, p := range []string{"heap", "goroutine", "allocs"} {
		if code, body := pprofGet(t, srv.URL+"/debug/pprof/"+p+"?debug=1", tok); code != 200 || body == "" {
			t.Errorf("%s: got %d", p, code)
		}
	}
	if code, body := pprofGet(t, srv.URL+"/debug/pprof/profile?seconds=1", tok); code != 200 || len(body) == 0 {
		t.Errorf("cpu profile: got %d, %d bytes", code, len(body))
	}
	if code, _ := pprofGet(t, srv.URL+"/debug/pprof/cmdline", tok); code != http.StatusNotFound {
		t.Errorf("cmdline: got %d, want 404", code)
	}
	code, body := pprofGet(t, srv.URL+"/debug/pprof/stats", tok)
	var st runtimeStatsJSON
	if code != 200 || json.Unmarshal([]byte(body), &st) != nil || st.Goroutines == 0 || st.HeapInUse == 0 || st.MemoryLimit == 0 {
		t.Errorf("stats: got %d %q", code, body)
	}
	// A failing profile (e.g. a CPU profile while another runs: 500)
	// isn't a server error (errcount.go).
	fail := app.countErrors(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "busy", http.StatusInternalServerError)
	}))
	fail.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/debug/pprof/profile", nil))
	if n := app.errs.total(time.Now()); n != 0 {
		t.Errorf("profiling counted as %d server errors", n)
	}
}

// The debug key opens nothing but the profiles.
func TestPprofTokenOpensNothingElse(t *testing.T) {
	t.Parallel()
	srv, _ := pprofServer(t, "the-admin-token")
	if code, _ := pprofGet(t, srv.URL+"/api/v1/launchers", "the-admin-token"); code < 400 {
		t.Errorf("GET /api/v1/launchers with the debug key: got %d", code)
	}
}

func TestPprofOffWithoutToken(t *testing.T) {
	t.Parallel()
	srv, _ := pprofServer(t, "")
	for _, tok := range []string{"", "anything", "the-api-token"} {
		for _, path := range []string{"/debug/pprof/", "/debug/pprof/heap", "/debug/pprof/stats"} {
			if code, _ := pprofGet(t, srv.URL+path, tok); code != http.StatusNotFound {
				t.Errorf("%s with %q: got %d, want 404", path, tok, code)
			}
		}
	}
}
