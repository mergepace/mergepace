package route

import (
	"context"
	"strings"

	"github.com/mergepace/mergepace/internal/codehost"

	"github.com/mergepace/mergepace/internal/config"
)

// Re-run a pull request's failed jobs once when its builder reports a flake
// (#6561, ci.rerun_reported_flaky_on_pulls). A builder that finds the only
// failure on its pull request is a flaky test outside its change reports it
// (report_checks' flaky). With the setting on, Mergepace asks the code host
// to run the failed jobs of the head's failed workflow runs again, once per
// commit:
//   - never a timer: the caller is the builder's report;
//   - only first-attempt runs that ended failure on that commit; a commit
//     with any run on its second attempt or later was re-run already (by
//     anyone) and is left alone;
//   - once per commit across restarts and server copies is the caller's
//     saved claim (first), taken only after every other check passed;
//   - nothing counts as passed meanwhile: the merge rules read the new run.
//
// If the re-run passes, the flaky detection Mergepace already has records
// the flaky test (NoteFlaky); if it fails again, the failure is real and a
// builder starts as usual (dispatch.FlakyRerunOf).

// FlakyRerun is how RerunReportedFlaky went.
type FlakyRerun string

const (
	// FlakyRerunStarted: the code host accepted the re-run of every
	// failed run asked for, or of some of them.
	FlakyRerunStarted FlakyRerun = "started"
	// FlakyRerunOff: the setting is off, can't be read, or the code host
	// can't re-run jobs. Nothing was written.
	FlakyRerunOff FlakyRerun = "off"
	// FlakyRerunDone: this commit was re-run already (by Mergepace or
	// anyone). Nothing was written.
	FlakyRerunDone FlakyRerun = "already_rerun"
	// FlakyRerunNothing: the commit has no finished workflow run that
	// failed (its CI still runs, passed, or isn't a workflow the code host
	// can re-run). Nothing was written.
	FlakyRerunNothing FlakyRerun = "nothing_to_rerun"
	// FlakyRerunNotAllowed: the code host refused (no permission).
	FlakyRerunNotAllowed FlakyRerun = "not_allowed"
	// FlakyRerunUnread: the commit's runs couldn't be read, or the code
	// host's answer to the re-run was an error. Nothing more is tried.
	FlakyRerunUnread FlakyRerun = "unread"
)

// flakyRerunRunsRead is how many of a commit's workflow runs are read, and
// flakyRerunMost how many failed ones one report re-runs at most.
const (
	flakyRerunRunsRead = 100
	flakyRerunMost     = 10
)

// commitRunner is the optional part of a Source that lists one commit's
// workflow runs (github.Client.CommitRuns).
type commitRunner interface {
	CICommitRuns(ctx context.Context, owner, name, sha string, n int) ([]codehost.Run, error)
}

// RerunReportedFlakyOnFor reports whether ci.rerun_reported_flaky_on_pulls
// is on for repo, as RerunStoppedOnFor reads ci.rerun_stopped_on_pulls:
// turned on in its settings or its own .mergepace.yml, or else on by
// Mergepace's default where the repository was told (this only reads).
// Settings that can't be read count as off (fail closed: the re-run writes
// to the repository's CI).
func (r *Router) RerunReportedFlakyOnFor(ctx context.Context, repo string, own func(ctx context.Context, repo string) bool) bool {
	return r.ciOnFor(ctx, repo, own, config.RerunReportedFlakyOnPullsKey, false, rerunFlakyOf)
}

// rerunFlakyOf is ci.rerun_reported_flaky_on_pulls as c turns it on.
func rerunFlakyOf(c config.Config) bool { return c.CI.RerunReportedFlakyOnPulls }

