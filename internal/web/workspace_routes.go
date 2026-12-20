package web

import (
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Workspaces' addresses (docs/design/workspace/README.md, "Routes", build
// step 1; #231): a workspace's pages are under /w/{slug}, and every old
// address under /o/{owner} redirects to its page there.

// workspaceTabPath is the part of a workspace's (or its project's) address
// that shows tab: the tabs keep their names inside, and two of them have
// new addresses (How much is Team; Linked is the workspace's settings).
func workspaceTabPath(tab string) string {
	switch tab {
	case orgTabHowMuch:
		return "team"
	case orgTabLinked:
		return "settings"
	}
	return tab
}

// oldOrgTails maps the end of an old organization address (what follows
// /o/{owner} or /o/{owner}/p/{project}) to the workspace address's.
// Anything not listed keeps its end.
var oldOrgTails = map[string]string{
	"/how-much": "/team",
	"/linked":   "/settings",
	// The projects design's first address for the settings: it showed
	// Rules, and still does.
	"/settings": "/rules",
}

// workspaceAddressOf is the /w/ address of an old /o/ address (path as
// escaped), false when path isn't under /o/. The owner part is kept as it
// is: a workspace's slug, or a code account's login, which the workspace
// pages read as before (workspaceAddress). It reads nothing, so it tells nobody
// whether a workspace exists.
func workspaceAddressOf(path string) (string, bool) {
	rest, ok := strings.CutPrefix(path, "/o/")
	if !ok || rest == "" {
		return "", false
	}
	owner, tail, slash := strings.Cut(rest, "/")
	if owner == "" {
		return "", false
	}
	if slash {
		tail = "/" + tail
	}
	if p, ptail, isProject := strings.Cut(strings.TrimPrefix(tail, "/p/"), "/"); strings.HasPrefix(tail, "/p/") && isProject {
		// A project's page: /p/{project} and its tabs.
		ptail = "/" + ptail
		if to, ok := oldOrgTails[ptail]; ok {
			ptail = to
		}
		return "/w/" + owner + "/p/" + p + ptail, true
	}
	if to, ok := oldOrgTails[tail]; ok {
		tail = to
	}
	return "/w/" + owner + tail, true
}

// oldOrgAddress redirects an address under /o/ (an organization's page,
// before organizations were called workspaces) to the same page under /w/,
// query kept. A read is moved for good (301); a form sent to an old
// address keeps its method and body (308), so a page left open still
// saves.
func (s *Server) oldOrgAddress(w http.ResponseWriter, r *http.Request) {
	to, ok := workspaceAddressOf(r.URL.EscapedPath())
	if !ok {
		s.notFound(w, r)
		return
	}
	if r.URL.RawQuery != "" {
		to += "?" + r.URL.RawQuery
	}
	code := http.StatusPermanentRedirect
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		code = http.StatusMovedPermanently
	}
	http.Redirect(w, r, to, code)
}

// The workspaces API's address, and its old one.
const (
	workspacesAPI = "/api/v1/workspaces"
	oldOrgsAPI    = "/api/v1/orgs"
)

// orgsAPIDeprecated is when /api/v1/orgs became an old address: the
// Deprecation header's date (RFC 9745: @ and seconds since 1970).
var orgsAPIDeprecated = time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)

// deprecatedOrgsAPI is h, answering at an old /api/v1/orgs address: as
// before, with a Deprecation header and a Link to the same call under
// /api/v1/workspaces.
func deprecatedOrgsAPI(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Deprecation", "@"+strconv.FormatInt(orgsAPIDeprecated.Unix(), 10))
		if rest, ok := strings.CutPrefix(r.URL.EscapedPath(), oldOrgsAPI); ok {
			w.Header().Set("Link", "<"+workspacesAPI+rest+`>; rel="successor-version"`)
		}
		h.ServeHTTP(w, r)
	})
}
