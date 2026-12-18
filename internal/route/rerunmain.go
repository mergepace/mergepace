package route

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/github"
)

// Re-run once before calling main red (docs/design/launch/README.md, "Flaky
// tests don't stop the team", ci.rerun_failed_on_main). With the setting on,
// when a workflow run of the default branch's newest commit fails,
// NoteMainRun (the CI event Mergepace already receives, never a timer) asks
// the code host to run that run's failed jobs again, once per run:
//   - while the re-run runs, at most rerunWait, main counts as broken as
//     today (merges wait, agents keep working, the pace doesn't grow) and no fixer starts
//     (mainFixRunning);
//   - the re-run passes: main is green, NoteFlaky records the flaky event as
//     for any re-run, and no fixer starts;
//   - it fails, isn't allowed, or doesn't finish within rerunWait: main is
//     red as today and the fixer starts.
//
// Once per run, across server copies and restarts: a run whose attempt is 2
// or more (as delivered, or as the code host lists it now) was re-run
// already, and is never re-run again; within one copy the runs asked for
// are also kept in memory (Router.reruns), so a redelivered event changes
// nothing.

// rerunWait is how long Mergepace's own re-run of main's failing run may
// take: until then the fixer waits; after it, the fixer starts.
const rerunWait = 30 * time.Minute

// maxRerunsKept caps the re-runs a Router remembers.
const maxRerunsKept = 500

// MainRerunner is the optional part of a Source that runs the failed jobs
// of one workflow run again (github.Client.RerunFailedJobs). A Source
// without it never re-runs anything.
type MainRerunner interface {
	RerunFailedJobs(ctx context.Context, repo string, runID int64) (github.RerunResult, error)
}

// branchHeader is the optional part of a Source that reads the commit a
// branch points to now (github.Client.BranchHead). With it, only a run of
// that commit is re-run; without it, the newest commit among the branch's
// runs counts.
type branchHeader interface {
	BranchHead(ctx context.Context, owner, name, branch string) (string, error)
}

// rerun is one re-run Mergepace asked for: when, of which attempt, and
// whether it is still going as far as Mergepace knows (a delivered result
// of a later attempt ends it).
type rerun struct {
	at      time.Time
	attempt int
	done    bool
}

func rerunKey(repo string, runID int64) string {
	return fmt.Sprintf("%s#%d", strings.ToLower(repo), runID)
}

// rerunOn reports whether repo turned ci.rerun_failed_on_main on: in its
// settings as the router reads them (the server's file), or, through
// RerunOn, in its own .mergepace.yml (unless a lock or a stricter off above
// holds it off). Settings that can't be read count as
// off (fail closed: the re-run writes to the repository's CI).
func (r *Router) rerunOn(ctx context.Context, repo string) bool {
	cfg, err := r.cfg(repo)
	if err != nil {
		return false
	}
	if cfg.CI.RerunFailedOnMain {
		return true
	}
	if cfg.CI.RerunFailedOnMainHeldOff {
		return false // a lock above holds it off, whatever the file says
	}
	return r.RerunOn != nil && r.RerunOn(ctx, repo)
}

