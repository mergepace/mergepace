package web

import (
	"context"
	"slices"
	"testing"

	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/mergequeue"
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
