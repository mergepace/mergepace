package store

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/savework"
)

// A branch's last push is kept per repository (any case) with its
// numbered branches; an older push never replaces a newer one, a deleted
// branch is forgotten and pushes older than BranchPushKeep go (#4220).
func TestBranchPushes(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 11, 24, 21, 0, 0, 0, time.UTC)
	const b = "fix/4220-slug"
	if got, err := db.BranchPushes(ctx, "acme/app", b); err != nil || len(got) != 0 {
		t.Fatalf("nothing saved yet: %v %v", got, err)
	}
	for _, p := range []struct {
		repo, branch string
		at           time.Time
	}{
		{"acme/app", "old", t0.Add(-91 * 24 * time.Hour)}, // goes on the next save
		{"Acme/App", b, t0},
		{"acme/app", b, t0.Add(-time.Hour)}, // older: kept as t0
		{"acme/app", b + "-2", t0.Add(time.Minute)},
		{"acme/app", b + "-x", t0},   // not a numbered branch
		{"acme/app", b + "x", t0},    // another branch
		{"acme/app", "fix/4220", t0}, // shorter
		{"acme/other", b + "-3", t0}, // another repository
	} {
		if err := db.SaveBranchPush(ctx, p.repo, p.branch, p.at); err != nil {
			t.Fatal(err)
		}
	}
	want := map[string]time.Time{b: t0, b + "-2": t0.Add(time.Minute)}
	if got, err := db.BranchPushes(ctx, "ACME/app", b); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("pushes = %v %v, want %v", got, err, want)
	}
	if got, _ := db.BranchPushes(ctx, "acme/app", "old"); len(got) != 0 {
		t.Errorf("a push older than BranchPushKeep was kept: %v", got)
	}
	if err := db.DropBranchPush(ctx, "Acme/App", b); err != nil {
		t.Fatal(err)
	}
	want = map[string]time.Time{b + "-2": t0.Add(time.Minute)}
	if got, _ := db.BranchPushes(ctx, "acme/app", b); !reflect.DeepEqual(got, want) {
		t.Fatalf("after the branch was deleted: %v, want %v", got, want)
	}
	if err := db.SaveBranchPush(ctx, "", b, t0); err == nil {
		t.Error("a push without its repository was saved")
	}
}

