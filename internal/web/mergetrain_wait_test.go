package web

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/codehosttest"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/mergequeue"
	"github.com/mergepace/mergepace/internal/store"
)

// A train whose last CI event came while CI still read as running lands
// with the next check of one of its pull requests, with no other event on
// its branch (#410).
func TestTrainReadsCIAgainWithTheNextCheck(t *testing.T) {
	t.Parallel()
	app, ops, mem, _ := trainSite(t)
	ready(app, 1, 2)
	trainCIEvent(t, app, 1) // CI still reads as running
	ops.mu.Lock()
	ops.ciState = github.ChecksPassing
	ops.mu.Unlock()
	ready(app, 3) // not in the train: nothing to read
	if landed, _ := ops.got(); len(landed) != 0 {
		t.Fatalf("a check of a pull request outside the train landed %v", landed)
	}
	ready(app, 1)
	if landed, _ := ops.got(); !slices.Equal(landed, []int{1, 2}) {
		t.Fatalf("merged %v, want 1, 2", landed)
	}
	if got := mem.endedWhy(); len(got) == 0 || got[0] != "#1 landed" {
		t.Errorf("ended %v, want #1 landed", got)
	}
}

// realCITrain is trainOpsFake reading CI as the server does.
type realCITrain struct {
	*trainOpsFake
	s *Server
}

func (o realCITrain) ci(ctx context.Context, repo, base, sha string) (string, string, error) {
	return serverTrainOps{o.s}.ci(ctx, repo, base, sha)
}

// A train whose checks are all green, where only an app's empty check
// suite is left, is checked again exactly when that suite stops counting,
// and is then read as green (#410).
func TestTrainWaitsOutAnEmptySuite(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 23, 0, 34, 38, 0, time.UTC)
	now := t0.Add(8 * time.Minute)
	app, h, _, _ := emptySuiteSite(t, func() time.Time { return now }, func() time.Time { return t0 })
	h.statuses = `{"state":"success","total_count":0}`
	f := codehosttest.NewFake()
	f.AddRepo("r1", "acme/app")
	ops := realCITrain{&trainOpsFake{f: f, on: true, base: trainSHA("ba5e")}, app}
	mem := &memTrains{next: 1, run: &store.MergeTrain{
		Number: 1, State: store.MergeTrainTesting, Branch: "mergepace/train/1", BaseBranch: "main",
		Base: trainSHA("ba5e"), Head: "abc123",
		Pulls:   []store.MergeTrainPull{{PR: 42, Head: "abc123" + strings.Repeat("0", 34), After: "abc123"}},
		Started: t0, Updated: t0,
	}}
	st := app.train()
	st.ops, st.store, st.host, st.ciDelay = ops, mem, f, 0

	trainCIEvent(t, app, 1)
	if got := mem.endedWhy(); len(got) != 0 {
		t.Fatalf("ended %v while the empty suite still counts", got)
	}
	q := app.queue()
	q.mu.Lock()
	j, ok := q.due[checkKey("acme/app", 42)]
	q.mu.Unlock()
	if want := t0.Add(10 * time.Minute); !ok || !j.at.Equal(want) {
		t.Fatalf("its pull request's check is queued for %v (%v), want %v", j.at, ok, want)
	}

	now = t0.Add(10*time.Minute + time.Second)
	if state, _, err := ops.ci(context.Background(), "acme/app", "main", "abc123"); err != nil || state != github.ChecksPassing {
		t.Fatalf("CI on the train then reads %q (%v), want passing", state, err)
	}
}

// The running train moves on the pull requests in it and those told to wait
// for it, and no other: only those aren't stuck while it runs.
func TestTrainMovesItsPullRequests(t *testing.T) {
	t.Parallel()
	run := mergequeue.Running{Number: 7, Branch: "mergepace/train/7", Pulls: []mergequeue.TrainPull{{Number: 1}, {Number: 2}}}
	for name, c := range map[string]struct {
		ans  mergeAnswer
		want bool
	}{
		"in it":           {mergeAnswer{PR: 1}, true},
		"waits for it":    {mergeAnswer{PR: 3, mergeHeld: waitsTrainWhy(run)}, true},
		"waits for other": {mergeAnswer{PR: 3, mergeHeld: "Waiting: a question on #4 needs an answer."}, false},
		"not held":        {mergeAnswer{PR: 3}, false},
	} {
		if got := trainMoves(run, c.ans); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}
