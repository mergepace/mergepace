// Package offsite lets a press that leads to another site (the code host's or a
// company's sign-in) go there. htmx sends a boosted form or link itself, in
// the background, and would follow a redirect the same way; the browser
// blocks that for another site (Content-Security-Policy, CORS), and the
// press does nothing. So a redirect of an htmx request to another site is
// answered with HX-Redirect: the browser opens the address itself, as it
// does without script. Redirects within this site stay as they are.
package offsite

import (
	"net/http"
	"net/url"
)

// Handler wraps next.
func Handler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("HX-Request") != "true" {
			next.ServeHTTP(w, r)
			return
		}
		next.ServeHTTP(&writer{ResponseWriter: w, host: r.Host}, r)
	})
}

type writer struct {
	http.ResponseWriter
	host string
	// left: the answer became HX-Redirect; the redirect's own body is dropped.
	left bool
}

// Unwrap lets http.ResponseController reach the real writer.
func (w *writer) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *writer) WriteHeader(code int) {
	// 307 and 308 repeat the form elsewhere, which a visit can't.
	if code == http.StatusFound || code == http.StatusSeeOther {
		h := w.Header()
		if to := h.Get("Location"); away(to, w.host) {
			h.Del("Location")
			h.Del("Content-Length")
			h.Set("HX-Redirect", to)
			w.left = true
			code = http.StatusOK
		}
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *writer) Write(p []byte) (int, error) {
	if w.left {
		return len(p), nil
	}
	return w.ResponseWriter.Write(p)
}

// away says address to is on another host than host.
func away(to, host string) bool {
	u, err := url.Parse(to)
	return err == nil && u.Host != "" && u.Host != host
}