// noteRerun is NoteMainRun's part for ci.rerun_failed_on_main: run is a
// finished workflow run on repo's default branch (branch) whose verdict is
// failed. A result of a re-run (attempt 2 or more) ends the wait for it;
// a first failure of a run of the newest commit is re-run once, when the
// setting is on and the Source can.
func (r *Router) noteRerun(ctx context.Context, repo, branch string, run github.Run, failed bool) {
	if run.Kind != "" || run.ID <= 0 {
		return // a check run or a status: nothing to re-run
	}
	key := rerunKey(repo, run.ID)
	if run.RunAttempt >= 2 || !failed {
		// The re-run's result (or a pass): main's state now says it.
		r.mu.Lock()
		if e, ok := r.reruns[key]; ok && run.RunAttempt > e.attempt {
			e.done = true
			r.reruns[key] = e
		}
		r.mu.Unlock()
		return
	}
	if run.HeadSHA == "" || (run.HeadBranch != "" && run.HeadBranch != branch) {
		return
	}
	rr, ok := r.Src.(MainRerunner)
	if !ok || !r.rerunOn(ctx, repo) {
		return
	}
	now := r.now()
	r.mu.Lock()
	if _, asked := r.reruns[key]; asked {
		r.mu.Unlock()
		return // asked once already (a redelivered event)
	}
	if r.reruns == nil || len(r.reruns) >= maxRerunsKept {
		r.reruns = keepRecentReruns(r.reruns, now)
	}
	// Held from now, so no fixer starts between the call and the code host
	// listing the re-run.
	r.reruns[key] = rerun{at: now, attempt: max(run.RunAttempt, 1)}
	r.mu.Unlock()
	// Main is read again with the wait, so a read made just before it
	// doesn't start a fixer.
	r.Changed(repo, Change{Main: true})
	if !r.rerunAllowed(ctx, repo, branch, run) {
		r.forgetRerun(key, false)
		r.Changed(repo, Change{Main: true})
		return
	}
	res, err := rr.RerunFailedJobs(ctx, repo, run.ID)
	if res == github.RerunStarted && err == nil {
		r.noteRerunRefused(ctx, repo, false, now)
		return
	}
	if res == github.RerunNotAllowed {
		// Setup says why the re-run never happens; main is red as below.
		r.noteRerunRefused(ctx, repo, true, now)
	}
	// Not allowed or failed: main is red as today and the fixer starts. The
	// run stays asked for, so it isn't asked again.
	r.forgetRerun(key, true)
	r.Changed(repo, Change{Main: true})
	if r.Log != nil {
		r.Log.Info("flaky tests: the failed jobs on main weren't re-run, so a fixer starts as usual", "repo", repo, "run", run.ID, "outcome", string(res), "err", err)
	}
}

// noteRerunRefused tells RerunRefused, when set, how the re-run Mergepace
// just asked for went: an event, never a read of the permission.
func (r *Router) noteRerunRefused(ctx context.Context, repo string, refused bool, at time.Time) {
	if r.RerunRefused != nil {
		r.RerunRefused(ctx, repo, refused, at)
	}
}

// RerunOnFor reports whether repo turned ci.rerun_failed_on_main on, as the
// re-run reads it (in the server's file or the repository's own; settings
// that can't be read count as off), for Setup's row.
func (r *Router) RerunOnFor(ctx context.Context, repo string) bool {
	return r != nil && r.rerunOn(ctx, repo)
}

// rerunAllowed reports whether run (a first failure on branch) may be
// re-run: it is of the branch's newest commit, and the code host doesn't
// list it as re-run already (attempt 2 or more, or going again): that is
// what makes the re-run once per run across restarts and server copies.
// Anything it can't read counts as no (fail closed: nothing is written).
func (r *Router) rerunAllowed(ctx context.Context, repo, branch string, run github.Run) bool {
	owner, name, _ := strings.Cut(repo, "/")
	runs, err := r.mainRuns(ctx, owner, name, branch)
	if err != nil {
		return false
	}
	head := ""
	if bh, ok := r.Src.(branchHeader); ok {
		if head, err = bh.BranchHead(ctx, owner, name, branch); err != nil {
			return false
		}
	} else {
		head = newestHead(runs)
	}
	if head == "" || !strings.EqualFold(head, run.HeadSHA) {
		return false // an older commit: a newer one may already fix it
	}
	for _, o := range runs {
		if o.Kind != "" || o.ID != run.ID {
			continue
		}
		if o.RunAttempt > max(run.RunAttempt, 1) || (o.Status != "" && o.Status != "completed") {
			return false // re-run already, by anyone
		}
	}
	return true
}

// forgetRerun ends the wait for the re-run under key: kept (as done) when
// the call was made, so it isn't made again; dropped when it wasn't.
func (r *Router) forgetRerun(key string, keep bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !keep {
		delete(r.reruns, key)
		return
	}
	if e, ok := r.reruns[key]; ok {
		e.done = true
		r.reruns[key] = e
	}
}

