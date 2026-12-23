package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/mergecount"
)

// The wired server keeps the reads that end a merge hold with the holds
// (#510): before the database is up every call fails, so nothing is read
// and merges stay held; with it, a restart sees the read made before.
func TestHoldReadsWiredToTheDatabase(t *testing.T) {
	url := freshDB(t)
	p, _, app := newPersister(t, url)
	useDatabase(app, p)
	st, ok := app.MergeHolds.(mergecount.Store)
	if !ok {
		t.Fatal("MergeHolds doesn't keep the reads")
	}
	ctx := context.Background()
	hold := time.Now().Truncate(time.Microsecond)
	reads := 0
	read := func(context.Context, time.Time) ([]mergecount.Merge, bool, error) { reads++; return nil, true, nil }
	now := hold.Add(mergecount.Settle)
	keep := func(cur mergecount.Read) (mergecount.Read, bool) { return cur, true }
	if _, err := st.EditHoldRead(ctx, "acme/app", now, keep); !errors.Is(err, errNoDB) {
		t.Fatalf("save before the database is up: %v, want errNoDB", err)
	}
	if ended, err := mergecount.Run(ctx, st, read, "acme/app", hold, now); ended || !errors.Is(err, errNoDB) || reads != 0 {
		t.Fatalf("before the database is up: ended %v, err %v, %d reads", ended, err, reads)
	}
	p.conn.Store(p.db)
	if ended, err := mergecount.Run(ctx, st, read, "acme/app", hold, now); !ended || err != nil {
		t.Fatalf("ended %v, err %v", ended, err)
	}
	p2, _, app2 := newPersister(t, url)
	useDatabase(app2, p2)
	p2.conn.Store(p2.db)
	if r, err := app2.MergeHolds.(mergecount.Store).HoldRead(ctx, "acme/app"); err != nil || !r.Ends(hold) {
		t.Fatalf("after a restart: %+v, %v", r, err)
	}
}
