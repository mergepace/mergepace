package web

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/mergequeue"
	"github.com/mergepace/mergepace/internal/store"
)

// A pull request that could merge by itself waits while a train is being
// built, before its base branch is saved, and is checked again soon.
func TestSoloMergeWaitsWhileATrainIsBuilt(t *testing.T) {
	t.Parallel()
	app, h, mem, ans := soloSite(t, 2*time.Second, func(r *store.MergeTrain) {
		*r = store.MergeTrain{Number: r.Number, State: store.MergeTrainBuilding, Started: r.Started}
	})
	clear(app.queue().due)
	app.mergeAllowed(context.Background(), ans)
	if got := merges(h); len(got) != 0 {
		t.Fatalf("merged while a train is being built: %v", got)
	}
	job, ok := app.queue().due[checkKey("acme/app", 42)]
	if !ok || job.at.After(app.Now().Add(trainBuildingWait)) {
		t.Fatalf("checked again %v (%v), want within %s", job.at, ok, trainBuildingWait)
	}
	fix := ans
	fix.fixMain = true
	if _, waits := waitsForTrain(context.Background(), app, fix); waits {
		t.Error("the fix for a red main waits for a train being built")
	}

	// The build failed: it merges by itself.
	if err := mem.EndMergeTrain(context.Background(), "acme/app", 1, "not_built", app.Now()); err != nil {
		t.Fatal(err)
	}
	app.mergeAllowed(context.Background(), ans)
	if got := merges(h); !slices.Equal(got, []string{"PUT squash abc123"}) {
		t.Fatalf("merges after the build: %v", got)
	}
}

// movingOps is a site whose base branch moves right after its first read, as
// when a merge already on its way lands while the train is built.
type movingOps struct {
	*trainOpsFake
	moved bool
}

func (o *movingOps) baseHead(ctx context.Context, repo, branch string) (string, error) {
	head, err := o.trainOpsFake.baseHead(ctx, repo, branch)
	if !o.moved {
		o.moved = true
		o.mu.Lock()
		o.base = trainSHA("da7a")
		o.mu.Unlock()
	}
	return head, err
}

// A train whose base branch moved while it was built ends at once, its
// branch deleted, and its pull requests build a new one on the new base.
func TestTrainEndsWhenItsBaseMovedDuringTheBuild(t *testing.T) {
	t.Parallel()
	app, ops, mem, f := trainSite(t)
	app.train().ops = &movingOps{trainOpsFake: ops}
	marks := func() {
		st := app.train()
		st.mu.Lock()
		defer st.mu.Unlock()
		for _, n := range []int{1, 2} {
			st.marks.Put(checkKey("acme/app", n), trainMark{head: trainSHA(itoa(n)), ready: app.Now()})
		}
	}
	marks()
	clear(app.queue().due)
	if app.trainBuild(context.Background(), "acme/app", "main") {
		t.Fatal("a train was kept though its base branch moved")
	}
	if got := mem.endedWhy(); !slices.Equal(got, []string{"#1 moved"}) {
		t.Fatalf("ended %v", got)
	}
	if _, _, ok := f.Branch("r1", mergequeue.TrainBranch(1)); ok {
		t.Error("the ended train's branch is still there")
	}
	if got := queuedPRs(app); !got[1] || !got[2] {
		t.Fatalf("checked again %v, want #1 and #2", got)
	}
	marks()
	if !app.trainBuild(context.Background(), "acme/app", "main") {
		t.Fatal("no new train on the new base")
	}
	if r := running(t, mem); r.Base != trainSHA("da7a") || r.State != store.MergeTrainTesting {
		t.Fatalf("the new train: %+v", r)
	}
}
