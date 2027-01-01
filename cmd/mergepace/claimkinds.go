package main

import (
	"context"
	"time"

	"github.com/mergepace/mergepace/internal/builderkinds"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web"
)

// launcherDB keeps the kinds of work each claim was given
// (store.DB.SaveClaimKinds, #1248), so a renewal answers the same and a
// kind changed later doesn't change work under way: without these, web's
// type assertion fails and the kinds are worked out again on each answer.
var (
	_ builderkinds.Store  = launcherDB{}
	_ web.ClaimKindsStore = launcherDB{}
)

func (l launcherDB) SaveClaimKinds(ctx context.Context, repo, lease string, kinds []builderkinds.Given) error {
	return dbDo(l, func(db *store.DB) error { return db.SaveClaimKinds(ctx, repo, lease, kinds) })
}

func (l launcherDB) ClaimKinds(ctx context.Context, repo, lease string) (kinds []builderkinds.Given, ok bool, err error) {
	err = dbDo(l, func(db *store.DB) error {
		kinds, ok, err = db.ClaimKinds(ctx, repo, lease)
		return err
	})
	return kinds, ok, err
}

// launcherDB counts each kind's tasks sent back, before and since it was on
// for builders (store.DB.BuilderKindResults, #1737), for the Builders panel
// (#1252). Without a database it answers nothing, not an error.
var _ web.BuilderKindResultsReader = launcherDB{}

func (l launcherDB) BuilderKindResults(ctx context.Context, repo string, kinds []stats.BuilderKind, now time.Time) (map[string]stats.BuilderKindResult, error) {
	db := l.conn.Load()
	if db == nil {
		return nil, nil
	}
	return db.BuilderKindResults(ctx, repo, kinds, now)
}
