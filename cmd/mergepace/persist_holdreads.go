package main

import (
	"context"
	"time"

	"github.com/mergepace/mergepace/internal/mergecount"
)

// The reads that end a merge hold after a missed update (mergecount.Store,
// #510), on the merge holds store with the holds themselves. Until the
// database is connected every call fails: nothing is read and merges stay
// held (fail closed).

var _ mergecount.Store = mergeHoldsDB{}

func (d mergeHoldsDB) HoldRead(ctx context.Context, repo string) (mergecount.Read, error) {
	db, err := connectedDB(d.conn)
	if err != nil {
		return mergecount.Read{}, err
	}
	return db.HoldRead(ctx, repo)
}

func (d mergeHoldsDB) EditHoldRead(ctx context.Context, repo string, now time.Time, edit mergecount.Edit) (mergecount.Read, error) {
	db, err := connectedDB(d.conn)
	if err != nil {
		return mergecount.Read{}, err
	}
	return db.EditHoldRead(ctx, repo, now, edit)
}
