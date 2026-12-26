package store

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"testing"
	"time"
)

// One running train per repository: a second start is refused until it
// ends, numbers go up, a saved train reads back as saved, and only one
// copy moves it from testing to landing (#5870).
func TestMergeTrains(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	stale := t0.Add(-6 * time.Hour)
	if _, ok, err := db.MergeTrainRunning(ctx, "acme/app"); ok || err != nil {
		t.Fatalf("nothing running yet: %v %v", ok, err)
	}
	n, ok, err := db.StartMergeTrain(ctx, "Acme/App", t0, stale)
	if err != nil || !ok || n != 1 {
		t.Fatalf("first start: %d %v %v", n, ok, err)
	}
	if _, ok, err := db.StartMergeTrain(ctx, "acme/app", t0, stale); ok || err != nil {
		t.Fatalf("a second train started while one runs: %v %v", ok, err)
	}
	if n, ok, err := db.StartMergeTrain(ctx, "acme/other", t0, stale); !ok || n != 1 || err != nil {
		t.Fatalf("another repository's train: %d %v %v", n, ok, err)
	}
	want := MergeTrain{Number: 1, State: MergeTrainTesting, Branch: "mergepace/train/1", BaseBranch: "main", Base: "b", Head: "h",
		Pulls: []MergeTrainPull{{PR: 3, Head: "h3", After: "a3"}, {PR: 4, Head: "h4", After: "h"}}}
	if err := db.SaveMergeTrain(ctx, "acme/app", want, t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	got, ok, err := db.MergeTrainRunning(ctx, "ACME/app")
	if err != nil || !ok || got.Number != 1 || got.State != want.State || got.Branch != want.Branch || got.BaseBranch != "main" ||
		got.Base != "b" || got.Head != "h" || !slices.Equal(got.Pulls, want.Pulls) || !got.Started.Equal(t0) || !got.Updated.Equal(t0.Add(time.Minute)) {
		t.Fatalf("running %+v %v %v, want %+v", got, ok, err, want)
	}
	if ok, err := db.MoveMergeTrain(ctx, "acme/app", 1, MergeTrainTesting, MergeTrainLanding, t0); !ok || err != nil {
		t.Fatalf("move to landing: %v %v", ok, err)
	}
	if ok, err := db.MoveMergeTrain(ctx, "acme/app", 1, MergeTrainTesting, MergeTrainLanding, t0); ok || err != nil {
		t.Fatalf("a second copy also moved it to landing: %v %v", ok, err)
	}
	if err := db.EndMergeTrain(ctx, "acme/app", 1, "landed", t0); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := db.MergeTrainRunning(ctx, "acme/app"); ok {
		t.Fatal("an ended train still runs")
	}
	if err := db.SaveMergeTrain(ctx, "acme/app", want, t0); !errors.Is(err, ErrMergeTrainEnded) {
		t.Fatalf("saved an ended train: %v", err)
	}
	if n, ok, err := db.StartMergeTrain(ctx, "acme/app", t0, stale); !ok || n != 2 || err != nil {
		t.Fatalf("the next train: %d %v %v, want number 2", n, ok, err)
	}
	// Only a train that ended red counts as failed, and only for the exact
	// head it held.
	if failed, err := db.MergeTrainFailed(ctx, "acme/app", 3, "h3"); failed || err != nil {
		t.Fatalf("a landed train counted as failed: %v %v", failed, err)
	}
	want.Number = 2
	if err := db.SaveMergeTrain(ctx, "acme/app", want, t0); err != nil {
		t.Fatal(err)
	}
	if err := db.EndMergeTrain(ctx, "acme/app", 2, "red", t0); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		pr   int
		head string
		want bool
	}{{3, "h3", true}, {4, "h4", true}, {3, "h4", false}, {5, "h3", false}} {
		if failed, err := db.MergeTrainFailed(ctx, "ACME/app", c.pr, c.head); failed != c.want || err != nil {
			t.Errorf("#%d at %s failed: %v %v, want %v", c.pr, c.head, failed, err, c.want)
		}
	}
}

