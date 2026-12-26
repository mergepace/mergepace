package web

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/mergequeue"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/store"
)

// redOpsFake is trainOpsFake that also says what failed on a red train
// (fs) and runs its failed jobs again when canRerun, counting the asks.
type redOpsFake struct {
	*trainOpsFake
	fs       []mergequeue.Failure
	canRerun bool
	reruns   int
}

func (o *redOpsFake) failures(context.Context, string, string) []mergequeue.Failure {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.fs)
}

func (o *redOpsFake) rerun(context.Context, string, string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.reruns++
	return o.canRerun
}

func (o *redOpsFake) asked() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.reruns
}

// redTrainSite is trainSplitSite with every train red on "test", the
// failures fs and a code host that runs jobs again when canRerun.
func redTrainSite(t *testing.T, n int, fs []mergequeue.Failure, canRerun bool) (*Server, *redOpsFake, *memTrains) {
	t.Helper()
	app, ops, mem := trainSplitSite(t, n)
	ops.ciState = github.ChecksFailing
	red := &redOpsFake{trainOpsFake: ops, fs: fs, canRerun: canRerun}
	app.train().ops = red
	return app, red, mem
}

var flakyOnly = []mergequeue.Failure{{Job: "test", Test: "TestA", KnownFlaky: true}, {Job: "lint", MachineLost: true}}

// A train whose failures are only known flaky tests or lost machines runs
// its failed jobs again once, on the same commit, and keeps testing; a
// second failure splits it, also when a restart came between, and never
// runs it again. Its halves start not run again.
func TestTrainRunsAgainOnce(t *testing.T) {
	t.Parallel()
	for _, restart := range []bool{false, true} {
		app, ops, mem := redTrainSite(t, 2, flakyOnly, true)
		readyAll(t, app, 1, 2)
		trainCIEvent(t, app, 1)
		again := running(t, mem)
		if ops.asked() != 1 || again.Number != 1 || again.State != store.MergeTrainTesting || !again.RanAgain || len(again.Pulls) != 2 {
			t.Fatalf("restart %v: after the first failure: %d re-runs, %+v", restart, ops.asked(), again)
		}
		if got := mem.endedWhy(); len(got) != 0 {
			t.Fatalf("restart %v: ended %v while running again", restart, got)
		}
		if restart {
			// Another server, from what is saved.
			app2, ops2, _ := redTrainSite(t, 2, flakyOnly, true)
			app2.train().store = mem
			app, ops = app2, ops2
		}
		trainCIEvent(t, app, 1)
		half := running(t, mem)
		asks := 1 // this server's own ask, before the second failure
		if restart {
			asks = 0
		}
		if ops.asked() != asks {
			t.Errorf("restart %v: asked to run again %d times in all", restart, ops.asked())
		}
		if half.Number != 2 || half.RanAgain || len(half.Pulls) != 1 || half.Pulls[0].PR != 1 {
			t.Fatalf("restart %v: after the second failure: %+v", restart, half)
		}
		if got := mem.endedWhy(); !slices.Equal(got, []string{"#1 split"}) {
			t.Errorf("restart %v: ended %v, want the first split", restart, got)
		}
	}
}

// A failure that isn't only known flaky tests or lost machines, or a code
// host that doesn't run the jobs again, splits the train at once.
func TestTrainSplitsWhenNotRunAgain(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		fs       []mergequeue.Failure
		canRerun bool
		asks     int
	}{
		"one unknown failure":  {append(slices.Clone(flakyOnly), mergequeue.Failure{Job: "test", Test: "TestB"}), true, 0},
		"no failure known":     {nil, true, 0},
		"host can't run again": {flakyOnly, false, 1},
	} {
		app, ops, mem := redTrainSite(t, 2, c.fs, c.canRerun)
		readyAll(t, app, 1, 2)
		trainCIEvent(t, app, 1)
		r := running(t, mem)
		if ops.asked() != c.asks || r.Number != 2 || r.RanAgain {
			t.Errorf("%s: %d asks, running %+v", name, ops.asked(), r)
		}
	}
}

// A red train with one pull request that changes the failed test's file
// tests the others together first, and that one alone after them.
func TestTrainSuspectTestedLast(t *testing.T) {
	t.Parallel()
	fs := []mergequeue.Failure{{Job: "test", Test: "TestF2", File: "f2"}}
	app, _, mem := redTrainSite(t, 4, fs, false)
	readyAll(t, app, 1, 2, 3, 4)
	trainCIEvent(t, app, 1)
	r := running(t, mem)
	var prs []int
	for _, p := range r.Pulls {
		prs = append(prs, p.PR)
	}
	if !slices.Equal(prs, []int{1, 3, 4}) || len(r.Halves) != 1 || len(r.Halves[0]) != 1 || r.Halves[0][0].PR != 2 {
		t.Fatalf("after the red train: testing %v, then %+v; want 1, 3 and 4, then 2 alone", prs, r.Halves)
	}
}

// fakeJobsSource is a code host's job attempts, failed tests and CI runs
// for one commit, with re-runs counted.
type fakeJobsSource struct {
	mu       sync.Mutex
	attempts []codehost.JobAttempt
	tests    map[int64][]events.FailedTest
	lost     map[int64]bool
	runs     []codehost.Run
	refuse   bool
	reran    []string
}

