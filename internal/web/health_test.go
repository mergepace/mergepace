package web

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/jobwatch"
)

func TestReadyz(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		db   func() bool
		set  func() bool
		want int
	}{
		{"no database", nil, nil, 200},
		{"database up", func() bool { return true }, func() bool { return true }, 200},
		{"database down", func() bool { return false }, nil, 503},
		{"settings unread", func() bool { return true }, func() bool { return false }, 503},
	} {
		s := &Server{DatabaseReady: tc.db, SettingsReady: tc.set}
		w := httptest.NewRecorder()
		s.readyz(w, httptest.NewRequest(http.MethodGet, "/readyz", nil))
		if w.Code != tc.want {
			t.Errorf("%s: got %d, want %d", tc.name, w.Code, tc.want)
		}
	}
}

// /readyz is registered in Handler(), so a host's readiness check reaches
// it: a request through the routes, not a call to readyz.
func TestReadyzRoute(t *testing.T) {
	t.Parallel()

	app, err := New(&github.Client{BaseURL: "http://127.0.0.1:0"}, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	up := false
	app.DatabaseReady = func() bool { return up }
	h := app.Handler()
	for _, want := range []int{503, 200} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/readyz", nil))
		if w.Code != want {
			t.Errorf("database up %v: GET /readyz got %d, want %d", up, w.Code, want)
		}
		up = true
	}
}

// deepServer is a server with webhooks on, the GitHub App installed
// somewhere (installed says), a clock at now and the last webhook ago.
func deepServer(now *time.Time, ago time.Duration, installed bool) *Server {
	s := &Server{WebhookSecret: "s", Now: func() time.Time { return *now }}
	s.installedAnywhere = func(context.Context) bool { return installed }
	s.health.lastHook = now.Add(-ago)
	return s
}

func getDeep(s *Server) (int, string) {
	w := httptest.NewRecorder()
	s.healthzDeep(w, httptest.NewRequest(http.MethodGet, "/healthz/deep", nil))
	return w.Code, strings.TrimSpace(w.Body.String())
}

func TestHealthzDeep(t *testing.T) {
	t.Parallel()

	down := func(context.Context) error {
		return errors.New("dial tcp 10.0.0.5:5432: connection refused, password=hunter2")
	}
	up := func(context.Context) error { return nil }
	for _, tc := range []struct {
		name      string
		ping      func(context.Context) error
		ready     func() bool
		ago       time.Duration
		installed bool
		secret    string
		want      int
		says      string
	}{
		{name: "database down", ping: down, ago: time.Minute, installed: true, secret: "s", want: 503, says: "database not reached: check DATABASE_URL"},
		{name: "database not ready, no ping", ready: func() bool { return false }, ago: time.Minute, installed: true, secret: "s", want: 503, says: "database not reached"},
		{name: "no installations", ping: up, ago: 3 * time.Hour, installed: false, secret: "s", want: 200, says: "ok"},
		{name: "recent webhook", ping: up, ago: 2 * time.Minute, installed: true, secret: "s", want: 200, says: "ok"},
		{name: "webhook 31 minutes ago", ping: up, ago: 31 * time.Minute, installed: true, secret: "s", want: 503, says: "no webhook for 31 minutes: check the GitHub App's webhook deliveries"},
		{name: "webhooks off", ping: up, ago: 3 * time.Hour, installed: true, secret: "", want: 200, says: "ok"},
		{name: "no database at all", ago: time.Minute, installed: true, secret: "s", want: 200, says: "ok"},
	} {
		now := time.Date(2026, 11, 11, 9, 0, 0, 0, time.UTC)
		s := deepServer(&now, tc.ago, tc.installed)
		s.WebhookSecret = tc.secret
		s.DatabasePing, s.DatabaseReady = tc.ping, tc.ready
		code, body := getDeep(s)
		if code != tc.want || !strings.HasPrefix(body, tc.says) {
			t.Errorf("%s: got %d %q, want %d %q…", tc.name, code, body, tc.want, tc.says)
		}
		if strings.Contains(body, "hunter2") || strings.Contains(body, "10.0.0.5") {
			t.Errorf("%s: the answer shows the database error: %q", tc.name, body)
		}
	}
}

