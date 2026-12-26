package main

import (
	"context"

	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web"
)

// launcherDB reads whether each connection's size was picked, and the
// size read from its runs, for Agents › Change's Automatic (#1362): without
// it, the form's type assertion fails and Automatic isn't offered.
var _ web.TierStater = launcherDB{}

// TierStates is the database's (store.DB.TierStates).
func (l launcherDB) TierStates(ctx context.Context, ids []string) (map[string]store.TierState, error) {
	db, err := l.db()
	if err != nil {
		return nil, err
	}
	return db.TierStates(ctx, ids)
}
