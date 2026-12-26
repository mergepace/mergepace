package route

import (
	"context"
	"slices"
	"strings"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/mergequeue"
)

// What a red merge train reads before it splits (#1169; docs/design/launch,
// "Merge planner"): what failed on its commit (TrainFailures), so a failure
// that is only known flaky tests or lost machines is run again once
// (RerunTrainFailed), and a failed test's file can point at the likely
// culprit (mergequeue.Suspect). Both are built on what the flaky detection
// already reads and saves (readAttempt, keepFailedTests, rerunCommitFailed).

// trainFailureReads is the most failed jobs whose tests are read for one
// red train, so a red train makes few calls to the code host.
const trainFailureReads = 5

// TrainFailures are the failures on merge train commit sha of repo: each
// job whose newest attempt failed, once for each test it names, with the
// test's file when the code host says it (outside text: only a plain
// repository path is kept, and only to match changed files). A test is
// KnownFlaky when known names the same job and test. A job that named no
// test is MachineLost when the code host says its runner was lost; a
// setup-only failure isn't a lost machine, so it isn't asked. A job whose
// list of tests isn't whole (cut, a name that can't be told, the runner)
// also gets a failure with nothing known. The tests come from what was
// saved for the attempt first (keepFailedTests: names only, so no file),
// else from one read that is then saved. nil when the code host can't list
// job attempts, the read fails or a job hasn't finished; a job past
// trainFailureReads, or whose tests can't be read, is a failure with
// nothing known.
func (r *Router) TrainFailures(ctx context.Context, repo, sha string, known []dispatch.FlakyKnown) []mergequeue.Failure {
	if r == nil {
		return nil
	}
	src, ok := r.SrcOf(repo).(JobAttempts)
	if !ok || sha == "" {
		return nil
	}
	owner, name, _ := strings.Cut(repo, "/")
	attempts, err := src.JobAttempts(ctx, owner, name, sha)
	if err != nil {
		return nil
	}
	var out []mergequeue.Failure
	reads := 0
	for _, a := range newestAttempts(attempts) {
		switch {
		case a.Status != codehost.RunFinished:
			return nil
		case a.Result == codehost.RunPassed, a.Skipped:
			continue
		case reads == trainFailureReads:
			out = append(out, mergequeue.Failure{Job: a.Job})
			continue
		}
		reads++
		out = append(out, r.trainJobFailures(ctx, repo, owner, name, a, known)...)
	}
	return out
}

// trainJobFailures are failed job attempt a's failures (TrainFailures).
func (r *Router) trainJobFailures(ctx context.Context, repo, owner, name string, a codehost.JobAttempt, known []dispatch.FlakyKnown) []mergequeue.Failure {
	var out []mergequeue.Failure
	add := func(test, file string) {
		out = append(out, mergequeue.Failure{Job: a.Job, Test: test, File: events.SafeRepoFile(file), KnownFlaky: knownFlakyTest(known, a.Job, test)})
	}
	tests, named, found := r.savedFailedTests(ctx, repo, a.ID)
	if found {
		for _, t := range tests {
			add(t, "")
		}
	} else {
		got, runner, err := r.readAttempt(ctx, repo, owner, name, a.ID, false)
		if err != nil {
			return []mergequeue.Failure{{Job: a.Job}}
		}
		if len(got) == 0 {
			r.keepFailedTests(ctx, repo, a.ID, got, runner)
			return []mergequeue.Failure{{Job: a.Job, MachineLost: runner}}
		}
		_, named = r.keepFailedTests(ctx, repo, a.ID, got, runner)
		for _, t := range got {
			if u := flakyUnitName(t.Name); u != "" && !slices.ContainsFunc(out, func(f mergequeue.Failure) bool { return f.Test == u }) {
				add(u, t.Path)
			}
		}
	}
	if !named || len(out) == 0 {
		out = append(out, mergequeue.Failure{Job: a.Job}) // more may have failed
	}
	return out
}

// knownFlakyTest says whether known names test of job as flaky lately: the
// same job, with the test named (a job known flaky without its tests
// doesn't make every test in it flaky).
func knownFlakyTest(known []dispatch.FlakyKnown, job, test string) bool {
	return slices.ContainsFunc(known, func(k dispatch.FlakyKnown) bool {
		return k.Job == job && slices.Contains(k.Tests, test)
	})
}

// RerunTrainFailed runs the failed jobs of merge train commit sha of repo
// again, as a reported flake's are (rerunCommitFailed: only finished
// first-attempt runs whose steps failed, none when any run of the commit
// was run again before, a refusal noted where the others are), and says
// whether the code host started any. The train's saved move from testing
// to landing is already the once-only claim, so nothing more is asked
// first. It needs no setting: it runs only on Mergepace's own train branch.
func (r *Router) RerunTrainFailed(ctx context.Context, repo, sha string) bool {
	if r == nil || sha == "" {
		return false
	}
	res, _ := r.rerunCommitFailed(ctx, repo, sha, func() bool { return true }, nil)
	return res == FlakyRerunStarted
}