// A webhook clears the alert, and a failed listing of installations counts
// as installed, so a webhook outage isn't hidden when GitHub can't be asked.
func TestHealthzDeepWebhookRecovers(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 11, 9, 0, 0, 0, time.UTC)
	s := deepServer(&now, 45*time.Minute, true)
	if code, body := getDeep(s); code != 503 || body != "no webhook for 45 minutes: check the GitHub App's webhook deliveries" {
		t.Fatalf("stale: got %d %q", code, body)
	}
	s.noteWebhook()
	now = now.Add(deepReuse) // the last answer is reused until then
	if code, _ := getDeep(s); code != 200 {
		t.Errorf("after a webhook: got %d, want 200", code)
	}
}

// One answer is reused for deepReuse, so the public address can't make
// the server ping its database on every request.
func TestHealthzDeepReused(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 11, 9, 0, 0, 0, time.UTC)
	s := deepServer(&now, time.Minute, true)
	pings := 0
	s.DatabasePing = func(context.Context) error { pings++; return nil }
	for range 5 {
		getDeep(s)
	}
	if pings != 1 {
		t.Errorf("5 calls in a row pinged the database %d times, want 1", pings)
	}
	now = now.Add(deepReuse + time.Second)
	getDeep(s)
	if pings != 2 {
		t.Errorf("after %v: %d pings, want 2", deepReuse, pings)
	}
}

// A visitor who hangs up at once doesn't cancel the check, so no failed
// answer is kept and served to the uptime checker.
func TestHealthzDeepCancelledRequest(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 11, 9, 0, 0, 0, time.UTC)
	s := deepServer(&now, time.Minute, true)
	s.DatabasePing = func(ctx context.Context) error { return ctx.Err() }
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	w := httptest.NewRecorder()
	s.healthzDeep(w, httptest.NewRequest(http.MethodGet, "/healthz/deep", nil).WithContext(ctx))
	if w.Code != 200 {
		t.Errorf("cancelled request: got %d %q, want 200", w.Code, w.Body.String())
	}
	if code, body := getDeep(s); code != 200 {
		t.Errorf("next request: got %d %q, want 200", code, body)
	}
}

// Requests that arrive together while the answer is stale run one check.
func TestHealthzDeepConcurrent(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 11, 9, 0, 0, 0, time.UTC)
	s := deepServer(&now, time.Minute, true)
	var pings atomic.Int32
	release := make(chan struct{})
	s.DatabasePing = func(context.Context) error {
		pings.Add(1)
		<-release
		return nil
	}
	var wg sync.WaitGroup
	for range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if code, body := getDeep(s); code != 200 {
				t.Errorf("got %d %q, want 200", code, body)
			}
		}()
	}
	waitUntil(t, "the first ping", func() bool { return pings.Load() != 0 })
	// A request that comes after the first one answers either waits for it
	// or reads its saved answer: the count below holds either way.
	close(release)
	wg.Wait()
	if n := pings.Load(); n != 1 {
		t.Errorf("10 requests at once pinged the database %d times, want 1", n)
	}
}

