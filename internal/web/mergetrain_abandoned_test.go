package web

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/codehosttest"
	"github.com/mergepace/mergepace/internal/mergequeue"
	"github.com/mergepace/mergepace/internal/store"
)

// abandonedTrain leaves a train of acme/app in state, started at at, as a
// server copy that stopped mid-work leaves it (a deploy stops one): its
// branch exists, and one still building was never saved with it.
func abandonedTrain(t *testing.T, mem *memTrains, f *codehosttest.Fake, state string, at time.Time) string {
	t.Helper()
	n, ok, err := mem.StartMergeTrain(context.Background(), "acme/app", at, time.Time{})
	if err != nil || !ok {
		t.Fatalf("no train started: %v", err)
	}
	branch := mergequeue.TrainPrefix + itoa(n)
	if err := f.CreateBranch(context.Background(), "r1", branch, trainSHA("ba5e")); err != nil {
		t.Fatal(err)
	}
	if state != store.MergeTrainBuilding {
		run := store.MergeTrain{Number: n, State: state, Branch: branch, BaseBranch: "main", Base: trainSHA("ba5e"), Head: trainSHA("7"), Started: at,
			Pulls: []store.MergeTrainPull{{PR: 1, Head: trainSHA("1"), After: trainSHA("7")}}}
		if err := mem.SaveMergeTrain(context.Background(), "acme/app", run, at); err != nil {
			t.Fatal(err)
		}
	}
	return branch
}

// A train whose server copy stopped while it built or landed it ends after
// trainAbandonedFor, not hours later: its branch goes, it merges nothing,
// and the pull requests that waited build the next one (#599: a deploy left
// a half-built train that 8 approved pull requests waited for).
func TestTrainAbandonedEnds(t *testing.T) {
	t.Parallel()
	for _, state := range []string{store.MergeTrainBuilding, store.MergeTrainLanding} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			app, ops, mem, f := trainSite(t)
			at := app.Now()
			branch := abandonedTrain(t, mem, f, state, at)

			app.Now = func() time.Time { return at.Add(trainAbandonedFor - time.Second) }
			ready(app, 2)
			if got := mem.endedWhy(); len(got) != 0 {
				t.Fatalf("ended too soon: %v", got)
			}
			app.Now = func() time.Time { return at.Add(trainAbandonedFor) }
			ready(app, 3)
			if got := mem.endedWhy(); !slices.Equal(got, []string{"#1 stale"}) {
				t.Fatalf("ended %v, want #1", got)
			}
			if _, _, ok := f.Branch("r1", branch); ok {
				t.Error("the abandoned train's branch is still there")
			}
			if r := running(t, mem); r.Number != 2 || len(r.Pulls) != 2 {
				t.Errorf("the next train is %+v, want #2 and #3 in it", r)
			}
			if landed, _ := ops.got(); len(landed) != 0 {
				t.Errorf("an abandoned train merged %v", landed)
			}
		})
	}
}

// A train whose CI is running keeps its hours: only its work is short.
func TestTrainTestingIsNotAbandoned(t *testing.T) {
	t.Parallel()
	app, _, mem, f := trainSite(t)
	at := app.Now()
	abandonedTrain(t, mem, f, store.MergeTrainTesting, at)
	app.Now = func() time.Time { return at.Add(trainStaleFor - time.Second) }
	ready(app, 2, 3)
	if got := mem.endedWhy(); len(got) != 0 {
		t.Fatalf("a testing train ended: %v", got)
	}
}

// A pull request that waits for a train being built or landed is checked
// again by itself once that train would be abandoned: no event has to come.
func TestTrainWaiterIsCheckedAgain(t *testing.T) {
	t.Parallel()
	for state, want := range map[string]bool{store.MergeTrainBuilding: true, store.MergeTrainLanding: true, store.MergeTrainTesting: false} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			app, _, mem, f := trainSite(t)
			at := app.Now()
			app.Now = func() time.Time { return at }
			abandonedTrain(t, mem, f, state, at)
			clear(app.queue().due)
			ready(app, 2)
			job, ok := app.queue().due[checkKey("acme/app", 2)]
			if ok != want || (ok && !job.at.Equal(at.Add(trainAbandonedFor))) {
				t.Fatalf("checked again at %v (%v), want %v", job.at, ok, want)
			}
		})
	}
}