// ciOnFor reports whether the re-run setting key is on for repo: on says
// repo's settings as the router reads them turn it on, or, through own,
// its own .mergepace.yml does, or else it is left to Mergepace's default
// and that is on (rerunByDefault; act: a re-run is about to be asked for).
// Settings that can't be read count as off (fail closed).
func (r *Router) ciOnFor(ctx context.Context, repo string, own func(ctx context.Context, repo string) bool, key string, act bool, on func(config.Config) bool) bool {
	if r == nil {
		return false
	}
	cfg, err := r.cfg(repo)
	if err != nil {
		return false
	}
	if on(cfg) || (own != nil && own(ctx, repo)) {
		return true
	}
	return cfg.RerunDefault(key) && r.rerunByDefault(ctx, repo, key, act)
}

// RerunReportedFlaky re-runs, once, the failed jobs of head, the newest
// commit of open pull request pr in repo (the caller has read both), after
// its builder reported the failure as a flaky test that isn't its own.
// Nothing is written unless the setting is on (own reads the repository's
// own file), the Source can list a commit's runs and re-run jobs, the
// commit's runs were read, none of them was re-run before, at least one
// finished first-attempt run failed, and first (called last: the saved
// claim for the commit) says it wasn't asked for before. err is the code
// host's, when it failed.
func (r *Router) RerunReportedFlaky(ctx context.Context, repo string, pr int, head string, own func(ctx context.Context, repo string) bool, first func() bool) (FlakyRerun, error) {
	if r == nil || pr <= 0 || head == "" {
		return FlakyRerunOff, nil
	}
	if !r.ciOnFor(ctx, repo, own, config.RerunReportedFlakyOnPullsKey, true, rerunFlakyOf) {
		return FlakyRerunOff, nil
	}
	return r.rerunCommitFailed(ctx, repo, head, first, nil)
}

// rerunCommitFailed is the re-run itself, once the setting that allows it
// was checked by the caller (pulls: ci.rerun_reported_flaky_on_pulls, main:
// ci.rerun_failed_on_main): head's finished first-attempt failed runs are
// run again, as RerunReportedFlaky says. started, when set, is called with
// each run the code host accepted.
func (r *Router) rerunCommitFailed(ctx context.Context, repo, head string, first func() bool, started func(id string)) (FlakyRerun, error) {
	rr, ok := r.SrcOf(repo).(MainRerunner)
	cr, ok2 := r.SrcOf(repo).(commitRunner)
	if !ok || !ok2 {
		return FlakyRerunOff, nil
	}
	owner, name, _ := strings.Cut(repo, "/")
	runs, err := cr.CICommitRuns(ctx, owner, name, head, flakyRerunRunsRead)
	if err != nil {
		return FlakyRerunUnread, err
	}
	var failed []string
	for _, run := range runs {
		if !run.IsCI() || run.ID == "" || !strings.EqualFold(run.SHA, head) {
			continue
		}
		if run.Attempt >= 2 {
			return FlakyRerunDone, nil // re-run already, by anyone
		}
		if run.Status == codehost.RunFinished && run.Failure == codehost.FailureTests && len(failed) < flakyRerunMost {
			failed = append(failed, run.ID)
		}
	}
	if len(failed) == 0 {
		return FlakyRerunNothing, nil
	}
	if first == nil || !first() {
		return FlakyRerunDone, nil // asked before, by this copy or another
	}
	out := FlakyRerunUnread
	var firstErr error
	for _, id := range failed {
		res, err := rr.RerunCI(ctx, repo, id)
		switch {
		case res == codehost.RerunStarted && err == nil:
			out = FlakyRerunStarted
			if started != nil {
				started(id)
			}
		case res == codehost.RerunNotAllowed:
			if out != FlakyRerunStarted {
				out = FlakyRerunNotAllowed
			}
			r.noteRerunRefused(ctx, repo, true, r.now())
			return out, err // the others would be refused too
		case err != nil && firstErr == nil:
			firstErr = err
		}
	}
	if out == FlakyRerunStarted {
		r.noteRerunRefused(ctx, repo, false, r.now())
		return out, nil
	}
	return out, firstErr
}