// keepRecentReruns is m without the re-runs asked for more than rerunWait
// before now (a new map; all of them gone if it is still full): only the
// waits matter for long, and a run re-run already is told by its attempt.
func keepRecentReruns(m map[string]rerun, now time.Time) map[string]rerun {
	out := map[string]rerun{}
	for k, e := range m {
		if now.Sub(e.at) < rerunWait {
			out[k] = e
		}
	}
	if len(out) >= maxRerunsKept {
		return map[string]rerun{}
	}
	return out
}

// rerunsGoing are repo's re-runs Mergepace asked for that have no result
// yet, by run ID, with when each was asked for (mainFixRunning holds the
// fixer for rerunWait from then; withReruns keeps main broken until the
// run finishes).
func (r *Router) rerunsGoing(repo string) map[int64]time.Time {
	prefix := strings.ToLower(repo) + "#"
	r.mu.Lock()
	defer r.mu.Unlock()
	var out map[int64]time.Time
	for k, e := range r.reruns {
		id, ok := strings.CutPrefix(k, prefix)
		if !ok || e.done {
			continue
		}
		var n int64
		if _, err := fmt.Sscan(id, &n); err != nil {
			continue
		}
		if out == nil {
			out = map[int64]time.Time{}
		}
		out[n] = e.at
	}
	return out
}

// withReruns is runs (main's, newest first or not) for the main read while
// Mergepace's own re-runs go (going, rerunsGoing): a run being re-run that
// the code host lists unfinished still counts as the failure it was, so main
// stays broken for new work while it runs. A copy; runs isn't changed.
func withReruns(runs []github.Run, going map[int64]time.Time) []github.Run {
	if len(going) == 0 {
		return runs
	}
	out := make([]github.Run, len(runs))
	copy(out, runs)
	for i, o := range out {
		if _, ok := going[o.ID]; ok && o.Kind == "" && o.Conclusion == "" {
			out[i].Conclusion = "failure"
		}
	}
	return out
}

// mainFixRunning reports whether CI is still running on main for a failing
// run, so no fixer starts yet (ciRunning), with Mergepace's own re-runs
// (going) held for at most rerunWait from when they were asked for, even
// before the code host lists them. With the setting on (on), any re-run of
// a failing run holds for at most rerunWait from its start, so after a
// restart, when the ones asked for are forgotten, the fixer still starts
// in time.
func mainFixRunning(runs, failing []github.Run, going map[int64]time.Time, on bool, now time.Time) bool {
	capped := map[int64]time.Time{}
	for _, f := range failing {
		if f.Kind != "" {
			continue
		}
		at, ours := going[f.ID]
		if ours {
			if f.RunAttempt > 1 && f.Conclusion != "" && (f.Status == "" || f.Status == "completed") {
				// The re-run finished and failed (listed before its
				// delivery came): it holds nothing, the fixer starts.
				continue
			}
			if now.Sub(at) < rerunWait {
				return true
			}
			capped[f.ID] = at
			continue
		}
		if on && f.RunAttempt > 1 {
			at := f.CreatedAt
			if f.RunStartedAt != nil && f.RunStartedAt.After(at) {
				at = *f.RunStartedAt
			}
			capped[f.ID] = at
		}
	}
	return ciRunningCapped(runs, failing, capped, now)
}

// mainRerunsFor is what the main read needs about repo's re-runs: those
// going (rerunsGoing) and whether the setting is on, read only when a
// failing run of main was re-run (it may read the repository's file).
func (r *Router) mainRerunsFor(ctx context.Context, repo string, runs []github.Run) (going map[int64]time.Time, on bool) {
	going = r.rerunsGoing(repo)
	for _, o := range runs {
		if o.Kind == "" && o.RunAttempt > 1 {
			return going, r.rerunOn(ctx, repo)
		}
	}
	return going, false
}
