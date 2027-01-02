package web

import (
	"cmp"
	"errors"
	"fmt"
	"net/http"
	"runtime/debug"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/reqid"
)

// Server errors and panics (#1478, part 2 of #989): each server copy
// counts its 5xx answers and the panics it recovered over the last
// errWindow, so /healthz/deep answers 503 when they spike and the outside
// uptime checker alerts on errors as well as on downtime. /healthz and
// /readyz don't look at them, so a host's probes never fail on a spike.

const (
	// errWindow is how far back server errors are counted.
	errWindow = 5 * time.Minute
	// errSpike is how many server errors in errWindow make /healthz/deep
	// fail.
	errSpike = 20
	// errBuckets is the ring's size: one bucket per second of errWindow.
	errBuckets = int(errWindow / time.Second)
)

// errCount counts server errors in a ring of per-second buckets over
// errWindow: fixed memory, however many errors come.
type errCount struct {
	mu      sync.Mutex
	buckets [errBuckets]errBucket
}

// errBucket is one second's count; sec is the Unix second it counts for.
type errBucket struct {
	sec int64
	n   int
}

// add counts one server error at now.
func (c *errCount) add(now time.Time) {
	sec := now.Unix()
	c.mu.Lock()
	defer c.mu.Unlock()
	b := &c.buckets[bucketOf(sec)]
	if b.sec != sec {
		b.sec, b.n = sec, 0
	}
	b.n++
}

// total is how many server errors were counted in the errWindow up to
// now (the current second included).
func (c *errCount) total(now time.Time) int {
	sec := now.Unix()
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, b := range c.buckets {
		if age := sec - b.sec; age >= 0 && age < int64(errBuckets) {
			n += b.n
		}
	}
	return n
}

func bucketOf(sec int64) int {
	i := int(sec % int64(errBuckets))
	if i < 0 {
		i += errBuckets
	}
	return i
}

// errSpikeProblem is /healthz/deep's line when server errors spike, or ""
// below errSpike. It gives only the count: no paths, repositories or
// error text.
func (s *Server) errSpikeProblem(now time.Time) string {
	n := s.errs.total(now)
	if n < errSpike {
		return ""
	}
	return fmt.Sprintf("%d server errors in the last %d minutes: see the server log", n, int(errWindow/time.Minute))
}

// panicText is the answer to a request whose handler panicked. It names
// Report a problem when r's page has that link (a support address, or
// reports on for a signed-in person).
func (s *Server) panicText(r *http.Request) string {
	if s.reportURL(r) != "" {
		return "Something went wrong on our side. Try again; if it keeps happening, use Report a problem."
	}
	return "Something went wrong on our side. Try again."
}

// countErrors counts and logs, once each, the 5xx answers and the panics
// of next's handlers. The 503s the health addresses answer themselves
// aren't counted or logged (healthPath), nor the profiling addresses'
// answers (pprofPath); their panics are. A panic is
// recovered and answered 500 with panicText (unless the answer had
// already started). The log line has the request's method and route
// pattern only, never its path, query string or headers, and for a panic
// the panic value's type and the stack, never the value itself: it can
// carry outside text.
func (s *Server) countErrors(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Every line logged with r.Context() carries the request's ID, and
		// the answer shows it, so a person can quote it in a report.
		id := reqid.ForRequest(r)
		r = r.WithContext(reqid.With(r.Context(), id))
		w.Header().Set(reqid.Header, id)
		ctx := r.Context()
		rec := &statusWriter{ResponseWriter: w}
		defer func() {
			v := recover()
			if v == nil {
				if rec.status >= 500 && !healthPath(r) && !pprofPath(r) {
					s.errs.add(s.Now())
					s.Log.WarnContext(ctx, "server error", "status", rec.status, "method", r.Method, "route", routeOf(r))
				}
				return
			}
			if err, ok := v.(error); ok && errors.Is(err, http.ErrAbortHandler) {
				panic(v) // the handler meant to cut the answer short
			}
			s.errs.add(s.Now())
			s.Log.ErrorContext(ctx, "panic in a handler", "method", r.Method, "route", routeOf(r), "panic", fmt.Sprintf("%T", v), "stack", string(debug.Stack()))
			if rec.status == 0 {
				h := rec.Header()
				for _, k := range []string{"Content-Encoding", "Content-Length", "Content-Disposition", "ETag", "Last-Modified"} {
					h.Del(k)
				}
				http.Error(rec.ResponseWriter, s.panicText(r), http.StatusInternalServerError)
			}
		}()
		next.ServeHTTP(rec, r)
	})
}

// healthPath says whether r is for one of the health addresses. Their
// 503s say the database is down or errors spiked: a host's probes repeat
// them every few seconds, and counting them would keep /healthz/deep
// failing for errWindow after the database is back.
func healthPath(r *http.Request) bool {
	switch r.URL.Path {
	case "/healthz", "/readyz", "/healthz/deep", "/healthz/app", "/health", "/ready":
		return true
	}
	return false
}

// routeOf is the route pattern the request matched (e.g. "GET
// /r/{owner}/{name}"), never its path: the pattern names no repository.
func routeOf(r *http.Request) string {
	return cmp.Or(r.Pattern, "no route")
}

// statusWriter keeps the status of the answer written through it.
type statusWriter struct {
	http.ResponseWriter
	status int // 0 until the answer starts
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status == 0 && code >= 200 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

// Flush passes a flush on, for answers streamed in parts.
func (w *statusWriter) Flush() {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap lets http.ResponseController reach the writer underneath.
func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
