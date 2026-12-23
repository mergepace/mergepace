package web

import (
	"net/http"
	"strings"
	"sync"
	"time"
)

// Slow pages (#404): every page should show something within 1 to 2
// seconds, and this is how a server says when one didn't. An answer that
// takes slowPage or more is logged with its route's pattern (never the
// address, so no repository, person or query is in the line), the
// milliseconds, the bytes and the status. A route logs at most one line a
// slowEvery: the line says how many slow answers it stands for.

const (
	slowPage  = time.Second
	slowEvery = time.Minute
	// slowRoutes caps the routes remembered. Patterns are few, so this is
	// only a bound; past it, a route with no entry yet is not logged.
	slowRoutes = 512
)

// slowLog remembers, per route pattern, when its last line was written and
// the slow answers since. The zero value is ready.
type slowLog struct {
	mu     sync.Mutex
	routes map[string]*slowRoute
}

type slowRoute struct {
	last    time.Time     // when the route's last line was written
	count   int           // slow answers since then, this one included
	slowest time.Duration // the slowest of them
}

// note counts one slow answer. It returns how many answers the line stands
// for and the slowest of them, and whether to write a line now.
func (l *slowLog) note(route string, took time.Duration, now time.Time) (count int, slowest time.Duration, write bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	e := l.routes[route]
	if e == nil {
		if len(l.routes) >= slowRoutes {
			return 0, 0, false
		}
		if l.routes == nil {
			l.routes = map[string]*slowRoute{}
		}
		e = &slowRoute{}
		l.routes[route] = e
	}
	e.count++
	e.slowest = max(e.slowest, took)
	if !e.last.IsZero() && now.Sub(e.last) < slowEvery {
		return 0, 0, false
	}
	count, slowest = e.count, e.slowest
	e.last, e.count, e.slowest = now, 0, 0
	return count, slowest, true
}

// slowExempt reports whether a route answers slowly by design: the live
// stream, the connector and the worker's long wait.
func slowExempt(route string) bool {
	path := route[strings.LastIndexByte(route, ' ')+1:] // the pattern may have no method
	return path == "/mcp" || path == "/api/v1/work/wait" || strings.HasSuffix(path, "/changes")
}

// timePages logs the answers that take slowPage or more. Put it directly
// around the mux, so r.Pattern is set when the answer ends.
func (s *Server) timePages(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := s.Now()
		sw := &sizeWriter{statusWriter: statusWriter{ResponseWriter: w}}
		next.ServeHTTP(sw, r)
		took := s.Now().Sub(start)
		if took < slowPage || r.Pattern == "" || slowExempt(r.Pattern) {
			return
		}
		count, slowest, write := s.slow.note(r.Pattern, took, s.Now())
		if !write || s.Log == nil {
			return
		}
		s.Log.Warn("slow page", "route", r.Pattern, "ms", took.Milliseconds(),
			"bytes", sw.bytes, "status", cmpStatus(sw.status), "slow_answers", count, "slowest_ms", slowest.Milliseconds())
	})
}

// sizeWriter also counts the bytes written.
type sizeWriter struct {
	statusWriter
	bytes int
}

func (w *sizeWriter) Write(b []byte) (int, error) {
	n, err := w.statusWriter.Write(b)
	w.bytes += n
	return n, err
}

func cmpStatus(code int) int {
	if code == 0 {
		return http.StatusOK
	}
	return code
}
