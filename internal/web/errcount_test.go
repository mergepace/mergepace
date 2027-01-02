package web

import (
	"bytes"
	"errors"
	"github.com/mergepace/mergepace/internal/reqid"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/web/help"
	"github.com/mergepace/mergepace/internal/web/help/helptest"
)

// The ring counts the errors of the last errWindow only: one at the
// window's last second still counts, one a full window old doesn't.
func TestErrCountWindow(t *testing.T) {
	t.Parallel()

	var c errCount
	t0 := time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)
	c.add(t0)
	c.add(t0.Add(time.Second))
	c.add(t0.Add(time.Second))
	if n := c.total(t0.Add(time.Second)); n != 3 {
		t.Fatalf("total = %d, want 3", n)
	}
	if n := c.total(t0.Add(errWindow - time.Second)); n != 3 {
		t.Fatalf("at the window's last second: %d, want 3", n)
	}
	if n := c.total(t0.Add(errWindow)); n != 2 {
		t.Fatalf("a full window later: %d, want 2", n)
	}
	// A bucket reused a window later starts again from nothing.
	c.add(t0.Add(errWindow))
	if n := c.total(t0.Add(errWindow)); n != 3 {
		t.Fatalf("after reuse: %d, want 3", n)
	}
	if n := c.total(t0.Add(2*errWindow + time.Second)); n != 0 {
		t.Fatalf("long after: %d, want 0", n)
	}
}

func TestErrCountRace(t *testing.T) {
	t.Parallel()

	var c errCount
	now := time.Now()
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 100 {
				c.add(now)
				c.total(now)
			}
		}()
	}
	wg.Wait()
	if n := c.total(now); n != 800 {
		t.Fatalf("total = %d, want 800", n)
	}
}

func errSite(t *testing.T) (*Server, *bytes.Buffer, *time.Time) {
	t.Helper()
	var logs bytes.Buffer
	app, err := New(&github.Client{BaseURL: "http://127.0.0.1:0"}, config.Default(), slog.New(slog.NewTextHandler(&logs, nil)))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)
	app.Now = func() time.Time { return now }
	app.WebhookSecret = ""
	return app, &logs, &now
}

// /healthz/deep answers 503 with the count at errSpike server errors in
// the last errWindow, and 200 again once they fall under it; /healthz and
// /readyz don't look at them.
func TestHealthzDeepErrorSpike(t *testing.T) {
	t.Parallel()

	app, _, now := errSite(t)
	h := app.Handler()
	get := func(path string) (int, string) {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		return w.Code, strings.TrimSpace(w.Body.String())
	}
	t0 := *now
	for range errSpike - 1 {
		app.errs.add(t0)
	}
	if code, body := get("/healthz/deep"); code != http.StatusOK {
		t.Fatalf("%d errors: %d %q, want 200", errSpike-1, code, body)
	}
	app.errs.add(t0)
	*now = t0.Add(deepReuse) // past the reused answer
	code, body := get("/healthz/deep")
	if code != http.StatusServiceUnavailable || body != "20 server errors in the last 5 minutes: see the server log" {
		t.Fatalf("%d errors: %d %q, want 503 with the count", errSpike, code, body)
	}
	for _, p := range []string{"/healthz", "/readyz"} {
		if code, body := get(p); code != http.StatusOK {
			t.Fatalf("GET %s during a spike: %d %q, want 200", p, code, body)
		}
	}
	*now = t0.Add(errWindow)
	if code, body := get("/healthz/deep"); code != http.StatusOK {
		t.Fatalf("5 minutes later: %d %q, want 200", code, body)
	}
}