// /healthz/deep is registered, a signed webhook resets its clock, and
// /healthz and /readyz still answer 200 while webhooks are quiet (a host's
// probes must not fail then).
func TestHealthzDeepRoute(t *testing.T) {
	t.Parallel()

	app, err := New(&github.Client{BaseURL: "http://127.0.0.1:0"}, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 11, 9, 0, 0, 0, time.UTC)
	app.Now = func() time.Time { return now }
	app.WebhookSecret = "s3cret"
	app.installedAnywhere = func(context.Context) bool { return true }
	app.health.lastHook = now.Add(-time.Hour)
	site := serveApp(t, app)
	get := func(path string) int {
		resp, err := http.Get(site.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if got := get("/healthz/deep"); got != 503 {
		t.Errorf("an hour without webhooks: GET /healthz/deep got %d, want 503", got)
	}
	for _, path := range []string{"/healthz", "/readyz", "/health", "/ready"} {
		if got := get(path); got != 200 {
			t.Errorf("an hour without webhooks: GET %s got %d, want 200", path, got)
		}
	}
	body := `{"zen":"hi"}`
	if code := deliver(t, site.URL, "ping", body, sign("s3cret", body)); code >= 300 {
		t.Fatalf("webhook: %d", code)
	}
	now = now.Add(deepReuse)
	if got := get("/healthz/deep"); got != 200 {
		t.Errorf("after a webhook: GET /healthz/deep got %d, want 200", got)
	}
}

// #1503: the 503s the health addresses answer while the database is down
// aren't server errors: 25 failing /readyz (and /healthz/deep) answers
// leave /healthz/deep at 200 once the database answers.
func TestHealthProbesNotCounted(t *testing.T) {
	t.Parallel()

	app, err := New(&github.Client{BaseURL: "http://127.0.0.1:0"}, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 11, 9, 0, 0, 0, time.UTC)
	app.Now = func() time.Time { return now }
	app.WebhookSecret = ""
	var up atomic.Bool
	app.DatabaseReady = up.Load
	h := app.Handler()
	get := func(path string) int {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		return w.Code
	}
	for i := range 25 {
		if code := get("/readyz"); code != http.StatusServiceUnavailable {
			t.Fatalf("database down: GET /readyz got %d, want 503", code)
		}
		if i%5 == 0 {
			now = now.Add(deepReuse) // a fresh check, not the reused answer
			if code := get("/healthz/deep"); code != http.StatusServiceUnavailable {
				t.Fatalf("database down: GET /healthz/deep got %d, want 503", code)
			}
		}
	}
	if n := app.errs.total(now); n != 0 {
		t.Fatalf("counted %d server errors from the health addresses, want 0", n)
	}
	up.Store(true)
	now = now.Add(deepReuse)
	if code := get("/healthz/deep"); code != http.StatusOK {
		t.Fatalf("database back: GET /healthz/deep got %d, want 200", code)
	}
}
func TestReadyzNamesTheStartStep(t *testing.T) {
	t.Parallel()
	s, _ := New(&github.Client{}, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	s.DatabaseReady = func() bool { return false }
	s.SetStartWaiting(func() string { return "reading saved settings (40 s so far)" })
	rec := httptest.NewRecorder()
	s.readyz(rec, httptest.NewRequest("GET", "/readyz", nil))
	body := rec.Body.String()
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(body, "not ready: reading saved settings (40 s so far)") || !strings.Contains(body, "DATABASE_URL") {
		t.Fatalf("got %d %q", rec.Code, body)
	}
	s.SetStartWaiting(func() string { return "" })
	rec = httptest.NewRecorder()
	s.readyz(rec, httptest.NewRequest("GET", "/readyz", nil))
	if !strings.Contains(rec.Body.String(), "waiting for the database") {
		t.Fatalf("got %q", rec.Body.String())
	}
}

// A background job that stopped finishing makes /healthz/deep say which one
// and what to check, logs one Error line while it lasts, and never fails
// /healthz or /readyz, so a host doesn't restart the server for it.
func TestHealthzDeepLateJob(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	s := deepServer(&now, time.Minute, true)
	var logs strings.Builder
	s.Log = slog.New(slog.NewTextHandler(&logs, nil))
	var late []jobwatch.Late
	SetLateJobs(s, func(context.Context, time.Time) []jobwatch.Late { return late })
	if code, _ := getDeep(s); code != 200 {
		t.Fatalf("nothing late: got %d", code)
	}
	late = []jobwatch.Late{{Name: "token report", Quiet: 22 * 24 * time.Hour}}
	now = now.Add(deepReuse)
	code, body := getDeep(s)
	want := `background job not finished: "token report" (22 days). Check the server log for its errors, then that the server has been running and the database is reachable`
	if code != 503 || body != want {
		t.Fatalf("got %d %q, want 503 %q", code, body, want)
	}
	now = now.Add(deepReuse)
	getDeep(s)
	if n := strings.Count(logs.String(), "level=ERROR"); n != 1 || !strings.Contains(logs.String(), `job="token report"`) {
		t.Fatalf("want one Error line naming the job, got %d: %s", n, logs.String())
	}
	// It finishes, then is late again: logged again.
	late = nil
	now = now.Add(deepReuse)
	if code, _ := getDeep(s); code != 200 {
		t.Fatalf("recovered: got %d", code)
	}
	late = []jobwatch.Late{{Name: "a", Quiet: time.Hour}, {Name: "b", Quiet: 3 * time.Hour}, {Name: "c", Quiet: 40 * time.Minute}, {Name: "d", Quiet: time.Hour}}
	now = now.Add(deepReuse)
	if _, body := getDeep(s); body != `background job not finished: "a" (60 minutes), "b" (3 hours), "c" (40 minutes), 1 more. Check the server log for its errors, then that the server has been running and the database is reachable` {
		t.Fatalf("several: %q", body)
	}
	if n := strings.Count(logs.String(), "level=ERROR"); n != 5 {
		t.Fatalf("want 5 Error lines in all, got %d", n)
	}
	// The host's own probes never look at it.
	w := httptest.NewRecorder()
	s.readyz(w, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if w.Code != 200 {
		t.Errorf("/readyz failed for a late job: %d", w.Code)
	}
}

// /healthz/app says whether the app is up, and nothing else (#1567): an hour
// without webhooks, a late job and a burst of server errors fail
// /healthz/deep, never this one.
func TestHealthzAppLooksOnlyAtTheDatabase(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	for name, set := range map[string]func(s *Server){
		"an hour without webhooks": func(*Server) {},
		"a late job": func(s *Server) {
			s.noteWebhook()
			SetLateJobs(s, func(context.Context, time.Time) []jobwatch.Late {
				return []jobwatch.Late{{Name: "token report", Quiet: 40 * time.Hour}}
			})
		},
		"a burst of server errors": func(s *Server) {
			s.noteWebhook()
			for range errSpike {
				s.errs.add(now)
			}
		},
	} {
		s := deepServer(&now, time.Hour, true)
		s.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
		s.DatabasePing = func(context.Context) error { return nil }
		set(s)
		if code, body := getDeep(s); code != http.StatusServiceUnavailable {
			t.Errorf("%s: /healthz/deep got %d %q, want 503", name, code, body)
		}
		if code, body := getApp(s); code != http.StatusOK || !strings.HasPrefix(body, "ok ") {
			t.Errorf("%s: /healthz/app got %d %q, want 200", name, code, body)
		}
	}
}

// A database that is lost after the start fails /healthz/app, though /ready
// keeps the start's answer, and it passes again once the database is back.
// The line shows nothing of the error; one answer is reused for deepReuse.
func TestHealthzAppDatabase(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	s := &Server{Now: func() time.Time { return now }, DatabaseReady: func() bool { return true }}
	var lost error
	pings := 0
	s.DatabasePing = func(context.Context) error { pings++; return lost }
	want := func(step string, code int, says string, asked int) {
		t.Helper()
		got, body := getApp(s)
		if got != code || !strings.HasPrefix(body, says) || pings != asked {
			t.Errorf("%s: got %d %q after %d pings, want %d %q after %d", step, got, body, pings, code, says, asked)
		}
	}
	want("up", http.StatusOK, "ok ", 1)
	lost = errors.New("dial tcp 10.0.0.5:5432: connection refused, password=hunter2")
	want("lost, the last answer still in use", http.StatusOK, "ok ", 1)
	now = now.Add(deepReuse)
	want("lost", http.StatusServiceUnavailable, databaseLost, 2)
	if _, body := getApp(s); body != databaseLost {
		t.Errorf("said %q, want only %q", body, databaseLost)
	}
	lost = nil
	now = now.Add(deepReuse)
	want("back", http.StatusOK, "ok ", 3)
}

// Without a database /healthz/app answers 200, as /ready does; and while a
// database that can't be pinged isn't reached yet, 503.
func TestHealthzAppWithoutADatabase(t *testing.T) {
	t.Parallel()

	s := &Server{Now: time.Now}
	if code, body := getApp(s); code != http.StatusOK {
		t.Errorf("no database: got %d %q, want 200", code, body)
	}
	s = &Server{Now: time.Now, DatabaseReady: func() bool { return false }}
	if code, body := getApp(s); code != http.StatusServiceUnavailable {
		t.Errorf("not reached yet: got %d %q, want 503", code, body)
	}
}

// /healthz/app needs no sign-in, and its 503s aren't counted as server
// errors, or they would keep /healthz/deep failing after the database is
// back.
func TestHealthzAppRoute(t *testing.T) {
	t.Parallel()

	app, err := New(&github.Client{BaseURL: "http://127.0.0.1:0"}, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	app.Now = func() time.Time { return now }
	app.UIToken = "s3cret"
	var up atomic.Bool
	app.DatabasePing = func(context.Context) error {
		if up.Load() {
			return nil
		}
		return errors.New("down")
	}
	h := app.Handler()
	get := func() int {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/healthz/app", nil))
		return w.Code
	}
	for range errSpike + 5 {
		if code := get(); code != http.StatusServiceUnavailable {
			t.Fatalf("database down: got %d, want 503", code)
		}
	}
	if n := app.errs.total(now); n != 0 {
		t.Errorf("counted %d server errors, want 0", n)
	}
	up.Store(true)
	now = now.Add(deepReuse)
	if code := get(); code != http.StatusOK {
		t.Errorf("database back: got %d, want 200 without a sign-in", code)
	}
}

func getApp(s *Server) (int, string) {
	w := httptest.NewRecorder()
	s.healthzApp(w, httptest.NewRequest(http.MethodGet, "/healthz/app", nil))
	return w.Code, strings.TrimSpace(w.Body.String())
}

// deliveryServer is a deepServer whose last webhook was ago before now and
// whose newest deliveries are list (err: GitHub can't be asked); asked counts
// the questions.
func deliveryServer(now *time.Time, ago time.Duration, list []ghapp.Delivery, err error, asked *int) *Server {
	s := deepServer(now, ago, true)
	s.health.deliveries = func(context.Context) ([]ghapp.Delivery, error) {
		*asked++
		return list, err
	}
	return s
}

// After 30 quiet minutes GitHub is asked for the newest delivery: the server
// is unhealthy only when that one failed or never arrived, or GitHub can't
// be asked.
func TestHealthzDeepAsksGitHubForTheNewestDelivery(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 12, 28, 3, 0, 0, 0, time.UTC)
	old := ghapp.Delivery{GUID: "a", DeliveredAt: start.Add(-2 * time.Hour), StatusCode: 202}
	for _, tc := range []struct {
		name string
		list []ghapp.Delivery
		err  error
		want int
	}{
		{name: "quiet team", list: []ghapp.Delivery{old}, want: 200},
		{name: "no delivery at all", want: 200},
		{name: "newest failed", list: []ghapp.Delivery{{GUID: "b", DeliveredAt: start.Add(-5 * time.Minute), StatusCode: 500}, old}, want: 503},
		{name: "newest never arrived", list: []ghapp.Delivery{{GUID: "b", DeliveredAt: start.Add(-5 * time.Minute), StatusCode: 202}, old}, want: 503},
		{name: "GitHub can't be asked", err: errors.New("boom"), want: 503},
	} {
		now := start
		asked := 0
		s := deliveryServer(&now, 45*time.Minute, tc.list, tc.err, &asked)
		if code, body := getDeep(s); code != tc.want {
			t.Errorf("%s: got %d %q, want %d", tc.name, code, body, tc.want)
		}
		if asked != 1 {
			t.Errorf("%s: asked GitHub %d times, want 1", tc.name, asked)
		}
	}
	// A recent webhook never asks.
	now := start
	asked := 0
	s := deliveryServer(&now, time.Minute, nil, nil, &asked)
	if code, _ := getDeep(s); code != 200 || asked != 0 {
		t.Errorf("recent webhook: got %d after %d questions, want 200 after 0", code, asked)
	}
	// With no GitHub App at all, it is unhealthy as before.
	now = start
	s = deepServer(&now, 45*time.Minute, true)
	if code, _ := getDeep(s); code != 503 {
		t.Errorf("no App: got %d, want 503", code)
	}
}

// GitHub is asked at most once every deliveryAsk while no webhook comes.
func TestHealthzDeepAsksGitHubRarely(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 28, 3, 0, 0, 0, time.UTC)
	asked := 0
	s := deliveryServer(&now, 45*time.Minute, nil, nil, &asked)
	for i := 0; i < 20; i++ { // 20 answers, 15 seconds apart: 5 minutes
		getDeep(s)
		now = now.Add(deepReuse)
	}
	if asked != 1 {
		t.Fatalf("asked %d times in 5 minutes, want 1", asked)
	}
	now = now.Add(deliveryAsk)
	getDeep(s)
	if asked != 2 {
		t.Errorf("asked %d times after 10 more minutes, want 2", asked)
	}
}

// The log has one warning with the reason when the address starts to fail
// and one line when it is well again, not one per request.
func TestHealthzDeepLogsWhenItChanges(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	now := time.Date(2026, 12, 28, 3, 0, 0, 0, time.UTC)
	asked := 0
	s := deliveryServer(&now, 45*time.Minute, nil, errors.New("down"), &asked)
	s.Log = slog.New(slog.NewTextHandler(&buf, nil))
	for i := 0; i < 3; i++ {
		getDeep(s)
		now = now.Add(deepReuse)
	}
	if n := strings.Count(buf.String(), "started to fail"); n != 1 || !strings.Contains(buf.String(), "no webhook for 45 minutes") || !strings.Contains(buf.String(), "level=WARN") {
		t.Fatalf("want one warning saying why, got %d:\n%s", n, buf.String())
	}
	s.noteWebhook()
	for i := 0; i < 3; i++ {
		getDeep(s)
		now = now.Add(deepReuse)
	}
	if n := strings.Count(buf.String(), "well again"); n != 1 {
		t.Fatalf("want one line when well again, got %d:\n%s", n, buf.String())
	}
}
