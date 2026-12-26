package store

import (
	"context"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/alreadydone"
)

var _ alreadydone.Store = (*DB)(nil)

// An already-done claim is kept per repository and task (any case), read
// by any copy, decided once and only while it is the pending claim it was
// read as, replaced by a later claim (its verdict dropped), and ended only
// when made at or before the end (#64).
func TestDoneClaims(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)
	read := func() []alreadydone.Claim {
		t.Helper()
		got, err := db.DoneClaims(ctx, "ACME/app", 10)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	c := alreadydone.Claim{Repo: "acme/App", Task: "#64", Agent: "octo/builder-a", StartID: "s-00000000a1",
		Why: "done by #12", Proof: []string{"a_test.go", "#12"}, At: t0, State: alreadydone.Pending}
	if err := db.SaveDoneClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	got := read()
	if len(got) != 1 || got[0].Task != "#64" || got[0].Agent != "octo/builder-a" || got[0].StartID != "s-00000000a1" ||
		len(got[0].Proof) != 2 || got[0].Proof[1] != "#12" || !got[0].At.Equal(t0) || got[0].State != alreadydone.Pending {
		t.Fatalf("saved = %+v", got)
	}
	d := got[0]
	d.State, d.Reviewer, d.ReviewerStart, d.Verdict, d.DecidedAt = alreadydone.Done, "octo/reviewer-b", "s-00000000b2", "it holds", t0.Add(time.Hour)
	if ok, err := db.DecideDoneClaim(ctx, d); err != nil || !ok {
		t.Fatalf("DecideDoneClaim = %v, %v", ok, err)
	}
	if ok, err := db.DecideDoneClaim(ctx, d); err != nil || ok {
		t.Fatalf("a second verdict = %v, %v; want not taken", ok, err)
	}
	if got := read(); got[0].State != alreadydone.Done || got[0].Verdict != "it holds" || got[0].Reviewer != "octo/reviewer-b" || !got[0].DecidedAt.Equal(t0.Add(time.Hour)) {
		t.Fatalf("decided = %+v", got[0])
	}
	// A later claim replaces it and drops the verdict; the old one's
	// verdict can't land on it.
	c.At = t0.Add(2 * time.Hour)
	if err := db.SaveDoneClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	if got := read(); len(got) != 1 || got[0].State != alreadydone.Pending || got[0].Verdict != "" || !got[0].DecidedAt.IsZero() {
		t.Fatalf("replaced = %+v", got)
	}
	d.State = alreadydone.NotDone
	if ok, err := db.DecideDoneClaim(ctx, d); err != nil || ok {
		t.Fatalf("a verdict on a replaced claim = %v, %v; want not taken", ok, err)
	}
	// Ended only through its own time.
	if err := db.EndDoneClaim(ctx, "acme/app", "#64", t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got := read(); len(got) != 1 {
		t.Fatalf("an older end removed the newer claim: %+v", got)
	}
	if err := db.EndDoneClaim(ctx, "acme/app", "#64", c.At); err != nil {
		t.Fatal(err)
	}
	if got := read(); len(got) != 0 {
		t.Fatalf("after the end = %+v", got)
	}
	// Claims older than Keep go with the next save.
	old := c
	old.Task, old.At = "#1", t0
	if err := db.SaveDoneClaim(ctx, old); err != nil {
		t.Fatal(err)
	}
	c.At = t0.Add(alreadydone.Keep)
	if err := db.SaveDoneClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	if got := read(); len(got) != 1 || got[0].Task != "#64" {
		t.Fatalf("an old claim was kept: %+v", got)
	}
}