// A pull request's tries are kept per repository (any case), read back as
// saved; saved again for the same head they never loosen, a new head
// replaces them, a merged or closed pull request's go, and a repository
// keeps at most MaxBranchTries rows, none older than BranchTriesKeep
// (#4706).
func TestBranchTries(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 11, 27, 4, 0, 0, 0, time.UTC)
	if got, err := db.BranchTries(ctx, "acme/app"); err != nil || len(got) != 0 {
		t.Fatalf("nothing saved yet: %v %v", got, err)
	}
	gaveUp := BranchTry{PR: 7, Head: "h1", Tries: 1, Done: true, GaveUp: true, First: t0}
	if err := db.SaveBranchTry(ctx, "Acme/App", gaveUp, t0); err != nil {
		t.Fatal(err)
	}
	// Another copy's older view of the same head: nothing loosens.
	if err := db.SaveBranchTry(ctx, "acme/app", BranchTry{PR: 7, Head: "h1", Tries: 0, Next: t0.Add(time.Minute), First: t0.Add(time.Hour)}, t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	retry := BranchTry{PR: 8, Head: "h2", Tries: 2, Next: t0.Add(2 * time.Minute), First: t0.Add(-time.Hour)}
	if err := db.SaveBranchTry(ctx, "acme/app", retry, t0); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveBranchTry(ctx, "acme/other", gaveUp, t0); err != nil {
		t.Fatal(err)
	}
	want := []BranchTry{{PR: 7, Head: "h1", Tries: 1, Next: t0.Add(time.Minute), Done: true, GaveUp: true, First: t0}, retry}
	if got, err := db.BranchTries(ctx, "ACME/app"); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("tries = %+v %v, want %+v", got, err, want)
	}
	// A new head replaces the pull request's tries.
	moved := BranchTry{PR: 7, Head: "h3", Tries: 1, Next: t0.Add(3 * time.Hour), First: t0.Add(2 * time.Hour)}
	if err := db.SaveBranchTry(ctx, "acme/app", moved, t0.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got, _ := db.BranchTries(ctx, "acme/app"); !reflect.DeepEqual(got, []BranchTry{moved, retry}) {
		t.Fatalf("after a new head: %+v", got)
	}
	if err := db.DropBranchTries(ctx, "Acme/App", []int{7, 99}); err != nil {
		t.Fatal(err)
	}
	if got, _ := db.BranchTries(ctx, "acme/app"); !reflect.DeepEqual(got, []BranchTry{retry}) {
		t.Fatalf("after pull request 7 closed: %+v", got)
	}
	if got, _ := db.BranchTries(ctx, "acme/other"); len(got) != 1 {
		t.Errorf("another repository's tries went: %+v", got)
	}
	// Bounded: the newest MaxBranchTries stay, and rows older than
	// BranchTriesKeep go on the next save.
	later := t0.Add(BranchTriesKeep + time.Hour)
	for i := 0; i < MaxBranchTries+2; i++ {
		if err := db.SaveBranchTry(ctx, "acme/app", BranchTry{PR: 1000 + i, Head: "h", Tries: 1, First: later}, later.Add(time.Duration(i)*time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	got, err := db.BranchTries(ctx, "acme/app")
	if err != nil || len(got) != MaxBranchTries {
		t.Fatalf("kept %d tries (%v), want %d", len(got), err, MaxBranchTries)
	}
	if got[0].PR != 1000+MaxBranchTries+1 || got[len(got)-1].PR != 1002 {
		t.Errorf("kept pull requests %d to %d, want the newest saved", got[0].PR, got[len(got)-1].PR)
	}
	if err := db.SaveBranchTry(ctx, "acme/app", BranchTry{PR: 1, Head: "h"}, t0); err == nil {
		t.Error("a try without its first try's time was saved")
	}
}

// PushesUnder lists the pushes under a prefix made before a time, the oldest
// first: of one repository (any case), or of every one, bounded (#1471).
func TestPushesUnder(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 27, 21, 0, 0, 0, time.UTC)
	for _, p := range []savework.Push{
		{Repo: "acme/app", Branch: "p_/new", At: t0},
		{Repo: "Acme/App", Branch: "p_/old", At: t0.Add(-2 * time.Hour)},
		{Repo: "acme/web", Branch: "p_/web", At: t0.Add(-time.Hour)},
		{Repo: "acme/app", Branch: "px/other", At: t0.Add(-time.Hour)}, // "_" stands for itself
		{Repo: "acme/app", Branch: "x/p_/in", At: t0.Add(-time.Hour)},
	} {
		if err := db.SaveBranchPush(ctx, p.Repo, p.Branch, p.At); err != nil {
			t.Fatal(err)
		}
	}
	old := savework.Push{Repo: "acme/app", Branch: "p_/old", At: t0.Add(-2 * time.Hour)}
	web := savework.Push{Repo: "acme/web", Branch: "p_/web", At: t0.Add(-time.Hour)}
	for _, tc := range []struct {
		repo string
		most int
		want []savework.Push
	}{{"", 10, []savework.Push{old, web}}, {"ACME/app", 10, []savework.Push{old}}, {"", 1, []savework.Push{old}}, {"acme/none", 10, nil}} {
		got, err := db.PushesUnder(ctx, tc.repo, "p_/", t0, tc.most)
		if err != nil || len(got) != len(tc.want) || len(got) > 0 && !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%q, at most %d: %+v %v, want %+v", tc.repo, tc.most, got, err, tc.want)
		}
	}
}