// A handler's panic is answered 500 in plain words, logged once with the
// method and route pattern only (no path, query string or headers), and
// counted. Its text names "Report a problem" only when the link exists.
func TestHandlerPanicRecovered(t *testing.T) {
	t.Parallel()

	for _, support := range []string{"", "https://example.com/help"} {
		app, logs, now := errSite(t)
		app.SupportURL = support
		mux := http.NewServeMux()
		mux.HandleFunc("GET /boom/{id}", func(http.ResponseWriter, *http.Request) { panic("broken") })
		h := app.countErrors(mux)
		req := httptest.NewRequest(http.MethodGet, "/boom/secretrepo?token=hush", nil)
		req.Header.Set("Authorization", "Bearer sealed-value")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		want := "Something went wrong on our side. Try again."
		if support != "" {
			want = "Something went wrong on our side. Try again; if it keeps happening, use Report a problem."
		}
		if w.Code != http.StatusInternalServerError || strings.TrimSpace(w.Body.String()) != want {
			t.Fatalf("support %q: %d %q, want 500 %q", support, w.Code, w.Body.String(), want)
		}
		if n := app.errs.total(*now); n != 1 {
			t.Fatalf("counted %d, want 1", n)
		}
		log := logs.String()
		if strings.Count(log, "\n") != 1 || !strings.Contains(log, "panic in a handler") || !strings.Contains(log, "GET /boom/{id}") {
			t.Fatalf("log %q, want one line with the route pattern", log)
		}
		for _, leak := range []string{"secretrepo", "hush", "sealed-value"} {
			if strings.Contains(log, leak) {
				t.Fatalf("log names %q: %q", leak, log)
			}
		}
	}
}

// 5xx answers are counted and logged once; other answers aren't. A panic
// after the answer started is counted, and the answer left as it is.
func TestServerErrorsCounted(t *testing.T) {
	t.Parallel()

	app, logs, now := errSite(t)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /fail", func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "down", http.StatusBadGateway) })
	mux.HandleFunc("GET /missing", func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "no", http.StatusNotFound) })
	mux.HandleFunc("GET /ok", func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "fine") })
	mux.HandleFunc("GET /late", func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, "partial")
		panic("late")
	})
	h := app.countErrors(mux)
	serve := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		return w
	}
	serve("/fail")
	serve("/missing")
	serve("/ok")
	if n := app.errs.total(*now); n != 1 {
		t.Fatalf("counted %d, want 1 (the 502)", n)
	}
	if log := logs.String(); strings.Count(log, "\n") != 1 || !strings.Contains(log, "status=502") || !strings.Contains(log, "GET /fail") {
		t.Fatalf("log %q, want one line for the 502", log)
	}
	if w := serve("/late"); w.Code != http.StatusOK || w.Body.String() != "partial" {
		t.Fatalf("panic after the answer started: %d %q, want it left as it was", w.Code, w.Body.String())
	}
	if n := app.errs.total(*now); n != 2 {
		t.Fatalf("counted %d, want 2", n)
	}
}

// http.ErrAbortHandler cuts the answer short on purpose: it isn't counted
// and is passed on to net/http.
func TestAbortHandlerPassedOn(t *testing.T) {
	t.Parallel()

	app, _, now := errSite(t)
	h := app.countErrors(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }))
	defer func() {
		if v := recover(); v != http.ErrAbortHandler {
			t.Fatalf("recovered %v, want http.ErrAbortHandler", v)
		}
		if n := app.errs.total(*now); n != 0 {
			t.Fatalf("counted %d, want 0", n)
		}
	}()
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
}

// The writer passed to handlers still reaches the one underneath, so
// streamed answers (http.ResponseController) keep working.
func TestStatusWriterUnwraps(t *testing.T) {
	t.Parallel()

	app, _, _ := errSite(t)
	h := app.countErrors(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Errorf("flush: %v", err)
		}
		if err := http.NewResponseController(w).SetWriteDeadline(time.Now().Add(time.Second)); err != nil {
			t.Errorf("write deadline: %v", err)
		}
	}))
	srv := httptest.NewServer(h)
	defer srv.Close()
	resp, err := srv.Client().Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
}

