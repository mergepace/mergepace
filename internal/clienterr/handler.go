package clienterr

import (
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Deps is what Handler needs from the server, so this package holds no
// server type. Log and Now are read on each report, so a server can set them
// after it is built.
type Deps struct {
	Mux    *http.ServeMux               // finds the route pattern of the page a report came from
	Known  func(script string) bool     // is this one of our own served scripts
	Person func(r *http.Request) string // who the limit counts a report for
	Now    func() time.Time
	Log    func() *slog.Logger
}

// Handler is POST /client-error: app.js reports an uncaught error or a
// refused script, once per page view. The caller puts it behind sign-in and
// the same-origin check. Only the script's name, the line, the type and the
// page's route pattern are logged (as an error, so a repeat opens an issue,
// docs/server-problems.md); the answer is always 204 so a page never learns
// more. The counters live in the returned handler, one set for each server.
func Handler(d Deps) http.HandlerFunc {
	var limits Limits
	return func(w http.ResponseWriter, r *http.Request) {
		defer w.WriteHeader(http.StatusNoContent)
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, MaxBody))
		if err != nil {
			return
		}
		rep, err := Parse(body, d.Known)
		if err != nil {
			return
		}
		if !limits.Allow(d.Person(r), d.Now()) {
			return
		}
		d.Log().Error(Message, "script", rep.Script, "line", rep.Line, "type", rep.Type, "route", pagePattern(d.Mux, r))
	}
}

// pagePattern is the route pattern of the page the report came from (the
// Referer's path, if it is this site's own), never the address itself, so
// no repository name or number is kept. "unknown" when there is none.
func pagePattern(mux *http.ServeMux, r *http.Request) string {
	u, err := url.Parse(r.Referer())
	if err != nil || u.Host != r.Host || !strings.HasPrefix(u.Path, "/") {
		return "unknown"
	}
	_, pattern := mux.Handler(&http.Request{Method: http.MethodGet, URL: &url.URL{Path: u.Path}, Host: r.Host})
	if pattern == "" {
		return "unknown"
	}
	return pattern
}
