package route

import (
	"context"
	"strings"
)

// Re-run main's failed jobs once when the fix-main builder reports a flake
// (#6445, report_flaky_main). The builder ran the failing test again and it
// passed every time, so there is nothing to fix. With
// ci.rerun_failed_on_main on (never otherwise: the re-run writes to the
// repository's CI), Mergepace runs the failed jobs of the commit main is
// red on once, as RerunReportedFlaky does for a pull request's commit. While
// they run, no fixer starts (the re-run is held as noteRerun's are); if
// they fail again main is red as today and the fix-main task is offered
// again, marked as failed twice (fixMainBody).

// RerunMainReportedFlaky re-runs, once, the failed jobs of head (the commit
// main is red on, MainFailingHead) in repo. Nothing is written unless
// ci.rerun_failed_on_main is on (in the server's file or, through
// RerunOn, the repository's own), and then under RerunReportedFlaky's
// rules: first is the caller's saved claim for the commit, taken last.
func (r *Router) RerunMainReportedFlaky(ctx context.Context, repo, head string, first func() bool) (FlakyRerun, error) {
	if r == nil || strings.TrimSpace(head) == "" || !r.rerunOn(ctx, repo) {
		return FlakyRerunOff, nil
	}
	// Each re-run is held as one Mergepace asked for itself (noteRerun):
	// no fixer starts while it runs (mainFixRunning), and a re-run's
	// result ends the wait.
	now := r.now()
	return r.rerunCommitFailed(ctx, repo, head, first, func(id string) {
		r.mu.Lock()
		if r.reruns == nil || len(r.reruns) >= maxRerunsKept {
			r.reruns = keepRecentReruns(r.reruns, now)
		}
		r.reruns[rerunKey(repo, id)] = rerun{at: now, attempt: 1}
		r.mu.Unlock()
		r.Changed(repo, Change{Main: true})
	})
}
