package route

import (
	"context"
	"strings"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/config"
)

// Re-run a pull request's stopped CI once (docs/design/launch/README.md,
// "Re-run a pull request's stopped CI once", ci.rerun_stopped_on_pulls).
// With the setting on, when the CI event for an open pull request's newest
// commit says a workflow run ended cancelled or startup_failure, the run's
// failed jobs are asked to run again, once per run:
//   - never a timer: the caller is the workflow run event Mergepace already
//     receives;
//   - a run on its second attempt or later is never run again, and a run of
//     a commit a newer push replaced is left alone;
//   - nothing counts as passed meanwhile: the merge rules read the new run.
//
// Once per run across restarts and server copies is the caller's saved
// claim (first), taken only after every other check passed.

// pullGetter is the optional part of a Source that reads one pull request
// (github.Client.ChangeNow): its state and its newest commit.
type pullGetter interface {
	ChangeNow(ctx context.Context, owner, name string, number int) (codehost.Change, error)
}

// StoppedRun says whether run (a finished workflow run, as the event
// delivered it) is one RerunStoppedPull may act on at all: a workflow run
// that was cancelled or never started, on its first attempt.
func StoppedRun(run codehost.Run) bool {
	return run.IsCI() && run.ID != "" && run.SHA != "" && (run.Result == codehost.RunCancelled || run.Failure == codehost.FailureStartup) && run.Attempt < 2
}

// RerunStoppedOnFor reports whether ci.rerun_stopped_on_pulls is on for
// repo: turned on in its settings as the router reads them (the server's
// file), or, through own, in its own .mergepace.yml, or else on by
// Mergepace's default where the repository was told (rerunByDefault; this
// only reads). Settings that can't be read count as off (fail closed: the
// re-run writes to the repository's CI).
func (r *Router) RerunStoppedOnFor(ctx context.Context, repo string, own func(ctx context.Context, repo string) bool) bool {
	return r.ciOnFor(ctx, repo, own, config.RerunStoppedOnPullsKey, false, func(c config.Config) bool { return c.CI.RerunStoppedOnPulls })
}

// RerunStoppedPull re-runs run, a stopped workflow run of pull request pr
// in repo, once. asked is true only when the code host was asked; res says
// how it answered. Nothing is written (asked false) when the setting is off
// (own reads the repository's own file), the run isn't a first-attempt
// stopped run, the Source can't re-run or read a pull request, the pull
// request isn't open or its newest commit isn't the run's, or anything
// couldn't be read (fail closed). first is called last and says whether
// this run was not asked for before (a saved claim); false means no call.
func (r *Router) RerunStoppedPull(ctx context.Context, repo string, run codehost.Run, pr int, own func(ctx context.Context, repo string) bool, first func() bool) (res codehost.RerunResult, asked bool, err error) {
	if r == nil || pr <= 0 || !StoppedRun(run) {
		return "", false, nil
	}
	rr, ok := r.SrcOf(repo).(MainRerunner)
	pg, ok2 := r.SrcOf(repo).(pullGetter)
	if !ok || !ok2 || !r.ciOnFor(ctx, repo, own, config.RerunStoppedOnPullsKey, true, func(c config.Config) bool { return c.CI.RerunStoppedOnPulls }) {
		return "", false, nil
	}
	owner, name, _ := strings.Cut(repo, "/")
	p, err := pg.ChangeNow(ctx, owner, name, pr)
	if err != nil {
		return "", false, err
	}
	if p.State != codehost.ChangeOpen || !strings.EqualFold(p.HeadSHA, run.SHA) {
		return "", false, nil // closed, or a newer push replaced the run
	}
	if !r.rememberStoppedRerun(repo, run.ID) || (first != nil && !first()) {
		return "", false, nil // asked before, by this copy or another
	}
	r.NoteStoppedRerun(repo, run.SHA)
	res, err = rr.RerunCI(ctx, repo, run.ID)
	switch res {
	case codehost.RerunStarted:
		if err == nil {
			r.noteRerunRefused(ctx, repo, false, r.now())
		}
	case codehost.RerunNotAllowed:
		r.noteRerunRefused(ctx, repo, true, r.now())
	}
	return res, true, err
}

// rememberStoppedRerun notes in memory that run is being re-run, and says
// whether it wasn't before (a redelivered event within one copy changes
// nothing, with no read of the database). It is held as done, so it never
// keeps main broken; the saved claim is what holds across copies.
func (r *Router) rememberStoppedRerun(repo, runID string) bool {
	key := rerunKey(repo, runID)
	now := r.now()
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, asked := r.reruns[key]; asked {
		return false
	}
	if r.reruns == nil || len(r.reruns) >= maxRerunsKept {
		r.reruns = keepRecentReruns(r.reruns, now)
	}
	r.reruns[key] = rerun{at: now, attempt: 1, done: true}
	return true
}

// NoteStoppedRerun notes in memory that a stopped run of head was asked to
// run again, under a key that rerunsGoing never reads (it is held as done).
// Kept with the other re-runs, so capped the same way. It is this copy's
// quick answer; the caller's saved claim for the head is what holds across
// restarts and copies (web's stoppedRerunDone reads it).
func (r *Router) NoteStoppedRerun(repo, sha string) {
	if r == nil || sha == "" {
		return
	}
	now := r.now()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.reruns == nil || len(r.reruns) >= maxRerunsKept {
		r.reruns = keepRecentReruns(r.reruns, now)
	}
	r.reruns[rerunHeadKey(repo, sha)] = rerun{at: now, attempt: 1, done: true}
}

func rerunHeadKey(repo, sha string) string {
	return strings.ToLower(repo) + "@" + strings.ToLower(sha)
}

// StoppedRerunAsked says whether this copy remembers asking for a stopped
// run of head to run again. Memory only: false after a restart, an
// eviction or a re-run another copy made, so a false is not the whole
// answer (web's stoppedRerunDone then reads the saved claim).
func (r *Router) StoppedRerunAsked(repo, sha string) bool {
	if r == nil || sha == "" {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.reruns[rerunHeadKey(repo, sha)]
	return ok
}
