package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/duework"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/weakspot/keep"
	"github.com/mergepace/mergepace/internal/weakspot/presses"
	"github.com/mergepace/mergepace/internal/web"
)

// Weak spots (docs/design/weakspots, docs/server-problems.md): where
// Mergepace itself gets in the way. With weak_spots at its defaults nothing
// here runs.

// pressesFor counts refused forms and slow pages when the server's file
// asks for weak spots; nil otherwise.
func pressesFor(cfg config.Config, now func() time.Time) *presses.Counter {
	if !cfg.WeakSpots.On() {
		return nil
	}
	return presses.New(now)
}

// savePresses saves what this server copy counted of the repositories that
// are counted, until ctx ends. A count that can't be saved is dropped.
func savePresses(ctx context.Context, c *presses.Counter, who store.WeakWho, conn func() *store.DB, now func() time.Time, log *slog.Logger) {
	if c == nil {
		return
	}
	c.Run(ctx, func(ctx context.Context, days []presses.Day) {
		db := conn()
		if db == nil {
			return
		}
		repos := make([]string, len(days))
		for i, d := range days {
			repos[i] = d.Repo
		}
		counted, err := db.WeakCounted(ctx, who, repos, now())
		for _, d := range days {
			if err == nil && counted[d.Repo] {
				err = db.AddWeakCounts(ctx, d.Repo, d.Day, version, d.Counts)
			}
		}
		if err != nil {
			log.Warn("weak spots: couldn't save the refused forms and slow pages of the last 5 minutes; they aren't counted", "err", err)
		}
	})
}

// keepWeakSpots registers the daily job (keep.Keeper), until ctx ends. It
// opens tasks only where the server's file asks for them.
func keepWeakSpots(due *duework.Scheduler, app *web.Server, cfg config.Config, conn func() *store.DB, getenv func(string) string, log *slog.Logger) func(context.Context) {
	k := &keep.Keeper{Who: web.WeakWho(cfg), Version: version, Log: log, Now: app.Now,
		Store: func() keep.Store {
			if db := conn(); db != nil {
				return db
			}
			return nil
		},
		Look: func(ctx context.Context, repo string) (keep.Settings, error) { return web.WeakLook(ctx, app, repo) }}
	if cfg.WeakSpots.Tasks {
		if k.Tasks = web.WeakTasks(app, getenv); k.Tasks == nil {
			log.Warn("weak spots open no tasks: they need the GitHub App and " + EnvProblemsRepo + ". Set both and restart Mergepace. Operator › Weak spots still lists them.")
		}
	}
	return keepJob(due, keep.Job, k.Run, log)
}
