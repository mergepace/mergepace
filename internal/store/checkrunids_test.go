package store

import (
	"context"
	"testing"
	"time"
)

// The check run made on a commit is kept per repository (any case) and
// commit, replaced by the next save and forgotten on request; rows nobody
// saved for checkRunIDsKeep go when a new one is saved (#2011).
func TestCheckRunIDs(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2027, 1, 2, 9, 0, 0, 0, time.UTC)
	if _, ok, err := db.CheckRunIDOf(ctx, "acme/app", "h1"); err != nil || ok {
		t.Fatalf("nothing saved yet: ok %v, err %v", ok, err)
	}
	old := CheckRunID{Repo: "acme/app", Head: "h0", Ref: "9:1", State: "fail", Saved: t0.Add(-checkRunIDsKeep - time.Hour)}
	if err := db.SaveCheckRunID(ctx, old); err != nil {
		t.Fatal(err)
	}
	c := CheckRunID{Repo: "Acme/App", Head: "h1", Ref: "9:7", State: "pending", Saved: t0}
	if err := db.SaveCheckRunID(ctx, c); err != nil {
		t.Fatal(err)
	}
	got, ok, err := db.CheckRunIDOf(ctx, "acme/APP", "h1")
	if err != nil || !ok || got.Ref != "9:7" || got.State != "pending" || !got.Saved.Equal(t0) {
		t.Fatalf("read back: %+v ok %v err %v", got, ok, err)
	}
	if _, ok, _ := db.CheckRunIDOf(ctx, "acme/app", "h2"); ok {
		t.Fatal("another commit has the same run")
	}
	c.Ref, c.State, c.Saved = "9:8", "pass", t0.Add(time.Minute)
	if err := db.SaveCheckRunID(ctx, c); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := db.CheckRunIDOf(ctx, "acme/app", "h1"); got.Ref != "9:8" || got.State != "pass" {
		t.Fatalf("not replaced: %+v", got)
	}
	if _, ok, _ := db.CheckRunIDOf(ctx, "acme/app", "h0"); ok {
		t.Fatal("an old row was kept")
	}
	if err := db.ForgetCheckRunID(ctx, "ACME/app", "h1"); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := db.CheckRunIDOf(ctx, "acme/app", "h1"); ok {
		t.Fatal("forgotten row still read")
	}
}
