package help

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// pageOf is what a report says about the page at from: its route pattern
// (one of the server's own, so it never holds a name or a query; "" when
// none serves from) and the names in its address that a ticked box sends:
// the repository, and the pull request or task.
type pageOf struct {
	Route string
	// Repo is the repository the page is about ("owner/name"), "" for
	// none; Names are what the box sends, Repo first.
	Repo  string
	Names []string
}

// page reads the route pattern serving the page at from on h's mux, and the
// names in from that the pattern's wildcards hold.
func (h *handler) page(from string) pageOf {
	route := routeOf(h.mux, from)
	if route == "" {
		return pageOf{}
	}
	p := pageOf{Route: route}
	vals := wildcards(route, from)
	owner, name := vals["owner"], vals["name"]
	if owner == "" || name == "" {
		return p
	}
	p.Repo = owner + "/" + name
	p.Names = []string{p.Repo}
	if n, err := strconv.Atoi(vals["n"]); err == nil && n > 0 && strings.Contains(route, "/pr/{n}") {
		p.Names = append(p.Names, "pull request #"+strconv.Itoa(n))
	}
	if id := vals["id"]; id != "" && strings.Contains(route, "/task/{id}") && len(id) <= 60 {
		p.Names = append(p.Names, "task "+id)
	}
	return p
}

// routeOf is the path part of the pattern mux serves a GET of path with,
// or "" when none does, or mux would only send it elsewhere (its answer is
// then a path, which can hold names). A path with a brace is no page's.
func routeOf(mux *http.ServeMux, path string) string {
	if mux == nil || strings.ContainsAny(path, "{}") {
		return ""
	}
	_, pattern := mux.Handler(&http.Request{Method: http.MethodGet, URL: &url.URL{Path: path}, Header: http.Header{}})
	i := strings.Index(pattern, "/")
	if i < 0 {
		return ""
	}
	pattern = pattern[i:]
	// A pattern is the path itself, a prefix of it ending in "/", or holds
	// wildcards; anything else is where a redirect would go.
	if pattern != path && !strings.Contains(pattern, "{") && !(strings.HasSuffix(pattern, "/") && strings.HasPrefix(path, pattern)) {
		return ""
	}
	return pattern
}

// wildcards are the values path gives pattern's wildcards, by name.
func wildcards(pattern, path string) map[string]string {
	out := map[string]string{}
	ps := strings.Split(strings.TrimPrefix(pattern, "/"), "/")
	vs := strings.Split(strings.TrimPrefix(path, "/"), "/")
	for i, seg := range ps {
		if i >= len(vs) || !strings.HasPrefix(seg, "{") || !strings.HasSuffix(seg, "}") {
			continue
		}
		name := strings.TrimSuffix(seg[1:len(seg)-1], "...")
		if name == "$" {
			continue
		}
		v := vs[i]
		if strings.HasSuffix(seg, "...}") {
			v = strings.Join(vs[i:], "/")
		}
		out[name] = v
	}
	return out
}
