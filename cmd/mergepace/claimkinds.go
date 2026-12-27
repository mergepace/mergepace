package main

import (
	"context"

	"github.com/mergepace/mergepace/internal/builderkinds"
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