// A running train nobody saved since the stale time is ended by the next
// start, so a copy that stopped mid-train never keeps trains off.
func TestMergeTrainsStale(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	if _, ok, err := db.StartMergeTrain(ctx, "acme/app", t0, t0.Add(-time.Hour)); !ok || err != nil {
		t.Fatal(ok, err)
	}
	later := t0.Add(7 * time.Hour)
	n, ok, err := db.StartMergeTrain(ctx, "acme/app", later, later.Add(-6*time.Hour))
	if err != nil || !ok || n != 2 {
		t.Fatalf("after a stale train: %d %v %v", n, ok, err)
	}
	var why string
	if err := db.pool.QueryRow(ctx, `SELECT ended_why FROM merge_trains WHERE repo = 'acme/app' AND number = 1`).Scan(&why); err != nil || why != "stale" {
		t.Fatalf("the stale train: %q %v", why, err)
	}
}

// A repository keeps only its newest MaxEndedMergeTrains ended trains.
func TestMergeTrainsBounded(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	for i := 0; i < MaxEndedMergeTrains+3; i++ {
		n, ok, err := db.StartMergeTrain(ctx, "acme/app", t0, t0.Add(-time.Hour))
		if err != nil || !ok {
			t.Fatal(err)
		}
		if err := db.EndMergeTrain(ctx, "acme/app", n, "landed", t0); err != nil {
			t.Fatal(err)
		}
	}
	var count, low int
	if err := db.pool.QueryRow(ctx, `SELECT count(*), min(number) FROM merge_trains WHERE repo = 'acme/app'`).Scan(&count, &low); err != nil {
		t.Fatal(err)
	}
	if count > MaxEndedMergeTrains+1 || low < 3 {
		t.Fatalf("kept %d trains from #%d, want at most %d", count, low, MaxEndedMergeTrains+1)
	}
}

