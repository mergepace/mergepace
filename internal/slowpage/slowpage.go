// Package slowpage logs the answers that take a second or more (#404).
package slowpage

import (
	"cmp"
	"log/slog"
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
// slowEvery: the line says how many slow answers it stands for. It also
// says what this answer waited for (waits.go): the code host's calls and
// milliseconds, the database's queries and milliseconds, and the slowest
// code host call by its endpoint pattern.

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

// Handler logs the answers of next that take slowPage or more, on the clock
// now gives. Put it directly around the mux, so r.Pattern is set when the
// answer ends. Each Handler keeps its own log, so servers never share one.
func Handler(next http.Handler, now func() time.Time, log *slog.Logger) http.Handler {
	var slow slowLog
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := now()
		sw := &SizeWriter{ResponseWriter: w}
		waits := NewWaits(now)
		r = r.WithContext(With(r.Context(), waits)) // the mux sets Pattern on this copy
		next.ServeHTTP(sw, r)
		took := now().Sub(start)
		t := waits.finish(took)
		if took < slowPage || r.Pattern == "" || slowExempt(r.Pattern) {
			return
		}
		count, slowest, write := slow.note(r.Pattern, took, now())
		if !write || log == nil {
			return
		}
		log.Warn("slow page", "route", r.Pattern, "ms", took.Milliseconds(),
			"bytes", sw.bytes, "status", sw.Status(), "slow_answers", count, "slowest_ms", slowest.Milliseconds(),
			"code_host_calls", t.CodeHostCalls, "code_host_ms", t.CodeHost.Milliseconds(),
			"db_queries", t.DBQueries, "db_ms", t.DB.Milliseconds(),
			"slowest_call", t.Slowest, "slowest_call_ms", t.SlowestTook.Milliseconds())
	})
}

// SizeWriter counts the bytes written and keeps the first status. Presses
// (internal/weakspot/presses) uses it too.
type SizeWriter struct {
	http.ResponseWriter
	status int // 0 until the answer starts
	bytes  int
}

func (w *SizeWriter) WriteHeader(code int) {
	if w.status == 0 && code >= 200 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *SizeWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	n, err := w.ResponseWriter.Write(b)
	w.bytes += n
	return n, err
}

// Unwrap lets http.ResponseController reach the writer underneath (read
// deadlines, flushes), so the wrapper never hides them from a handler.
func (w *SizeWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// Flush lets streams keep flushing through the wrapper.
func (w *SizeWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Status is the answer's status, 200 when none was written.
func (w *SizeWriter) Status() int { return cmp.Or(w.status, http.StatusOK) }
