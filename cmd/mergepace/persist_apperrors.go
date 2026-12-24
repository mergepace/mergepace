package main

import (
	"context"
	"time"

	"github.com/mergepace/mergepace/internal/apperrors"
	"github.com/mergepace/mergepace/internal/store"
)

// Errors from a team's own app (#569) are kept in the database: each kind
// and its counts (store.DB.SaveAppErrors), and the signed requests already
// counted, in the task webhook's table (store.DB.FirstAppErrorRequest). So
// two server copies count each error once and make one kind, and a restart
// keeps them. They share the task webhook's store, which the web server
// already has (web.Server.TaskHooks); until the database is connected every
// call fails, and the webhook answers that nothing was counted.

var _ apperrors.Store = taskHooksDB{}

func (d taskHooksDB) FirstRequest(ctx context.Context, key, sig string, at, expired time.Time) (bool, error) {
	db, err := connectedDB(d.conn)
	if err != nil {
		return false, err
	}
	return db.FirstAppErrorRequest(ctx, key, sig, at, expired)
}

func (d taskHooksDB) ForgetRequest(ctx context.Context, key, sig string) error {
	db, err := connectedDB(d.conn)
	if err != nil {
		return err
	}
	return db.ForgetAppErrorRequest(ctx, key, sig)
}

func (d taskHooksDB) SaveErrors(ctx context.Context, repo string, reports []apperrors.Report, now time.Time) (int, int, error) {
	db, err := connectedDB(d.conn)
	if err != nil {
		return 0, 0, err
	}
	return db.SaveAppErrors(ctx, repo, reports, now)
}

// AppErrorKinds and AppErrorWatchesAll are what the task's page and the
// Report read of the saved errors and of how each fix turned out.
func (d taskHooksDB) AppErrorKinds(ctx context.Context, repo string, limit int) ([]store.AppErrorKind, error) {
	db, err := connectedDB(d.conn)
	if err != nil {
		return nil, err
	}
	return db.AppErrorKinds(ctx, repo, limit)
}

func (d taskHooksDB) AppErrorWatchesAll(ctx context.Context, repo string) ([]apperrors.Watch, error) {
	db, err := connectedDB(d.conn)
	if err != nil {
		return nil, err
	}
	return db.AppErrorWatchesAll(ctx, repo)
}

// AppErrorsSeen is what the question on Rules estimates from: the saved
// counts of repo's kinds since since.
func (d taskHooksDB) AppErrorsSeen(ctx context.Context, repo string, since time.Time) ([]apperrors.Seen, error) {
	return readOnDB(d.conn, func(db *store.DB) ([]apperrors.Seen, error) {
		return db.AppErrorsSeen(ctx, repo, since)
	})
}
