package main

import (
	"context"
	"time"

	"github.com/mergepace/mergepace/internal/apperrors"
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
