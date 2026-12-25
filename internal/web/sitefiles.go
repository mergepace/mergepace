package web

import (
	"fmt"
	"net/http"
	"strings"
	"time"
)

// The files browsers and crawlers ask for by name. All are public (no
// sign-in) and the same for everyone.

const robotsTxt = `User-agent: *
Allow: /login
Allow: /docs
Allow: /static/
Disallow: /
`

// securityContact is where to report a problem privately (SECURITY.md).
const securityContact = "https://github.com/mergepace/mergepace/security/advisories/new"

// securityTxtLife is how long security.txt's Expires date is ahead; it is
// worked out on each request, so it never runs out while the server runs.
const securityTxtLife = 180 * 24 * time.Hour

// permissionsPolicy turns the browser features Mergepace's pages never use off.
const permissionsPolicy = "accelerometer=(), camera=(), geolocation=(), gyroscope=(), magnetometer=(), microphone=(), payment=(), usb=()"

func (s *Server) siteFileRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /favicon.ico", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/static/favicon.svg", http.StatusFound)
	})
	mux.HandleFunc("GET /robots.txt", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		fmt.Fprint(w, robotsTxt)
	})
	mux.HandleFunc("GET /.well-known/security.txt", func(w http.ResponseWriter, r *http.Request) {
		now := s.now()
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		fmt.Fprintf(w, "Contact: %s\nExpires: %s\nPreferred-Languages: en\n", securityContact, now.UTC().Add(securityTxtLife).Format(time.RFC3339))
	})
}

// formRedirectsAway is true for the pages whose form is answered with a
// redirect to another origin: the connector's consent page (the client's
// callback), the CLI sign-in page (127.0.0.1 and the CLI's port) and Connect a
// group (the code host, which asks the person to allow it).
// Browsers check form-action on that redirect too, so these pages leave
// it off; every other page has form-action 'self'.
func formRedirectsAway(path string) bool {
	return path == "/oauth/authorize" || path == "/cli/login" || strings.HasPrefix(path, "/connect/host/")
}
