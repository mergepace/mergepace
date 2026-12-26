package route

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/mergequeue"
)

// trainRouter is a router whose code host has job attempts for commit
// trainSHA, the tests each failed attempt names and whether its runner
// was lost, with saved failed tests in q.
const trainSHA = "c1c1c1c1c1c1"

func trainRouter(t *testing.T, attempts []codehost.JobAttempt, failed map[int64][]events.FailedTest, runner map[int64]bool) (*Router, *quarantineSrc, *memQuarantine) {
	t.Helper()
	f := baseFake()
	src := &quarantineSrc{fake: f, attempts: map[string][]codehost.JobAttempt{trainSHA: attempts}, failed: failed, runner: runner}
	q := &memQuarantine{}
	r := newRouter(t, f)
	r.Src, r.Quarantine = src, q
	return r, src, q
}

// The failures of a red train's commit: each job whose newest attempt
// failed, once per test with its file (only a plain repository path) and
// whether it is known flaky, a job without tests whose runner was lost,
// and nothing for a job that passed on its newest attempt or Mergepace's
// own check. What was read is saved, and a second read of the same
// attempts asks the code host nothing. A job still running makes them
// unknown.
func TestTrainFailures(t *testing.T) {
	t.Parallel()
	r, src, q := trainRouter(t,
		[]codehost.JobAttempt{
			at(0, 1, "test", "failure"),
			at(0, 2, "lint", "failure"),
			at(0, 3, "e2e", "failure"), at(1, 4, "e2e", "success"), // passed when run again
			at(0, 5, OwnCheck, "failure"),
		},
		map[int64][]events.FailedTest{1: {{Name: "TestA", Path: "web/a_test.go"}, {Name: "TestB", Path: "/etc/passwd"}}},
		map[int64]bool{2: true})
	known := []dispatch.FlakyKnown{{Job: "test", Tests: []string{"TestA"}}, {Job: "lint"}}
	got := r.TrainFailures(context.Background(), "acme/app", trainSHA, known)
	want := []mergequeue.Failure{
		{Job: "test", Test: "TestA", File: "web/a_test.go", KnownFlaky: true},
		{Job: "test", Test: "TestB"},
		{Job: "lint", MachineLost: true},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("failures %+v, want %+v", got, want)
	}
	if tests, named, found, _ := q.FailedTests(context.Background(), "acme/app", 1); !found || !named || !slices.Equal(tests, []string{"TestA", "TestB"}) {
		t.Errorf("saved %v named %v found %v, want TestA and TestB", tests, named, found)
	}
	// Read again from what was saved: names only, and a job that named no
	// test is no longer known as a lost machine (fail closed: it splits).
	reads := src.failedReads
	again := r.TrainFailures(context.Background(), "acme/app", trainSHA, known)
	if src.failedReads != reads {
		t.Errorf("read the failed attempts again: %d reads, want %d", src.failedReads, reads)
	}
	want = []mergequeue.Failure{{Job: "test", Test: "TestA", KnownFlaky: true}, {Job: "test", Test: "TestB"}, {Job: "lint"}}
	if !slices.Equal(again, want) {
		t.Errorf("from what was saved %+v, want %+v", again, want)
	}
	src.attempts[trainSHA] = append(src.attempts[trainSHA], codehost.JobAttempt{ID: 6, Job: "slow", Status: codehost.RunRunning, Started: time.Date(2026, 11, 16, 10, 0, 0, 0, time.UTC)})
	if got := r.TrainFailures(context.Background(), "acme/app", trainSHA, known); got != nil {
		t.Errorf("a job still running: %+v, want none known", got)
	}
	plain := newRouter(t, baseFake())
	if got := plain.TrainFailures(context.Background(), "acme/app", trainSHA, known); got != nil {
		t.Errorf("a host without job attempts: %+v", got)
	}
}

// A job whose list of tests isn't whole (the host cut it) also gets a
// failure with nothing known, so its known flaky tests never run the train
// again.
func TestTrainFailuresCutListIsNotKnown(t *testing.T) {
	t.Parallel()
	var tests []events.FailedTest
	for range dispatch.FailedTestsCut {
		tests = append(tests, events.FailedTest{Name: "TestA"})
	}
	r, _, _ := trainRouter(t, []codehost.JobAttempt{at(0, 1, "test", "failure")}, map[int64][]events.FailedTest{1: tests}, nil)
	got := r.TrainFailures(context.Background(), "acme/app", trainSHA, []dispatch.FlakyKnown{{Job: "test", Tests: []string{"TestA"}}})
	if mergequeue.RunAgain(got) || !slices.Contains(got, mergequeue.Failure{Job: "test"}) {
		t.Fatalf("failures %+v: want one with nothing known, and no run again", got)
	}
}

// Running a train's failed jobs again asks for each finished first-attempt
// failed CI run of its commit, as a reported flake's re-run does, with no
// setting; a run already on its second attempt, a refusal (noted as the
// other re-runs' refusals are) or none failed says no.
func TestRerunTrainFailed(t *testing.T) {
	t.Parallel()
	r, f := flakyRouter(t, false, flakyRun(1, "failure", 1), flakyRun(2, "success", 1), flakyRun(3, "failure", 1))
	if !r.RerunTrainFailed(context.Background(), "acme/app", rerunSHA) || !slices.Equal(f.ids(), []int64{1, 3}) {
		t.Fatalf("re-ran %v, want 1 and 3", f.ids())
	}
	for name, runs := range map[string][]codehost.Run{
		"run again before": {flakyRun(1, "failure", 2)},
		"none failed":      {flakyRun(1, "success", 1)},
	} {
		r, f := flakyRouter(t, false, runs...)
		if r.RerunTrainFailed(context.Background(), "acme/app", rerunSHA) || len(f.ids()) != 0 {
			t.Errorf("%s: re-ran %v", name, f.ids())
		}
	}
	r, f = flakyRouter(t, false, flakyRun(1, "failure", 1), flakyRun(2, "failure", 1))
	f.result = codehost.RerunNotAllowed
	notes := noteRerunsTo(r)
	if r.RerunTrainFailed(context.Background(), "acme/app", rerunSHA) || len(f.ids()) != 1 {
		t.Errorf("refused: re-ran %v, want one ask and no", f.ids())
	}
	if got := notes(); len(got) != 1 || !got[0].refused {
		t.Errorf("refusal noted %+v, want one refusal", got)
	}
	if newRouter(t, baseFake()).RerunTrainFailed(context.Background(), "acme/app", rerunSHA) {
		t.Error("a host that can't run jobs again started a re-run")
	}
}