// #1503: a panic at a health address is still counted; a panic's value
// can carry outside text, so the log gives its type and the stack only.
func TestPanicValueNotLogged(t *testing.T) {
	t.Parallel()

	app, logs, now := errSite(t)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /readyz", func(http.ResponseWriter, *http.Request) {
		panic("no repository acme/secret-app at /r/acme/secret-app")
	})
	mux.HandleFunc("GET /err", func(http.ResponseWriter, *http.Request) {
		panic(errors.New("header X-Token: hush-hush"))
	})
	h := app.countErrors(mux)
	for _, p := range []string{"/readyz", "/err"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, p, nil))
		if w.Code != http.StatusInternalServerError {
			t.Fatalf("GET %s: %d, want 500", p, w.Code)
		}
	}
	if n := app.errs.total(*now); n != 2 {
		t.Fatalf("counted %d, want 2 (a panic at a health address counts)", n)
	}
	log := logs.String()
	if strings.Count(log, "panic in a handler") != 2 || !strings.Contains(log, "panic=string") || !strings.Contains(log, "panic=*errors.errorString") {
		t.Fatalf("log %q, want two panic lines with the values' types", log)
	}
	for _, leak := range []string{"secret-app", "hush-hush", "X-Token"} {
		if strings.Contains(log, leak) {
			t.Fatalf("log names %q: %q", leak, log)
		}
	}
}

// With reports on and no support address, a panic's answer names Report a
// problem to someone signed in, and not to someone signed out (who has no
// link).
func TestPanicTextNamesReportWhenReportsOn(t *testing.T) {
	t.Setenv(help.ReportsEnv, "on")
	t.Setenv(help.SupportEnv, "")
	db := &helpReports{fakeLaunchers: &fakeLaunchers{saved: map[string]launcher.Launcher{}}, Reports: &helptest.Reports{}}
	var app *Server
	site, _, _ := signinAppWith(t, fakeOAuth(t), func(a *Server, _ *auth.Sessions) { a.Launch.Store = db; app = a })
	browser, _ := signIn(t, site, "good")
	mux := http.NewServeMux()
	mux.HandleFunc("GET /boom", func(http.ResponseWriter, *http.Request) { panic("broken") })
	h := app.countErrors(mux)
	siteURL, _ := url.Parse(site.URL)
	ask := func(cookies bool) string {
		req := httptest.NewRequest(http.MethodGet, "/boom", nil)
		if cookies {
			for _, c := range browser.Jar.Cookies(siteURL) {
				req.AddCookie(c)
			}
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w.Body.String()
	}
	if got := ask(true); !strings.Contains(got, "use Report a problem") {
		t.Fatalf("signed in: %q, want it to name Report a problem", got)
	}
	if got := ask(false); strings.Contains(got, "Report a problem") {
		t.Fatalf("signed out: %q, want no Report a problem", got)
	}
}

func TestRequestIDOnServerError(t *testing.T) {
	t.Parallel()

	const trace = "4bf92f3577b34da6a3ce929d0e0e4736"
	app, _, _ := errSite(t)
	var seen string
	h := app.countErrors(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = reqid.From(r.Context())
		http.Error(w, "down", http.StatusBadGateway)
	}))
	serve := func(traceparent string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodGet, "/x", nil)
		if traceparent != "" {
			r.Header.Set("traceparent", traceparent)
		}
		h.ServeHTTP(w, r)
		return w
	}
	if w := serve("00-" + trace + "-00f067aa0ba902b7-01"); w.Header().Get(reqid.Header) != trace || seen != trace {
		t.Fatalf("header %q, context %q, want the traceparent's trace ID", w.Header().Get(reqid.Header), seen)
	}
	w := serve("not a trace <script>")
	if got := w.Header().Get(reqid.Header); !reqid.Valid(got) || seen != got {
		t.Fatalf("header %q, context %q, want a new valid ID", got, seen)
	}
}
