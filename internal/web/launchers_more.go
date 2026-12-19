package web

import (
	"net/http"
	"strings"
)

// launcherMorePart is GET /r/{owner}/{name}/agents/launcher-more with
// ?launcher=<id>: the Remove of one connection, which its row's More fold
// asks for when it is opened (#61), so the Team page's first load doesn't
// carry one per row. Only a repository admin gets it; anyone else, or a
// row that is gone, gets nothing. Without htmx it goes to the Team page.
func (s *Server) launcherMorePart(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	if !isHX(r) {
		http.Redirect(w, r, teamPath(repo)+"#how-agents-start", http.StatusSeeOther)
		return
	}
	id := strings.TrimSpace(r.URL.Query().Get("launcher"))
	sl, found := s.agentSlotData(r, repo, func(a agentRow) bool { return a.IsLauncher && a.Name == id })
	if !found || !sl.Row.CanAdmin {
		w.WriteHeader(http.StatusOK)
		return
	}
	s.renderHX(w, r, "agents", "launcherremove", sl.Row)
}
