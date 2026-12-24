package main

import (
	"context"
	"time"

	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web"
)

// Merge train marks in the database (web.TrainMarkStore, #6452), on the
// merge holds store with the trains themselves, so every server copy builds
// trains from the same ready pull requests and a restart keeps them. Until
// the database is connected every call fails: no pull request joins a train
// then (none runs without the database anyway).

var _ web.TrainMarkStore = mergeHoldsDB{}

// connectedDB is the database conn holds now, or errNoDB without one.
func connectedDB(conn func() *store.DB) (*store.DB, error) {
	if db := conn(); db != nil {
		return db, nil
	}
	return nil, errNoDB
}

// readOnDB runs read on the database conn holds now, or fails with errNoDB.
func readOnDB[T any](conn func() *store.DB, read func(*store.DB) (T, error)) (T, error) {
	db, err := connectedDB(conn)
	if err != nil {
		var none T
		return none, err
	}
	return read(db)
}

func (d mergeHoldsDB) EditTrainMark(ctx context.Context, repo string, pr int, at time.Time, edit func(cur store.TrainMark, found bool) (store.TrainMark, store.TrainMarkEdit)) (store.TrainMark, bool, error) {
	db, err := connectedDB(d.conn)
	if err != nil {
		return store.TrainMark{}, false, err
	}
	return db.EditTrainMark(ctx, repo, pr, at, edit)
}

func (d mergeHoldsDB) TrainMarkOf(ctx context.Context, repo string, pr int) (store.TrainMark, bool, error) {
	db, err := connectedDB(d.conn)
	if err != nil {
		return store.TrainMark{}, false, err
	}
	return db.TrainMarkOf(ctx, repo, pr)
}

func (d mergeHoldsDB) ReadyTrainMarks(ctx context.Context, repo string, readySince time.Time) ([]store.TrainMark, error) {
	db, err := connectedDB(d.conn)
	if err != nil {
		return nil, err
	}
	return db.ReadyTrainMarks(ctx, repo, readySince)
}

func (d mergeHoldsDB) DropTrainMarks(ctx context.Context, repo string, prs []int) error {
	db, err := connectedDB(d.conn)
	if err != nil {
		return err
	}
	return db.DropTrainMarks(ctx, repo, prs)
}
