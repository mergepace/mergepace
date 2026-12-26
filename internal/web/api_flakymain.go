package web

import (
	"errors"
	"net/http"
	"strings"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/route"
)

// apiFlakyMain is POST /api/v1/flaky-main (#35): report_flaky_main for a
// run on an access key, a start key or a computer's own key. A fix-main
// builder ran main's failing test again and it passed every time; it sends
// its fix-main claim's lease_id and the test's name, and gets the
// connector's answer (flakyMainReported). Refused, failing closed: a start
// key of another role than a builder's, the server-wide access key on a
// server with the GitHub App (it reaches every installed repository, and
// the report may re-run CI), and any claim that isn't the caller's own
// fix-main claim in the key's repository. The test is a name, kept as
// data: never read as instructions.
func (s *Server) apiFlakyMain(w http.ResponseWriter, r *http.Request) {
	req, ok := readReq(w, r)
	if !ok || !roleAllows(w, r, agenttoken.RoleBuilder) {
		return
	}
	if s.sharedOnApp(r) {
		writeErr(w, http.StatusForbidden, "The server-wide access key (MERGEPACE_API_TOKEN) can't report a flaky main on this server, since it works on every installed repository. Report it with the run's own key, or an access key made on the repository's Agents tab.")
		return
	}
	f := &flakyReport{Test: req.Test}
	if msg := flakyRefusal(f); msg != "" {
		writeErr(w, http.StatusUnprocessableEntity, msg)
		return
	}
	if req.Agent != "" && !apiAgentOwner(w, r, req.Agent) {
		return
	}
	repo := strings.TrimSpace(req.Repo)
	if repo != "" && !inScope(w, r, repo) {
		return
	}
	l, ok, err := s.leaseInScope(r, strings.TrimSpace(req.LeaseID))
	if err != nil {
		w.Header().Set("Retry-After", "60")
		writeErr(w, http.StatusServiceUnavailable, claimsUnreadMsg)
		return
	}
	// Only the caller's own fix-main claim, in the repository it names:
	// one answer for every other case, so no claim ID can be probed.
	if !ok || l.Task != route.FixMainRef || (repo != "" && !strings.EqualFold(l.Repo, repo)) {
		writeErr(w, http.StatusNotFound, msgNoFixMainClaim)
		return
	}
	s.noteRepoActive(l.Repo)
	ans, err := s.flakyMainReported(r.Context(), l.Repo, l, f.Test)
	var refused *flakyMainRefusal
	switch {
	case errors.As(err, &refused) && refused.unread:
		w.Header().Set("Retry-After", "60")
		writeErr(w, http.StatusServiceUnavailable, refused.msg)
	case errors.As(err, &refused):
		writeErr(w, http.StatusConflict, refused.msg)
	case err != nil:
		routeErr(w, err)
	default:
		writeJSON(w, http.StatusOK, ans)
	}
}
