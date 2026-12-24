package web

import (
	"context"
	"fmt"
	"strings"

	"github.com/mergepace/mergepace/internal/codehost"

	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/route"
)

// rerunSetupPull is stoppedPullFacts.run for a failed run (the same saved
// work, one per run, so a redelivery waits as one): it hands the run to
// Router.RerunSetupPull (ci.rerun_stopped_on_pulls, off by default), which
// re-runs it once, as a stopped one is, when its failed jobs never reached a
// test.
func (s *Server) rerunSetupPull(ctx context.Context, repo string, run codehost.Run, pr int) {
	owner, name, _ := strings.Cut(repo, "/")
	key := fmt.Sprintf("rerun-stopped:%s", run.ID) // the stopped re-run's claim
	res, asked, err := s.Router.RerunSetupPull(ctx, repo, run, pr, s.RerunStoppedOnPulls,
		func(ctx context.Context) (bool, error) {
			return s.headSetupOnly(ctx, owner, name, run.SHA, setupStepsIn(s.Router, repo))
		},
		func() bool { return s.firstStoppedRerun(repo, key, run.SHA) })
	if err != nil && !asked {
		s.Log.Warn("rerun setup-failed CI: couldn't read the pull request, so nothing was re-run", "repo", repo, "pr", pr)
		return
	}
	if asked && res != codehost.RerunStarted {
		s.Log.Info("rerun setup-failed CI: the run wasn't re-run; Stuck now says so and Run again stays", "repo", repo, "pr", pr, "run", run.ID, "outcome", string(res))
	}
}

// setupOnlyReader is a git host that can tell CI that failed before any
// test ran, and in which setup step (github.Client.SetupOnly); named are
// the repository's own setup steps (ci.setup_steps).
type setupOnlyReader interface {
	SetupOnly(ctx context.Context, owner, name string, ci github.CI, runs github.ActionsRuns, named []string) (string, error)
}

// setupStepsIn is repo's ci.setup_steps as r reads its settings (the
// server's file with the repository's own on top, #816). Settings that
// can't be read name none (fail closed: the failure then counts as the
// tests', as before).
func setupStepsIn(r *route.Router, repo string) []string {
	if r == nil {
		return nil
	}
	cfg, err := r.ConfigOf(repo)
	if err != nil {
		return nil
	}
	return cfg.CI.SetupSteps
}

// headSetupOnly says whether head's CI failed only in a setup step (a
// built-in one or one of named), from its checks and runs. false with an
// error when they can't be read.
func (s *Server) headSetupOnly(ctx context.Context, owner, name, head string, named []string) (bool, error) {
	reader, ok := s.Router.SrcOf(owner + "/" + name).(ciReader)
	so, ok2 := s.Router.SrcOf(owner + "/" + name).(setupOnlyReader)
	if !ok || !ok2 {
		return false, nil
	}
	ci, err := reader.CommitCIFor(ctx, owner, name, head, CheckName, s.appID(), "", nil, nil)
	if err != nil {
		return false, err
	}
	runs, err := reader.HeadRuns(ctx, owner, name, head)
	if err != nil {
		return false, err
	}
	if runs.Active() {
		return false, nil
	}
	if step, err := so.SetupOnly(ctx, owner, name, ci, runs, named); err != nil || step != "" {
		return step != "", err
	}
	// A run that didn't finish (a job cancelled or timed out, then a
	// summary job failed, #84) is asked to run again the same way.
	if dr, ok := s.Router.SrcOf(owner + "/" + name).(didNotFinishReader); ok {
		return dr.DidNotFinish(ctx, owner, name, ci, runs)
	}
	return false, nil
}
