package slowpage

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// slowClock is a fake clock a handler moves forward to take "time".
type slowClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *slowClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *slowClock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// slowServer answers GET /r/{owner}/{name}/page by taking the time the
// query's "ms" says on the fake clock, and logs into the returned buffer.
func slowServer(t *testing.T) (http.Handler, *slowClock, *bytes.Buffer) {
	t.Helper()
	clock := &slowClock{t: time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)}
	buf := &bytes.Buffer{}
	took := func(w http.ResponseWriter, r *http.Request) {
		var ms int
		for _, c := range r.URL.Query().Get("ms") {
			ms = ms*10 + int(c-'0')
		}
		clock.add(time.Duration(ms) * time.Millisecond)
		_, _ = w.Write([]byte("hello"))
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /r/{owner}/{name}/page", took)
	mux.HandleFunc("GET /r/{owner}/{name}/changes", took)
	mux.HandleFunc("/mcp", took)
	mux.HandleFunc("GET /api/v1/work/wait", took)
	return Handler(mux, clock.now, slog.New(slog.NewTextHandler(buf, nil))), clock, buf
}

func getSlow(h http.Handler, target string) {
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", target, nil))
}

func TestHandlerLogsOnlyFromOneSecond(t *testing.T) {
	t.Parallel()
	h, _, buf := slowServer(t)
	getSlow(h, "/r/acme/app/page?ms=900")
	if buf.Len() != 0 {
		t.Fatalf("0.9 s logged: %s", buf)
	}
	getSlow(h, "/r/acme/app/page?ms=1200")
	out := buf.String()
	if strings.Count(out, "\n") != 1 || !strings.Contains(out, "ms=1200") || !strings.Contains(out, "bytes=5") || !strings.Contains(out, "status=200") {
		t.Fatalf("1.2 s should log one line with ms, bytes and status: %q", out)
	}
}

func TestHandlerLogsPatternNeverAddress(t *testing.T) {
	t.Parallel()
	h, _, buf := slowServer(t)
	getSlow(h, "/r/secretowner/secretrepo/page?ms=1500&token=abc123")
	out := buf.String()
	if !strings.Contains(out, "route=\"GET /r/{owner}/{name}/page\"") {
		t.Fatalf("the line should name the route's pattern: %q", out)
	}
	for _, leak := range []string{"secretowner", "secretrepo", "abc123", "token"} {
		if strings.Contains(out, leak) {
			t.Fatalf("the line has %q from the address: %q", leak, out)
		}
	}
}

func TestHandlerOneLinePerRouteAMinute(t *testing.T) {
	t.Parallel()
	h, clock, buf := slowServer(t)
	for range 100 {
		getSlow(h, "/r/acme/app/page?ms=1100")
	}
	// 100 answers of 1.1 s take 110 s on the fake clock: the first line
	// came at once and one more after the first minute.
	if n := strings.Count(buf.String(), "\n"); n != 2 {
		t.Fatalf("100 slow answers made %d lines, want 2 (one a minute): %s", n, buf)
	}
	buf.Reset()
	for range 30 {
		getSlow(h, "/r/acme/app/page?ms=1100")
	}
	if n := strings.Count(buf.String(), "\n"); n != 1 {
		t.Fatalf("30 slow answers in under a minute made %d lines, want 1: %s", n, buf)
	}
	buf.Reset()
	clock.add(slowEvery)
	getSlow(h, "/r/acme/app/page?ms=1100")
	if !strings.Contains(buf.String(), "slow_answers=") || strings.Contains(buf.String(), "slow_answers=1 ") {
		t.Fatalf("the next line should say how many answers it stands for: %s", buf)
	}
}

func TestHandlerLeavesOutStreamsAndWaits(t *testing.T) {
	t.Parallel()
	h, _, buf := slowServer(t)
	for _, target := range []string{"/r/acme/app/changes?ms=60000", "/mcp?ms=60000", "/api/v1/work/wait?ms=60000"} {
		getSlow(h, target)
	}
	if buf.Len() != 0 {
		t.Fatalf("a stream, the connector or the worker's wait logged: %s", buf)
	}
}

func TestSlowLogIsBounded(t *testing.T) {
	t.Parallel()
	var l slowLog
	now := time.Now()
	for i := range slowRoutes + 100 {
		l.note("GET /r"+strings.Repeat("x", i), slowPage, now)
	}
	if len(l.routes) > slowRoutes {
		t.Fatalf("%d routes kept, cap is %d", len(l.routes), slowRoutes)
	}
}

func TestSlowLogOneLineForAMinuteOfAnswers(t *testing.T) {
	t.Parallel()
	var l slowLog
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	lines := 0
	for i := range 100 {
		if _, _, write := l.note("GET /x", time.Duration(1000+i)*time.Millisecond, now.Add(time.Duration(i)*500*time.Millisecond)); write {
			lines++
		}
	}
	if lines != 1 {
		t.Fatalf("100 slow answers in under a minute made %d lines, want 1", lines)
	}
	count, slowest, write := l.note("GET /x", slowPage, now.Add(slowEvery))
	if !write || count != 100 || slowest != 1099*time.Millisecond {
		t.Fatalf("next line = %d answers, slowest %v, write %v; want 100, 1.099s, true", count, slowest, write)
	}
}

type deadlineWriter struct {
	http.ResponseWriter
	set bool
}

func (w *deadlineWriter) SetReadDeadline(time.Time) error { w.set = true; return nil }

// A handler must still reach the connection's read deadline through the
// wrapper: the webhook cuts off slow senders that way.
func TestHandlerKeepsReadDeadlineReachable(t *testing.T) {
	t.Parallel()
	var err error
	mux := http.NewServeMux()
	mux.HandleFunc("GET /x", func(w http.ResponseWriter, r *http.Request) {
		err = http.NewResponseController(w).SetReadDeadline(time.Now())
	})
	dw := &deadlineWriter{ResponseWriter: httptest.NewRecorder()}
	Handler(mux, time.Now, nil).ServeHTTP(dw, httptest.NewRequest("GET", "/x", nil))
	if err != nil || !dw.set {
		t.Fatalf("read deadline not reachable through the wrapper: err=%v set=%v", err, dw.set)
	}
}
