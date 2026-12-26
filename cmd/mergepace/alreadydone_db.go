package main

import (
	"context"
	"time"

	"github.com/mergepace/mergepace/internal/alreadydone"
	"github.com/mergepace/mergepace/internal/store"
)

// alreadyDoneDB is alreadydone.Store on the database the persister holds
// now (#64); without one each call is an error: release_claim refuses
// reason already_done (the claim is kept), and next_task hands nothing out
// until the claims can be read again (fail closed).
type alreadyDoneDB struct{ conn func() *store.DB }

var _ alreadydone.Store = alreadyDoneDB{}

func (d alreadyDoneDB) SaveDoneClaim(ctx context.Context, c alreadydone.Claim) error {
	db := d.conn()
	if db == nil {
		return errNoDB
	}
	return db.SaveDoneClaim(ctx, c)
}

func (d alreadyDoneDB) DoneClaims(ctx context.Context, repo string, most int) ([]alreadydone.Claim, error) {
	db := d.conn()
	if db == nil {
		return nil, errNoDB
	}
	return db.DoneClaims(ctx, repo, most)
}

func (d alreadyDoneDB) DecideDoneClaim(ctx context.Context, c alreadydone.Claim) (bool, error) {
	db := d.conn()
	if db == nil {
		return false, errNoDB
	}
	return db.DecideDoneClaim(ctx, c)
}

func (d alreadyDoneDB) EndDoneClaim(ctx context.Context, repo, task string, through time.Time) error {
	db := d.conn()
	if db == nil {
		return errNoDB
	}
	return db.EndDoneClaim(ctx, repo, task, through)
}
