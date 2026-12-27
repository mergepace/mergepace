package web

import (
	"net/http"
	"strings"
)

// The old Rules page is gone (#1487): Merging, Knowledge, Work and Agents
// hold what it showed. A page of it that was still open in a browser may
// still call its addresses; each one sends the browser to where its part is
// now, and saves nothing.

// oldRulesRoutes are the addresses only the old Rules page called.
func oldRulesRoutes(s *Server, mux *http.ServeMux) {
	for _, a := range []string{
		"GET /r/{owner}/{name}/rules",
		"GET /r/{owner}/{name}/rules/fold",
		"GET /r/{owner}/{name}/rules/more",
		"GET /r/{owner}/{name}/rules/pickers/folders",
		"GET /r/{owner}/{name}/rules/pickers/labels",
		"POST /r/{owner}/{name}/rules/agents",
		"GET /r/{owner}/{name}/" + errorsQuestionPost,
		"POST /r/{owner}/{name}/" + errorsQuestionPost,
		"POST /r/{owner}/{name}/rules/ci-statuses",
	} {
		mux.Handle(a, s.ui(rulesGone(s)))
	}
}

// rulesGone answers an address of the old Rules page: the browser goes to the
// part's page, and nothing is saved.
func rulesGone(s *Server) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		repo, ok := s.pathRepo(w, r)
		if !ok {
			return
		}
		movedOn(w, r, oldRulesTo(r, repo))
	}
}

// oldRulesTo is where a call of the old Rules page at r leads now: the page
// its part is on.
func oldRulesTo(r *http.Request, repo string) string {
	if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/rules") {
		return rulesMoved(r, repo)
	}
	switch {
	case strings.HasSuffix(r.URL.Path, "/rules/agents"):
		return mergingAt(repo, "z_det")
	case strings.HasSuffix(r.URL.Path, "/rules/ci-statuses"):
		return mergingAt(repo, "z_ts")
	case strings.HasSuffix(r.URL.Path, "/"+errorsQuestionPost):
		return repoPath(repo) + "/tasks?open=errors"
	}
	return mergingPath(repo)
}

// fromOldRules reports whether r was sent by a page of the old Rules page,
// which asked for its body (rulesBodyID) in answer.
func fromOldRules(r *http.Request) bool {
	return r.Header.Get("HX-Request") == "true" && r.Header.Get("HX-Target") == rulesBodyID
}

// movedOn sends the browser to to: with script, the whole page goes there
// (a swap of part of the old page would leave it half drawn); without, a
// redirect. Nothing is saved.
func movedOn(w http.ResponseWriter, r *http.Request, to string) {
	if r.Header.Get("HX-Request") == "true" {
		w.Header().Set("HX-Redirect", to)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
}
