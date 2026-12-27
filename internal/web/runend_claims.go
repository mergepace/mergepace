package web

import (
	"context"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/interrupted"

	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/store"
)

// releaseEndedClaims releases the claims the run of startID held in repo
// once its final report ends its start (#6499), so a run that crashed, hit
// its limit or forgot release_claim doesn't keep its task and files for the
// rest of the claim length. The rules are route.ReleaseEnded's. It reads
// the claims from the shared store, so any server copy that gets the report
// does it. A branch the run pushed is saved for the next builder first
// (handoff_ended.go), in the background: the report never waits on the git
// host.
func (s *Server) releaseEndedClaims(ctx context.Context, repo, startID string) {
	if s.Router == nil || s.Router.Leases == nil {
		return
	}
	claims := s.Router.StartClaims(repo, startID)
	saveBranchesOf(s, claims, interrupted.WhyRunEnded, func() {
		gone := s.Router.ReleaseEnded(repo, claims)
		for _, l := range gone {
			s.Log.Info("usage: released the claim of a run that ended", "repo", repo, "task", l.Task, "agent", l.Agent)
		}
		if len(gone) > 0 {
			s.afterRelease(repo)
			s.Launch.kickIfLaunchers(repo)
		}
	})
}

// quietEndWindow is how far back endQuietReportedRuns reads final reports:
// a claim lasts less, so an older report has nothing left to end.
const quietEndWindow = 2 * time.Hour

// laterCallSlack is how long after its final report a session's own call
// still counts as part of the report (the report itself is a call).
const laterCallSlack = time.Minute

// endQuietReportedRuns ends the runs of repo whose final report came
// through the connector and that have not called Mergepace since for
// route.SilentStartAfter (#1369): a session stops a turn to wait for
// something in the background, so its report alone is not the end. A call
// after the report keeps the run's claims for their normal length. It
// reads the saved reports, so a restart or another server copy does the
// same, and nothing from the git host. It says whether it ended a run.
func endQuietReportedRuns(s *Server, ctx context.Context, repo string) bool {
	rd, ok := s.Usage.(teamUsageReader)
	if !ok || s.Router == nil || s.Router.Leases == nil {
		return false
	}
	now := s.Now()
	reports, err := rd.UsageReports(ctx, repo, now.Add(-quietEndWindow), now.Add(-route.SilentStartAfter))
	if err != nil {
		s.Log.Warn("usage: couldn't read the final reports of runs to end; trying next time", "repo", repo, "err", err)
		return false
	}
	ended := false
	for _, r := range reports {
		if r.Kind != "final" || r.Login == "" {
			continue
		}
		startID, agent, ok := quietReportedRun(s, ctx, r, now)
		if ok && (startID != "" || agent != "") {
			endRun(s, ctx, repo, startID, agent)
			ended = true
		}
	}
	return ended
}

// quietReportedRun is the run that saved final report r (sent through the
// connector, by its login) is about, when it is still to be ended: its
// start is the sender's own and not ended yet, and none of its claims had
// news after the report.
func quietReportedRun(s *Server, ctx context.Context, r store.UsageReport, now time.Time) (startID, agent string, ok bool) {
	from := usageFrom{login: r.Login, mcp: true}
	own := ""
	if r.StartID != "" {
		st, found, err := s.findStart(ctx, r.Repo, r.StartID, now)
		if err != nil || !found || !st.Ended.IsZero() {
			return "", "", false
		}
		owner, err := s.startOwner(ctx, st)
		if err != nil || owner.login == "" || !strings.EqualFold(owner.login, r.Login) {
			return "", "", false
		}
		own = st.ID
	}
	startID, agent = reportedRun(s, ctx, r.Report, from, own, r.ReceivedAt)
	if startID != "" {
		if st, found, err := s.findStart(ctx, r.Repo, startID, now); err != nil || (found && !st.Ended.IsZero()) {
			return "", "", false
		}
	}
	for _, l := range s.Router.Leases.Active(r.Repo, now) {
		_, id, named := launcher.StartIDFromAgent(l.Agent)
		if !(strings.EqualFold(l.Agent, agent) || (named && startID != "" && strings.EqualFold(id, startID))) {
			continue
		}
		if l.LastNews().After(r.ReceivedAt.Add(laterCallSlack)) {
			return "", "", false // it called again: its claims keep their length
		}
	}
	return startID, agent, true
}
