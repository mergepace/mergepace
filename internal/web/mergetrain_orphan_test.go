package web

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/mergequeue"
	"github.com/mergepace/mergepace/internal/store"
)

// A copy that stopped while building or landing a train (a deploy) leaves
// it saved with nobody working on it. It ends once that work must be over,
// not after the hours CI may take, its branch goes, and the pull requests
// waiting build a new train (#602). A train whose CI runs isn't touched.
func TestTrainAbandonedEnds(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		state string
		age   time.Duration
		ends  bool
	}{
		"building, abandoned":  {store.MergeTrainBuilding, trainAbandonedFor, true},
		"building, still busy": {store.MergeTrainBuilding, trainAbandonedFor - time.Minute, false},
		"landing, abandoned":   {store.MergeTrainLanding, trainAbandonedFor, true},
		"landing, still busy":  {store.MergeTrainLanding, trainAbandonedFor - time.Minute, false},
		"testing for hours":    {store.MergeTrainTesting, 5 * time.Hour, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			app, ops, mem, f := trainSite(t)
			at := app.Now()
			app.Now = func() time.Time { return at }
			n, ok, err := mem.StartMergeTrain(ctx, "acme/app", at.Add(-c.age), time.Time{})
			if err != nil || !ok {
				t.Fatalf("no train started: %v", err)
			}
			branch := mergequeue.TrainBranch(n)
			if err := f.CreateBranch(ctx, "r1", branch, trainSHA("ba5e")); err != nil {
				t.Fatal(err)
			}
			if c.state != store.MergeTrainBuilding {
				// Saved with its branch and pull requests by then.
				run := store.MergeTrain{Number: n, State: c.state, Branch: branch, BaseBranch: "main", Base: trainSHA("ba5e"), Head: trainSHA("7"),
					Pulls: []store.MergeTrainPull{{PR: 3, Head: trainSHA("3"), After: trainSHA("7")}}}
				if err := mem.SaveMergeTrain(ctx, "acme/app", run, at.Add(-c.age)); err != nil {
					t.Fatal(err)
				}
			}
			ready(app, 1, 2)
			cur, running, err := mem.MergeTrainRunning(ctx, "acme/app")
			if err != nil || !running {
				t.Fatalf("no train runs: %v", err)
			}
			_, _, kept := f.Branch("r1", branch)
			if !c.ends {
				if cur.Number != n || !kept || len(mem.endedWhy()) != 0 {
					t.Fatalf("train #%d runs, branch kept %v, ended %v: want #%d left alone", cur.Number, kept, mem.endedWhy(), n)
				}
				return
			}
			if !slices.Equal(mem.endedWhy(), []string{"#1 stale"}) || kept {
				t.Fatalf("ended %v, branch kept %v: want #1 stale and no branch", mem.endedWhy(), kept)
			}
			if cur.Number == n || cur.State != store.MergeTrainTesting || len(cur.Pulls) != 2 {
				t.Fatalf("running %+v, want a new train testing #1 and #2", cur)
			}
			if landed, _ := ops.got(); len(landed) != 0 {
				t.Errorf("an abandoned train merged %v", landed)
			}
		})
	}
}
