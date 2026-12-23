package store

import (
	"context"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/mergecount"
)

// Two server copies share one saved read per hold, in any spelling of the
// repository's name; reads begun over an hour before a save are deleted, and
// other server facts aren't (#510).
func TestHoldReads(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	hold := time.Date(2026, 12, 23, 13, 26, 0, 123000, time.UTC)
	if r, err := db.HoldRead(ctx, "acme/app"); err != nil || !r.Hold.IsZero() {
		t.Fatalf("nothing saved: %+v, %v", r, err)
	}
	if err := db.SetServerFact(ctx, FactRotationFinished, ServerFact{Value: "x", At: hold.Add(-48 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	reads := 0
	read := func(context.Context, time.Time) ([]mergecount.Merge, bool, error) {
		reads++
		return []mergecount.Merge{{PR: 7, At: hold}}, true, nil
	}
	now := hold.Add(mergecount.Settle)
	if done, err := mergecount.Run(ctx, db, read, "Acme/App", hold, now); !done || err != nil {
		t.Fatalf("done %v, err %v", done, err)
	}
	if done, err := mergecount.Run(ctx, db, read, "acme/app", hold, now); done || err != nil || reads != 1 {
		t.Fatalf("the other copy: done %v, err %v, %d reads", done, err, reads)
	}
	r, err := db.HoldRead(ctx, "acme/APP")
	if err != nil || !r.Ends(hold) || r.Ends(hold.Add(time.Microsecond)) || len(r.Merges) != 1 || r.Merges[0].PR != 7 {
		t.Fatalf("saved %+v, %v", r, err)
	}

	later := hold.Add(2 * time.Hour)
	if done, err := mergecount.Run(ctx, db, read, "acme/other", later, later.Add(mergecount.Settle)); !done || err != nil {
		t.Fatalf("done %v, err %v", done, err)
	}
	if r, err := db.HoldRead(ctx, "acme/app"); err != nil || !r.Hold.IsZero() {
		t.Fatalf("an old read was kept: %+v, %v", r, err)
	}
	if _, ok, err := db.ServerFact(ctx, FactRotationFinished); !ok || err != nil {
		t.Fatalf("another fact was deleted: %v, %v", ok, err)
	}
	if err := db.SetServerFact(ctx, holdReadFact+"acme/app", ServerFact{Value: "{", At: hold}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.HoldRead(ctx, "acme/app"); err == nil {
		t.Fatal("a damaged read gave no error")
	}
}
