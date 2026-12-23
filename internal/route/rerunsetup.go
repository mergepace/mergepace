package route

import (
	"context"

	"github.com/mergepace/mergepace/internal/codehost"
)

// Re-run a pull request's setup-failed CI once (docs/design/launch/README.md,
// "Re-run a pull request's stopped CI once", ci.rerun_stopped_on_pulls). A
// workflow run that ended `failure` on its first attempt, because the job
// failed in a setup step before any test ran (github.Client.SetupOnly),
// tested nothing: it is asked to run again exactly as a stopped run is, with
// the same setting, the same once-per-run claim, the same open and
// newest-commit checks and the same fail-closed rules. A real test failure
// is never re-run.

// SetupFailedRun says whether run (a finished workflow run, as the event
// delivered it) is one RerunSetupPull may look at: a workflow run that
// failed, on its first attempt. Whether it failed before any test is read
// later (RerunSetupPull's setupOnly).
func SetupFailedRun(run codehost.Run) bool {
	return run.IsCI() && run.ID != "" && run.SHA != "" && run.Failure == codehost.FailureTests && run.Attempt < 2
}

// RerunSetupPull is RerunStoppedPull for a first-attempt `failure` run.
// setupOnly says whether the failed jobs never reached a test; it is read
// only after the pull request is known to be open on the run's commit, and
// before the saved claim is taken (first), so a real failure, or jobs that
// can't be read, write and claim nothing (fail closed). Everything else is
// RerunStoppedPull's: asked, res and err mean the same.
func (r *Router) RerunSetupPull(ctx context.Context, repo string, run codehost.Run, pr int, own func(ctx context.Context, repo string) bool, setupOnly func(ctx context.Context) (bool, error), first func() bool) (codehost.RerunResult, bool, error) {
	if r == nil || !SetupFailedRun(run) || setupOnly == nil {
		return "", false, nil
	}
	// RerunStoppedPull acts on a stopped run; this one is shown to it as
	// that, once it is known to have failed in setup.
	stopped := run
	stopped.Failure = codehost.FailureStartup
	return r.RerunStoppedPull(ctx, repo, stopped, pr, own, func() bool {
		only, err := setupOnly(ctx)
		return err == nil && only && (first == nil || first())
	})
}
