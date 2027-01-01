package store

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/branchclean"
)

// A branch's head keeps the time it was first seen until it moves, and a
// branch the host no longer lists is forgotten (#1647).
func TestLeftoverHeads(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	since, moved, err := db.SeenHead(ctx, "Acme/App", "feat/12-x", "a", t0)
	if err != nil || !since.Equal(t0) || moved {
		t.Fatalf("first seen: %v %v %v", since, moved, err)
	}
	if since, moved, err = db.SeenHead(ctx, "acme/app", "feat/12-x", "a", t0.Add(time.Hour)); err != nil || !since.Equal(t0) || moved {
		t.Fatalf("the same head again: %v %v %v", since, moved, err)
	}
	if since, moved, err = db.SeenHead(ctx, "acme/app", "feat/12-x", "b", t0.Add(2*time.Hour)); err != nil || !since.Equal(t0.Add(2*time.Hour)) || !moved {
		t.Fatalf("a moved head: %v %v %v", since, moved, err)
	}
	if _, _, err := db.SeenHead(ctx, "acme/app", "feat/13-y", "c", t0); err != nil {
		t.Fatal(err)
	}
	if err := db.ForgetBranches(ctx, "acme/app", []string{"feat/13-y"}); err != nil {
		t.Fatal(err)
	}
	if since, moved, err = db.SeenHead(ctx, "acme/app", "feat/12-x", "b", t0.Add(3*time.Hour)); err != nil || !since.Equal(t0.Add(3*time.Hour)) || moved {
		t.Errorf("a forgotten branch is new again: %v %v %v", since, moved, err)
	}
	if since, _, err = db.SeenHead(ctx, "acme/app", "feat/13-y", "c", t0.Add(time.Hour)); err != nil || !since.Equal(t0) {
		t.Errorf("a kept branch lost its time: %v %v", since, err)
	}
	if _, _, err := db.SeenHead(ctx, "acme/app", "", "c", t0); err == nil {
		t.Error("a head without a branch was saved")
	}
}

// The latest look is kept per repository, and an older one never replaces
// it.
func TestLeftoverLooks(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	if _, found, err := db.LeftoverLook(ctx, "acme/app"); err != nil || found {
		t.Fatalf("nothing saved: %v %v", found, err)
	}
	t0 := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	look := branchclean.Look{At: t0, Wait: 7 * 24 * time.Hour, Count: 1, Branches: []branchclean.Leftover{{Branch: "feat/12-x", Head: "a", Task: 12, NeverMerged: branchclean.Yes}}}
	if err := db.SaveLook(ctx, "Acme/App", look); err != nil {
		t.Fatal(err)
	}
	older := branchclean.Look{At: t0.Add(-time.Hour)}
	if err := db.SaveLook(ctx, "acme/app", older); err != nil {
		t.Fatal(err)
	}
	got, found, err := db.LeftoverLook(ctx, "acme/app")
	if err != nil || !found || !reflect.DeepEqual(got, look) {
		t.Errorf("saved look: %+v %v %v, want %+v", got, found, err, look)
	}
}
