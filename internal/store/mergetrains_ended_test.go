package store

import (
	"context"
	"slices"
	"testing"
	"time"
)

// Ended trains read back with their why, their pull requests and how long
// they ran; running ones and older ones don't (#5872).
func TestEndedMergeTrains(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	stale := t0.Add(-6 * time.Hour)
	pulls := []MergeTrainPull{{PR: 3, Head: "h3"}, {PR: 4, Head: "h4"}}
	run := func(why string, at time.Time) {
		n, ok, err := db.StartMergeTrain(ctx, "acme/app", at, stale)
		if err != nil || !ok {
			t.Fatalf("start: %v %v", ok, err)
		}
		if err := db.SaveMergeTrain(ctx, "acme/app", MergeTrain{Number: n, State: MergeTrainTesting, Pulls: pulls}, at); err != nil {
			t.Fatal(err)
		}
		if err := db.EndMergeTrain(ctx, "acme/app", n, why, at.Add(6*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	run(MergeTrainLanded, t0.Add(-48*time.Hour))
	run("red", t0)
	run(MergeTrainLanded, t0.Add(time.Hour))
	if _, ok, err := db.StartMergeTrain(ctx, "acme/app", t0.Add(3*time.Hour), stale); !ok || err != nil {
		t.Fatal("a running train must not stop the read")
	}
	got, err := db.EndedMergeTrains(ctx, "ACME/app", t0.Add(-24*time.Hour))
	if err != nil || len(got) != 2 {
		t.Fatalf("ended since a day ago: %+v %v", got, err)
	}
	if got[0].Number != 3 || got[0].Why != MergeTrainLanded || got[0].Pulls != 2 || len(got[0].Numbers) != 2 || got[0].Numbers[0] != 3 || got[0].Numbers[1] != 4 || got[0].Ended.Sub(got[0].Started) != 6*time.Minute {
		t.Errorf("newest: %+v", got[0])
	}
	if got[1].Why != "red" {
		t.Errorf("older: %+v", got[1])
	}
	if other, err := db.EndedMergeTrains(ctx, "acme/other", t0.Add(-24*time.Hour)); err != nil || len(other) != 0 {
		t.Errorf("another repository's trains: %+v %v", other, err)
	}
}

// A train that ended because required checks never ran on it pauses trains
// (#418): saved with the checks' names and its base commit, which follows
// carried pushes, until a newer train starts. Only a testing train ends so,
// once, so a train another copy lands or ended isn't touched.
func TestMergeTrainPause(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	at := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	start := func(state string) int {
		t.Helper()
		n, ok, err := db.StartMergeTrain(ctx, "acme/app", at, at.Add(-time.Hour))
		if err != nil || !ok {
			t.Fatalf("start: %v %v", ok, err)
		}
		if err := db.SaveMergeTrain(ctx, "acme/app", MergeTrain{Number: n, State: state, BaseBranch: "main", Base: "c1", Pulls: []MergeTrainPull{{PR: 3, Head: "h3"}}}, at); err != nil {
			t.Fatal(err)
		}
		return n
	}
	paused := func() (MergeTrainPause, bool) {
		t.Helper()
		p, ok, err := db.MergeTrainPaused(ctx, "ACME/app")
		if err != nil {
			t.Fatal(err)
		}
		return p, ok
	}
	if p, ok := paused(); ok {
		t.Fatalf("paused with no train: %+v", p)
	}

	n := start(MergeTrainLanding)
	if ok, err := db.EndMergeTrainMissing(ctx, "acme/app", n, []string{"cla"}, at); ok || err != nil {
		t.Fatalf("ended a train that is landing: %v %v", ok, err)
	}
	if err := db.EndMergeTrain(ctx, "acme/app", n, MergeTrainLanded, at); err != nil {
		t.Fatal(err)
	}

	n = start(MergeTrainTesting)
	if ok, err := db.EndMergeTrainMissing(ctx, "Acme/app", n, []string{"cla", "title"}, at); !ok || err != nil {
		t.Fatalf("end: %v %v", ok, err)
	}
	if ok, err := db.EndMergeTrainMissing(ctx, "acme/app", n, []string{"other"}, at); ok || err != nil {
		t.Fatalf("ended twice: %v %v", ok, err)
	}
	p, ok := paused()
	if !ok || p.Number != n || !slices.Equal(p.Checks, []string{"cla", "title"}) || p.Base != "c1" || p.BaseBranch != "main" {
		t.Fatalf("pause %+v %v", p, ok)
	}
	if err := db.MoveMergeTrainPause(ctx, "acme/app", "c0", "c9"); err != nil {
		t.Fatal(err)
	}
	if p, _ := paused(); p.Base != "c1" {
		t.Fatalf("a push from another commit moved the base to %q", p.Base)
	}
	if err := db.MoveMergeTrainPause(ctx, "acme/app", "c1", "c2"); err != nil {
		t.Fatal(err)
	}
	if p, _ := paused(); p.Base != "c2" {
		t.Fatalf("base %q, want c2", p.Base)
	}

	n = start(MergeTrainTesting)
	if p, ok := paused(); ok {
		t.Fatalf("still paused with a newer train: %+v", p)
	}
	if err := db.EndMergeTrain(ctx, "acme/app", n, "red", at); err != nil {
		t.Fatal(err)
	}
	if p, ok := paused(); ok {
		t.Fatalf("paused by a red train: %+v", p)
	}
}