func (f *fakeJobsSource) JobAttempts(context.Context, string, string, string) ([]codehost.JobAttempt, error) {
	return f.attempts, nil
}

func (f *fakeJobsSource) FailedTests(context.Context, string, string, int64) ([]string, error) {
	return nil, nil
}

func (f *fakeJobsSource) FailedAttempt(_ context.Context, _, _ string, id int64) ([]events.FailedTest, bool, error) {
	return f.tests[id], f.lost[id], nil
}

func (f *fakeJobsSource) CICommitRuns(context.Context, string, string, string, int) ([]codehost.Run, error) {
	return f.runs, nil
}

func (f *fakeJobsSource) RerunCI(_ context.Context, _, id string) (codehost.RerunResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.refuse {
		return codehost.RerunNotAllowed, nil
	}
	f.reran = append(f.reran, id)
	return codehost.RerunStarted, nil
}

var (
	_ route.JobAttempts      = (*fakeJobsSource)(nil)
	_ route.JobAttemptRunner = (*fakeJobsSource)(nil)
	_ route.MainRerunner     = (*fakeJobsSource)(nil)
)

// The failures of a red train's commit: each job whose newest attempt
// failed, once per test with its file (only a plain repository path) and
// whether it is known flaky, a job without tests whose runner was lost,
// and nothing for a job that passed on its newest attempt or Mergepace's
// own check. A job still running makes them unknown.
func TestTrainRedFailures(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 26, 6, 0, 0, 0, time.UTC)
	fail := codehost.JobAttempt{Status: codehost.RunFinished, Result: codehost.RunFailed, Failure: codehost.FailureTests}
	pass := codehost.JobAttempt{Status: codehost.RunFinished, Result: codehost.RunPassed}
	job := func(a codehost.JobAttempt, id int64, name string, started time.Time) codehost.JobAttempt {
		a.ID, a.Job, a.Started = id, name, started
		return a
	}
	src := &fakeJobsSource{
		attempts: []codehost.JobAttempt{
			job(fail, 1, "test", at),
			job(fail, 2, "lint", at),
			job(fail, 3, "e2e", at), job(pass, 4, "e2e", at.Add(time.Minute)), // passed when run again
			job(fail, 5, route.OwnCheck, at),
		},
		tests: map[int64][]events.FailedTest{1: {{Name: "TestA", Path: "web/a_test.go"}, {Name: "TestB", Path: "/etc/passwd"}}},
		lost:  map[int64]bool{2: true},
	}
	known := []dispatch.FlakyKnown{{Job: "test", Tests: []string{"TestA"}}, {Job: "lint"}}
	got := trainRedFailures(context.Background(), src, "acme/app", "c1", known)
	want := []mergequeue.Failure{
		{Job: "test", Test: "TestA", File: "web/a_test.go", KnownFlaky: true},
		{Job: "test", Test: "TestB"},
		{Job: "lint", MachineLost: true},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("failures %+v, want %+v", got, want)
	}
	src.attempts = append(src.attempts, codehost.JobAttempt{ID: 6, Job: "slow", Status: codehost.RunRunning})
	if got := trainRedFailures(context.Background(), src, "acme/app", "c1", known); got != nil {
		t.Errorf("a job still running: %+v, want none known", got)
	}
	if got := trainRedFailures(context.Background(), struct{}{}, "acme/app", "c1", known); got != nil {
		t.Errorf("a host without job attempts: %+v", got)
	}
}

// Running a train's failed jobs again asks for each finished failed CI run
// of its commit; a run already on its second attempt, a refusal or none
// failed says no.
func TestTrainRerunFailed(t *testing.T) {
	t.Parallel()
	run := func(id string, res codehost.RunResult, attempt int) codehost.Run {
		return codehost.Run{ID: id, SHA: "c1", Status: codehost.RunFinished, Result: res, Failure: codehost.FailureTests, Attempt: attempt}
	}
	src := &fakeJobsSource{runs: []codehost.Run{run("r1", codehost.RunFailed, 1), run("r2", codehost.RunPassed, 1), run("r3", codehost.RunFailed, 1)}}
	if !trainRerunFailed(context.Background(), src, "acme/app", "c1") || !slices.Equal(src.reran, []string{"r1", "r3"}) {
		t.Fatalf("re-ran %v, want r1 and r3", src.reran)
	}
	for name, s := range map[string]*fakeJobsSource{
		"run again before": {runs: []codehost.Run{run("r1", codehost.RunFailed, 2)}},
		"refused":          {runs: []codehost.Run{run("r1", codehost.RunFailed, 1)}, refuse: true},
		"none failed":      {runs: []codehost.Run{run("r1", codehost.RunPassed, 1)}},
	} {
		if trainRerunFailed(context.Background(), s, "acme/app", "c1") {
			t.Errorf("%s: started a re-run", name)
		}
	}
	if trainRerunFailed(context.Background(), struct{}{}, "acme/app", "c1") {
		t.Error("a host that can't run jobs again started a re-run")
	}
}
