package main

import (
	"context"
	"time"

	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/web"
)

// The flow facts' daily rows (#6464) are saved by the stats worker with
// the other stats rows (stats.FlowStore): its store is the persister's
// database. Until the database is connected the save fails with the stats'
// own words, and the worker tries again on its next refresh.

var _ stats.FlowStore = statsDB{}

func (s statsDB) SaveFlowDays(ctx context.Context, repo string, days []stats.FlowDay, now time.Time) error {
	db, err := s.get()
	if err != nil {
		return err
	}
	return db.SaveFlowDays(ctx, repo, days, now)
}

// The Report reads the saved flow facts (rules 21 and 23, #547) through the
// stats store, usageDB: without this method the web.FlowFactReader check
// fails and the flow rules never show.
var _ web.FlowFactReader = usageDB{}

func (u usageDB) FlowFactDays(ctx context.Context, repos []string, from, to time.Time) ([]stats.FlowDay, error) {
	if db := u.p.conn.Load(); db != nil {
		return db.FlowFactDays(ctx, repos, from, to)
	}
	return nil, web.ErrNoDatabase
}
