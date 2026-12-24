package web

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/codehosttest"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/mergequeue"
	"github.com/mergepace/mergepace/internal/store"
)

// soloSite is a site where #42 is approved and could merge by itself, while
// a train of #1 and #2 built age ago is testing (change may alter it), and
// #42's answer.
func soloSite(t *testing.T, age time.Duration, change func(*store.MergeTrain)) (*Server, *prHost, *memTrains, mergeAnswer) {
	t.Helper()
	app, h := approvedSite(t, true)
	f := codehosttest.NewFake()
	f.AddRepo("r1", "acme/app")
	mem := &memTrains{}
	st := app.train()
	st.ops, st.store, st.host, st.ciDelay = &trainOpsFake{f: f, on: true, base: trainSHA("ba5e"), ciState: github.ChecksPending}, mem, f, 0
	built := app.Now().Add(-age)
	n, ok, err := mem.StartMergeTrain(context.Background(), "acme/app", built, time.Time{})
	if err != nil || !ok {
		t.Fatalf("no train started: %v", err)
	}
	run := store.MergeTrain{Number: n, State: store.MergeTrainTesting, Branch: "mergepace/train/" + itoa(n), BaseBranch: "main", Base: trainSHA("ba5e"), Head: trainSHA("7"), Started: built,
		Pulls: []store.MergeTrainPull{{PR: 1, Head: trainSHA("1"), After: trainSHA("6")}, {PR: 2, Head: trainSHA("2"), After: trainSHA("7")}}}
	if change != nil {
		change(&run)
	}
	if err := mem.SaveMergeTrain(context.Background(), "acme/app", run, app.Now()); err != nil {
		t.Fatal(err)
	}
	ans := mergeAnswer{Repo: "acme/app", PR: 42, Head: "abc123", CI: "passing", base: "main", Decision: mergeAnswerAllowed(), byAgent: true, changesKnown: true, tasks: []string{"claude/x"}}
	return app, h, mem, ans
}

// A pull request that could merge by itself waits while a train tests: a
// merge would move main under the train, whose tests then count for nothing
// (#513). It is ready for the next train and is checked again by itself.
func TestSoloMergeWaitsForTheTrain(t *testing.T) {
	t.Parallel()
	app, h, mem, ans := soloSite(t, 5*time.Minute, nil)
	clear(app.queue().due)
	app.mergeAllowed(context.Background(), ans)
	if got := merges(h); len(got) != 0 {
		t.Fatalf("merged while the train tests: %v", got)
	}
	if got := app.trainReady("acme/app", app.Now()); len(got) != 1 || got[0].Number != 42 {
		t.Fatalf("ready %v, want #42", got)
	}
	job, ok := app.queue().due[checkKey("acme/app", 42)]
	if !ok || job.at.After(app.Now().Add(mergequeue.SoloWait)) {
		t.Fatalf("checked again %v (%v), want within an hour", job.at, ok)
	}

	// The train ends: #42 is checked again now, and merges by itself.
	clear(app.queue().due)
	run, _, _, err := app.trainRunning(context.Background(), "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	app.trainEnd(context.Background(), "acme/app", run, "moved")
	if !queuedPRs(app)[42] {
		t.Fatal("not checked again when the train ended")
	}
	if got := mem.endedWhy(); !slices.Equal(got, []string{"#1 moved"}) {
		t.Fatalf("ended %v", got)
	}
	app.mergeAllowed(context.Background(), ans)
	if got := merges(h); !slices.Equal(got, []string{"PUT squash abc123"}) {
		t.Fatalf("merges after the train: %v", got)
	}
}

// What merges at once although a train runs: the fix for a red main, a
// pull request into another branch, one whose commit a train left out, and
// any once the train is an hour old, or a part's split has no known start.
func TestSoloMergeDoesNotWait(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		age    time.Duration
		change func(*store.MergeTrain)
		ans    func(*mergeAnswer)
		left   bool
	}{
		"the fix for main":    {ans: func(a *mergeAnswer) { a.fixMain = true }},
		"another base":        {ans: func(a *mergeAnswer) { a.base = "release" }},
		"an hour old":         {age: mergequeue.SoloWait},
		"a split not kept":    {change: func(r *store.MergeTrain) { r.SplitOf = 99 }},
		"left out by a train": {left: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			app, h, _, ans := soloSite(t, c.age, c.change)
			if c.ans != nil {
				c.ans(&ans)
			}
			if c.left {
				if _, _, err := app.trainMarkEdit(context.Background(), "acme/app", 42, func(store.TrainMark, bool) (store.TrainMark, store.TrainMarkEdit) {
					return store.TrainMark{Head: "abc123", Left: true}, store.TrainMarkSave
				}); err != nil {
					t.Fatal(err)
				}
			}
			app.mergeAllowed(context.Background(), ans)
			if got := merges(h); !slices.Equal(got, []string{"PUT squash abc123"}) {
				t.Fatalf("merges %v, want #42 at once", got)
			}
		})
	}
}

