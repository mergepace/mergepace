package main

import (
	"context"
	"time"

	"github.com/mergepace/mergepace/internal/helperuse"
	"github.com/mergepace/mergepace/internal/store"
)

// The helper's other uses (docs/design/recovery/README.md, "Other uses of
// the helper"; #274) keep their suggestions and weekly runs in the
// database (helper_uses), so every server copy reads the same waiting
// suggestions and a restart never asks the helper again in the same week.
// Until the database is connected every call fails: nothing is kept and no
// weekly use counts as due (helperuse.Keeper.Due answers the error).
//
// The pages and runs that use it (#159 and the issues after it) take their
// keeper from helperUses.

var _ helperuse.Store = helperUsesDB{}

type helperUsesDB struct{ conn func() *store.DB }

// helperUses is the server's keeper of the helper's suggestions, on the
// database conn holds.
func helperUses(conn func() *store.DB) helperuse.Keeper {
	return helperuse.Keeper{Store: helperUsesDB{conn}}
}

func (h helperUsesDB) SaveSuggestion(ctx context.Context, s helperuse.Suggestion, now time.Time) (helperuse.Suggestion, error) {
	db, err := connectedDB(h.conn)
	if err != nil {
		return helperuse.Suggestion{}, err
	}
	return db.SaveHelperSuggestion(ctx, s, now)
}

func (h helperUsesDB) Suggestions(ctx context.Context, repo string, use helperuse.Use, state helperuse.State, limit int) ([]helperuse.Suggestion, error) {
	db, err := connectedDB(h.conn)
	if err != nil {
		return nil, err
	}
	return db.HelperSuggestions(ctx, repo, use, state, limit)
}

func (h helperUsesDB) DecideSuggestion(ctx context.Context, repo string, id int64, state helperuse.State, by string, now time.Time) (helperuse.Suggestion, error) {
	db, err := connectedDB(h.conn)
	if err != nil {
		return helperuse.Suggestion{}, err
	}
	return db.DecideHelperSuggestion(ctx, repo, id, state, by, now)
}

func (h helperUsesDB) LastRun(ctx context.Context, repo string, use helperuse.Use) (time.Time, bool, error) {
	db, err := connectedDB(h.conn)
	if err != nil {
		return time.Time{}, false, err
	}
	return db.LastHelperRun(ctx, repo, use)
}

func (h helperUsesDB) MarkRun(ctx context.Context, repo string, use helperuse.Use, at time.Time) error {
	db, err := connectedDB(h.conn)
	if err != nil {
		return err
	}
	return db.MarkHelperRun(ctx, repo, use, at)
}
