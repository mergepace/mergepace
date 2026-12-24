package web

import (
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/clienterr"
)

// clientError is POST /client-error: app.js reports an uncaught error or a
// refused script, once per page view. The checks and the bounds are in
// internal/clienterr; this holds only the route. The person is signed in
// (s.ui) and the post is from this site (sameOrigin, inside s.ui). Only the
// script's name, the line, the type and the page's route pattern are logged
// (as an error, so a repeat opens an issue, docs/server-problems.md); the
// answer is always 204 so a page never learns more.
func (s *Server) clientError(mux *http.ServeMux) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		defer w.WriteHeader(http.StatusNoContent)
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, clienterr.MaxBody))
		if err != nil {
			return
		}
		rep, err := clienterr.Parse(body, func(name string) bool {
			_, ok := embeddedStatic().hashes[name]
			return ok && strings.HasSuffix(name, ".js")
		})
		if err != nil {
			return
		}
		if !s.clientErrs.Allow(s.clientErrPerson(r), s.Now()) {
			return
		}
		s.Log.Error(clienterr.Message, "script", rep.Script, "line", rep.Line, "type", rep.Type, "route", pagePattern(mux, r))
	}
}

// clientErrPerson is who the limit counts a report for: the signed-in
// person, otherwise everyone behind the web password together.
func (s *Server) clientErrPerson(r *http.Request) string {
	if s.Auth != nil {
		if u := s.Auth.Current(r); u != nil {
			return "u:" + u.Login + ":" + strconv.FormatInt(u.ID, 10)
		}
	}
	return "shared"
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