// A retry keeps the commits its failed first run tested (#6271), saved
// with it both when the split moves on (NextMergeTrain) and when the retry
// is built (SaveMergeTrain), so a restart decides "flaky" from what is
// saved. A train saved without them reads as "" (not the same commits).
func TestMergeTrainRetryCommitsSaved(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	n, ok, err := db.StartMergeTrain(ctx, "acme/app", t0, t0.Add(-6*time.Hour))
	if err != nil || !ok {
		t.Fatalf("start: %d %v %v", n, ok, err)
	}
	one := MergeTrain{Number: n, State: MergeTrainTesting, Branch: "mergepace/train/1", BaseBranch: "main", Base: "b1", Head: "h",
		Pulls: []MergeTrainPull{{PR: 1, Head: "h1", After: "h"}}}
	if err := db.SaveMergeTrain(ctx, "acme/app", one, t0); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := db.MergeTrainRunning(ctx, "acme/app"); got.RetryBase != "" || got.RetryHead != "" {
		t.Fatalf("a train saved without them: %+v", got)
	}
	next := MergeTrain{BaseBranch: "main", SplitOf: n, RetryCheck: "test", RetryBase: "b1", RetryHead: "h1",
		Halves: [][]MergeTrainPull{{{PR: 1, Head: "h1"}}}}
	m, err := db.NextMergeTrain(ctx, "acme/app", n, "split", next, t0.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	got, ok, err := db.MergeTrainRunning(ctx, "acme/app")
	if err != nil || !ok || got.Number != m || got.RetryCheck != "test" || got.RetryBase != "b1" || got.RetryHead != "h1" {
		t.Fatalf("the retry as saved: %+v %v %v", got, ok, err)
	}
	// Built: saved again with them, on a new base.
	got.State, got.Branch, got.Base, got.Head = MergeTrainTesting, "mergepace/train/2", "b2", "h2"
	got.Pulls, got.Halves = []MergeTrainPull{{PR: 1, Head: "h1", After: "h2"}}, nil
	if err := db.SaveMergeTrain(ctx, "acme/app", got, t0.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	again, _, _ := db.MergeTrainRunning(ctx, "acme/app")
	if again.Base != "b2" || again.RetryBase != "b1" || again.RetryHead != "h1" || again.RetryCheck != "test" {
		t.Fatalf("the built retry as saved: %+v", again)
	}
}

// A red train's split is saved with the train (#5871): the next half
// starts in the same transaction that ends the red train, with the halves
// still to test, the retry check, the blamed pull requests and the train
// the split began with, so a restart (a read from the database, nothing in
// memory) carries on from them. Moving on a train that already ended (another
// copy did) is refused and starts nothing.
func TestMergeTrainSplitSaved(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	n, ok, err := db.StartMergeTrain(ctx, "acme/app", t0, t0.Add(-6*time.Hour))
	if err != nil || !ok {
		t.Fatalf("start: %d %v %v", n, ok, err)
	}
	red := MergeTrain{Number: n, State: MergeTrainTesting, Branch: "mergepace/train/1", BaseBranch: "main", Base: "b", Head: "h",
		Pulls: []MergeTrainPull{{PR: 1, Head: "h1", After: "a1"}, {PR: 2, Head: "h2", After: "a2"}, {PR: 3, Head: "h3", After: "h"}}}
	if err := db.SaveMergeTrain(ctx, "acme/app", red, t0); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := db.MergeTrainRunning(ctx, "acme/app"); !got.SplitStarted.IsZero() {
		t.Errorf("a train that isn't a part has a split's start: %v", got.SplitStarted)
	}
	next := MergeTrain{BaseBranch: "main", SplitOf: n, RetryCheck: "test",
		Halves: [][]MergeTrainPull{{{PR: 1, Head: "h1"}, {PR: 2, Head: "h2"}}, {{PR: 3, Head: "h3"}}},
		Blamed: []MergeTrainBlamed{{PR: 9, Head: "h9", Check: "lint"}}}
	m, err := db.NextMergeTrain(ctx, "acme/app", n, "split", next, t0.Add(time.Minute))
	if err != nil || m != n+1 {
		t.Fatalf("next: %d %v, want %d", m, err, n+1)
	}
	// What a restart reads.
	got, ok, err := db.MergeTrainRunning(ctx, "acme/app")
	if err != nil || !ok || got.Number != m || got.State != MergeTrainBuilding || got.BaseBranch != "main" || got.SplitOf != n ||
		got.RetryCheck != "test" || len(got.Halves) != 2 || !slices.Equal(got.Halves[0], next.Halves[0]) || !slices.Equal(got.Halves[1], next.Halves[1]) ||
		!slices.Equal(got.Blamed, next.Blamed) || len(got.Pulls) != 0 || !got.Started.Equal(t0.Add(time.Minute)) || !got.SplitStarted.Equal(t0) {
		t.Fatalf("running after the split: %+v %v %v", got, ok, err)
	}
	if failed, _ := db.MergeTrainFailed(ctx, "acme/app", 1, "h1"); failed {
		t.Error("a train that split counts as failed for its pull requests")
	}
	// The half is built and saved: its halves change with it.
	got.State, got.Branch, got.Head = MergeTrainTesting, "mergepace/train/2", "h12"
	got.Pulls, got.Halves = []MergeTrainPull{{PR: 1, Head: "h1", After: "x"}, {PR: 2, Head: "h2", After: "h12"}}, got.Halves[1:]
	got.RetryCheck = ""
	if err := db.SaveMergeTrain(ctx, "acme/app", got, t0.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	again, _, _ := db.MergeTrainRunning(ctx, "acme/app")
	if len(again.Halves) != 1 || again.Halves[0][0].PR != 3 || again.RetryCheck != "" || len(again.Pulls) != 2 || again.SplitOf != n || !again.SplitStarted.Equal(t0) {
		t.Fatalf("saved half %+v", again)
	}
	// A copy that read the red train late can't move it on again.
	if _, err := db.NextMergeTrain(ctx, "acme/app", n, "split", next, t0); !errors.Is(err, ErrMergeTrainEnded) {
		t.Fatalf("moved on an ended train: %v", err)
	}
	if cur, _, _ := db.MergeTrainRunning(ctx, "acme/app"); cur.Number != m {
		t.Fatalf("running %d, want %d", cur.Number, m)
	}
}

// A pull request a train left out is saved at its head with the failing
// check or the conflict's words, newest first; a newer leaving of the same
// pull request replaces it; leavings from before the stale time are
// dropped on the next save and not read; each repository keeps its own
// (#5975).
func TestMergeTrainLeft(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	if got, err := db.MergeTrainLeftOut(ctx, "acme/app", t0.Add(-time.Hour)); len(got) != 0 || err != nil {
		t.Fatalf("nothing left out yet: %v %v", got, err)
	}
	if err := db.SaveMergeTrainLeft(ctx, "acme/app", MergeTrainLeft{PR: 0, Head: "h"}, t0); err == nil {
		t.Error("saved a leaving with no pull request")
	}
	old := MergeTrainLeft{PR: 7, Head: "h7", Check: "test", Why: "failed in train: test", At: t0.Add(-48 * time.Hour)}
	if err := db.SaveMergeTrainLeft(ctx, "Acme/App", old, t0.Add(-72*time.Hour)); err != nil {
		t.Fatal(err)
	}
	failed := MergeTrainLeft{PR: 3, Head: "h3", Check: "test", Why: "failed in train: test", At: t0}
	conflict := MergeTrainLeft{PR: 4, Head: "h4", Why: "conflicts with #3 in the train", At: t0.Add(time.Minute)}
	for _, l := range []MergeTrainLeft{failed, conflict} {
		if err := db.SaveMergeTrainLeft(ctx, "acme/app", l, t0.Add(-24*time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.SaveMergeTrainLeft(ctx, "acme/other", MergeTrainLeft{PR: 3, Head: "x", Why: "conflicts with the base branch", At: t0}, t0.Add(-24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	got, err := db.MergeTrainLeftOut(ctx, "ACME/app", t0.Add(-72*time.Hour))
	if err != nil || !slices.Equal(got, []MergeTrainLeft{conflict, failed}) {
		t.Fatalf("left out %+v %v, want #4 then #3 (#7 dropped as stale)", got, err)
	}
	// #3 leaves again at a new head: one row, the newest.
	again := MergeTrainLeft{PR: 3, Head: "h3b", Why: "conflicts with #4 in the train", At: t0.Add(2 * time.Minute)}
	if err := db.SaveMergeTrainLeft(ctx, "acme/app", again, t0.Add(-24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got, err := db.MergeTrainLeftOut(ctx, "acme/app", t0.Add(-time.Hour)); err != nil || !slices.Equal(got, []MergeTrainLeft{again, conflict}) {
		t.Fatalf("left out %+v %v, want #3 at its new head, then #4", got, err)
	}
	if got, err := db.MergeTrainLeftOut(ctx, "acme/app", t0.Add(90*time.Second)); err != nil || !slices.Equal(got, []MergeTrainLeft{again}) {
		t.Fatalf("left out since %v: %+v %v", t0.Add(90*time.Second), got, err)
	}
}

// A repository keeps its newest MaxMergeTrainLeft leavings.
func TestMergeTrainLeftCapped(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	for i := 1; i <= MaxMergeTrainLeft+2; i++ {
		if err := db.SaveMergeTrainLeft(ctx, "acme/app", MergeTrainLeft{PR: i, Head: "h", Why: "w", At: t0.Add(time.Duration(i) * time.Second)}, t0.Add(-time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	got, err := db.MergeTrainLeftOut(ctx, "acme/app", t0.Add(-time.Hour))
	if err != nil || len(got) != MaxMergeTrainLeft || got[0].PR != MaxMergeTrainLeft+2 || got[len(got)-1].PR != 3 {
		t.Fatalf("kept %d (%v), want the newest %d", len(got), err, MaxMergeTrainLeft)
	}
}

// A guarded save (MergeTrain.If, #5981) applies only while the train is
// still in the state and with the halves the copy read: a pull request
// another copy took out of a half is never written back, and nothing
// changes. A train that ended stays ErrMergeTrainEnded.
func TestMergeTrainGuardedSave(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	n, ok, err := db.StartMergeTrain(ctx, "acme/app", t0, t0.Add(-6*time.Hour))
	if err != nil || !ok {
		t.Fatalf("start: %d %v %v", n, ok, err)
	}
	both := [][]MergeTrainPull{{{PR: 1, Head: "h1"}}, {{PR: 2, Head: "h2"}, {PR: 3, Head: "h3"}}}
	split := MergeTrain{Number: n, State: MergeTrainBuilding, BaseBranch: "main", SplitOf: 9, Halves: both}
	if err := db.SaveMergeTrain(ctx, "acme/app", split, t0); err != nil {
		t.Fatal(err)
	}
	// One copy takes #3 out of the waiting half, guarded on what it read.
	trimmed := split
	trimmed.Halves = [][]MergeTrainPull{both[0], {{PR: 2, Head: "h2"}}}
	trimmed.If = &MergeTrainIf{State: MergeTrainBuilding, Halves: both}
	if err := db.SaveMergeTrain(ctx, "acme/app", trimmed, t0.Add(time.Minute)); err != nil {
		t.Fatalf("the trim: %v", err)
	}
	// The copy building the first half read it before: its save would
	// write #3 back, so it is refused.
	built := MergeTrain{Number: n, State: MergeTrainTesting, Branch: "mergepace/train/1", BaseBranch: "main", Base: "b", Head: "h",
		Pulls: []MergeTrainPull{{PR: 1, Head: "h1", After: "h"}}, Halves: both[1:], SplitOf: 9,
		If: &MergeTrainIf{State: MergeTrainBuilding, Halves: both}}
	if err := db.SaveMergeTrain(ctx, "acme/app", built, t0.Add(2*time.Minute)); !errors.Is(err, ErrMergeTrainMoved) {
		t.Fatalf("a stale save: %v, want ErrMergeTrainMoved", err)
	}
	// Nor does a guard on another state apply.
	wrong := trimmed
	wrong.If = &MergeTrainIf{State: MergeTrainLanding, Halves: trimmed.Halves}
	if err := db.SaveMergeTrain(ctx, "acme/app", wrong, t0.Add(2*time.Minute)); !errors.Is(err, ErrMergeTrainMoved) {
		t.Fatalf("a save guarded on another state: %v, want ErrMergeTrainMoved", err)
	}
	got, _, _ := db.MergeTrainRunning(ctx, "acme/app")
	if got.State != MergeTrainBuilding || len(got.Halves) != 2 || !slices.Equal(got.Halves[1], trimmed.Halves[1]) {
		t.Fatalf("after the refused saves: %+v", got)
	}
	// Built again on what is saved now, it applies.
	built.Halves = trimmed.Halves[1:]
	built.If = &MergeTrainIf{State: MergeTrainBuilding, Halves: trimmed.Halves}
	if err := db.SaveMergeTrain(ctx, "acme/app", built, t0.Add(3*time.Minute)); err != nil {
		t.Fatalf("a save on what is saved now: %v", err)
	}
	if ok, err := db.MoveMergeTrain(ctx, "acme/app", n, MergeTrainTesting, MergeTrainLanding, t0.Add(4*time.Minute)); !ok || err != nil {
		t.Fatalf("move: %v %v", ok, err)
	}
	// Moving the split on is guarded the same way: a stale read ends
	// nothing and starts nothing.
	next := MergeTrain{BaseBranch: "main", SplitOf: 9, Halves: both[1:], If: &MergeTrainIf{State: MergeTrainLanding, Halves: both[1:]}}
	if _, err := db.NextMergeTrain(ctx, "acme/app", n, "landed", next, t0.Add(5*time.Minute)); !errors.Is(err, ErrMergeTrainMoved) {
		t.Fatalf("a stale next: %v, want ErrMergeTrainMoved", err)
	}
	if cur, _, _ := db.MergeTrainRunning(ctx, "acme/app"); cur.Number != n || cur.State != MergeTrainLanding {
		t.Fatalf("after a stale next: %+v", cur)
	}
	next.Halves, next.If.Halves = built.Halves, built.Halves
	m, err := db.NextMergeTrain(ctx, "acme/app", n, "landed", next, t0.Add(5*time.Minute))
	if err != nil || m != n+1 {
		t.Fatalf("next: %d %v", m, err)
	}
	// The ended train: guarded or not, it has ended.
	built.If = nil
	if err := db.SaveMergeTrain(ctx, "acme/app", built, t0.Add(6*time.Minute)); !errors.Is(err, ErrMergeTrainEnded) {
		t.Fatalf("an ended train: %v", err)
	}
	built.If = &MergeTrainIf{State: MergeTrainLanding, Halves: built.Halves}
	if err := db.SaveMergeTrain(ctx, "acme/app", built, t0.Add(6*time.Minute)); !errors.Is(err, ErrMergeTrainEnded) {
		t.Fatalf("an ended train, guarded: %v", err)
	}
}

// A train run again once (#1169) is saved with RanAgain, so a restart
// splits it on a second failure instead of running it again; the next
// half of its split starts without it.
func TestMergeTrainRanAgainSaved(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	n, ok, err := db.StartMergeTrain(ctx, "acme/app", t0, t0.Add(-6*time.Hour))
	if err != nil || !ok {
		t.Fatalf("start: %d %v %v", n, ok, err)
	}
	tr := MergeTrain{Number: n, State: MergeTrainTesting, Branch: "mergepace/train/1", BaseBranch: "main", Base: "b1", Head: "h",
		Pulls: []MergeTrainPull{{PR: 1, Head: "h1", After: "x"}, {PR: 2, Head: "h2", After: "h"}}}
	if err := db.SaveMergeTrain(ctx, "acme/app", tr, t0); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := db.MergeTrainRunning(ctx, "acme/app"); got.RanAgain {
		t.Fatalf("a train not run again reads as run again: %+v", got)
	}
	tr.RanAgain = true
	tr.If = &MergeTrainIf{State: MergeTrainTesting}
	if err := db.SaveMergeTrain(ctx, "acme/app", tr, t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	got, ok, err := db.MergeTrainRunning(ctx, "acme/app")
	if err != nil || !ok || !got.RanAgain || got.State != MergeTrainTesting {
		t.Fatalf("run again, as saved: %+v %v %v", got, ok, err)
	}
	m, err := db.NextMergeTrain(ctx, "acme/app", n, "split", MergeTrain{BaseBranch: "main", SplitOf: n, RanAgain: true,
		Halves: [][]MergeTrainPull{{{PR: 1, Head: "h1"}}, {{PR: 2, Head: "h2"}}}}, t0.Add(2*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if half, _, _ := db.MergeTrainRunning(ctx, "acme/app"); half.Number != m || half.RanAgain {
		t.Fatalf("the next half starts run again: %+v", half)
	}
}

// stackOf is repo's running trains: the one on the base branch, then the
// ones on top of it, as "#n on m".
func stackOf(t *testing.T, db *DB, repo string) []string {
	t.Helper()
	ctx := context.Background()
	first, ok, err := db.MergeTrainRunning(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		return nil
	}
	out := []string{"#" + strconv.Itoa(first.Number) + " on " + strconv.Itoa(first.On)}
	on, err := db.MergeTrainsOn(ctx, repo, first.Number)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range on {
		out = append(out, "#"+strconv.Itoa(m.Number)+" on "+strconv.Itoa(m.On))
	}
	return out
}

// A train on top of another (#1170): one at most on each, only on a train
// that runs; a full landing hands the first's place to the one on it, and
// any other end ends the ones on top, which then read back as ended with it.
func TestMergeTrainsOnTop(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	stale := t0.Add(-6 * time.Hour)
	if _, ok, err := db.StartMergeTrainOn(ctx, "acme/app", 1, t0); ok || err != nil {
		t.Fatalf("a train on one that doesn't run: %v %v", ok, err)
	}
	if n, ok, err := db.StartMergeTrain(ctx, "acme/app", t0, stale); n != 1 || !ok || err != nil {
		t.Fatalf("first: %d %v %v", n, ok, err)
	}
	if n, ok, err := db.StartMergeTrainOn(ctx, "acme/app", 1, t0); n != 2 || !ok || err != nil {
		t.Fatalf("on #1: %d %v %v", n, ok, err)
	}
	if _, ok, err := db.StartMergeTrainOn(ctx, "acme/app", 1, t0); ok || err != nil {
		t.Fatalf("a second train on #1: %v %v", ok, err)
	}
	if n, ok, err := db.StartMergeTrainOn(ctx, "acme/app", 2, t0); n != 3 || !ok || err != nil {
		t.Fatalf("on #2: %d %v %v", n, ok, err)
	}
	if _, ok, err := db.StartMergeTrain(ctx, "acme/app", t0, stale); ok || err != nil {
		t.Fatalf("another train on the base branch: %v %v", ok, err)
	}
	if got := stackOf(t, db, "acme/app"); !slices.Equal(got, []string{"#1 on 0", "#2 on 1", "#3 on 2"}) {
		t.Fatalf("stack %v", got)
	}
	// A save keeps where a train is built.
	if err := db.SaveMergeTrain(ctx, "acme/app", MergeTrain{Number: 2, State: MergeTrainTesting, Head: "h2"}, t0); err != nil {
		t.Fatal(err)
	}
	// #1 lands in full: #2 takes its place, #3 stays on #2.
	if err := db.EndMergeTrain(ctx, "acme/app", 1, MergeTrainLanded, t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if got := stackOf(t, db, "acme/app"); !slices.Equal(got, []string{"#2 on 0", "#3 on 2"}) {
		t.Fatalf("after #1 landed: %v", got)
	}
	// #2 ends red: #3 ends with it.
	if err := db.EndMergeTrain(ctx, "acme/app", 2, "red", t0.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if got := stackOf(t, db, "acme/app"); got != nil {
		t.Fatalf("after #2 ended: %v", got)
	}
	ended, err := db.MergeTrainsEndedOn(ctx, "acme/app", 2)
	if err != nil || len(ended) != 1 || ended[0].Number != 3 {
		t.Fatalf("ended on #2: %+v %v", ended, err)
	}
	if e, _ := db.MergeTrainsEndedOn(ctx, "acme/app", 1); len(e) != 0 {
		t.Errorf("ended on #1, which landed: %+v", e)
	}
}

// A train on top ends with the one under it, however that one ends: a
// split (NextMergeTrain), a missing check, or gone stale; and a pause
// still names the train whose check never ran.
func TestMergeTrainsOnTopEndWithTheFirst(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	t0 := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	stale := t0.Add(-6 * time.Hour)
	for _, how := range []string{"split", "missing", "stale"} {
		t.Run(how, func(t *testing.T) {
			t.Parallel()
			db := testDB(t)
			db.StartMergeTrain(ctx, "acme/app", t0, stale)
			db.SaveMergeTrain(ctx, "acme/app", MergeTrain{Number: 1, State: MergeTrainTesting, BaseBranch: "main", Base: "b", Head: "h1"}, t0)
			if _, ok, err := db.StartMergeTrainOn(ctx, "acme/app", 1, t0.Add(time.Minute)); !ok || err != nil {
				t.Fatalf("on #1: %v %v", ok, err)
			}
			switch how {
			case "split":
				if _, err := db.NextMergeTrain(ctx, "acme/app", 1, "split", MergeTrain{BaseBranch: "main", Halves: [][]MergeTrainPull{{{PR: 1, Head: "x"}}}}, t0.Add(time.Minute)); err != nil {
					t.Fatal(err)
				}
			case "missing":
				if ok, err := db.EndMergeTrainMissing(ctx, "acme/app", 1, []string{"test"}, t0.Add(time.Minute)); !ok || err != nil {
					t.Fatalf("missing: %v %v", ok, err)
				}
				if p, ok, err := db.MergeTrainPaused(ctx, "acme/app"); !ok || err != nil || p.Number != 1 {
					t.Errorf("paused %+v %v %v, want by #1", p, ok, err)
				}
			case "stale":
				if _, _, err := db.StartMergeTrain(ctx, "acme/app", t0.Add(7*time.Hour), t0.Add(30*time.Second)); err != nil {
					t.Fatal(err)
				}
			}
			ended, err := db.MergeTrainsEndedOn(ctx, "acme/app", 1)
			if err != nil || len(ended) != 1 || ended[0].Number != 2 {
				t.Fatalf("ended on #1: %+v %v", ended, err)
			}
		})
	}
}