// While a red train is split, a pull request that could merge by itself
// waits for every part, so main stays put under them and the split finds and
// names the pull request that breaks it (#603).
func TestSoloMergeWaitsWhileATrainIsSplit(t *testing.T) {
	t.Parallel()
	app, ops, mem := trainSplitSite(t, 4)
	ops.breaks = map[int]bool{2: true}
	readyAll(t, app, 1, 2, 3, 4)
	solo := mergeAnswer{Repo: "acme/app", PR: 42, Head: "abc123", base: "main", Decision: mergeAnswerAllowed()}
	parts := 0
	for ; parts < 20; parts++ {
		cur, ok, err := mem.MergeTrainRunning(context.Background(), "acme/app")
		if err != nil {
			t.Fatal(err)
		}
		if !ok {
			break
		}
		if _, waits := waitsForTrain(context.Background(), app, solo); !waits {
			t.Errorf("#42 merges under train #%d (split of #%d)", cur.Number, cur.SplitOf)
		}
		trainCIEvent(t, app, cur.Number)
	}
	if landed, _ := ops.got(); !slices.Equal(landed, []int{1, 3, 4}) || !isLeft(app, 2) {
		t.Fatalf("merged %v (#2 named: %v), want 1, 3 and 4 merged and #2 named; ended %v", landed, isLeft(app, 2), mem.endedWhy())
	}
	if parts < 3 {
		t.Errorf("only %d trains ran, so nothing was split", parts)
	}
	if _, waits := waitsForTrain(context.Background(), app, solo); waits {
		t.Error("#42 still waits after the split")
	}
}

// The hour counts from the split's first train, however new the part that
// tests now is, and the fix for a red main never waits for one (#603).
func TestSoloMergeWaitsAtMostAnHourForASplit(t *testing.T) {
	t.Parallel()
	app, ops, mem := trainSplitSite(t, 4)
	ops.breaks = map[int]bool{2: true}
	readyAll(t, app, 1, 2, 3, 4)
	trainCIEvent(t, app, 1)
	if r := running(t, mem); r.SplitOf != 1 {
		t.Fatalf("not split: %+v", r)
	}
	solo := mergeAnswer{Repo: "acme/app", PR: 42, Head: "abc123", base: "main", Decision: mergeAnswerAllowed()}
	fix := solo
	fix.fixMain = true
	if _, waits := waitsForTrain(context.Background(), app, fix); waits {
		t.Error("the fix for a red main waits for a split")
	}
	for _, c := range []struct {
		age   time.Duration
		waits bool
	}{{mergequeue.SoloWait - 5*time.Minute, true}, {mergequeue.SoloWait, false}} {
		first := app.Now().Add(-c.age)
		mem.mu.Lock()
		mem.started[1] = first
		mem.mu.Unlock()
		until, waits := waitsForTrain(context.Background(), app, solo)
		if waits != c.waits || (waits && until.After(first.Add(mergequeue.SoloWait))) {
			t.Errorf("first train %s old: waits %v until %v, want %v and at most an hour after it", c.age, waits, until, c.waits)
		}
	}
}
