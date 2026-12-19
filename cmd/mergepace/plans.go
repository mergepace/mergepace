package main

import (
	"context"
	"log/slog"
	"strings"

	"github.com/mergepace/mergepace/internal/integration/plans"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web"
)

// EnvPlansProvider names the registered plan provider a shared server
// sells plans through (#91). Unset: none, and nothing about plans appears.
const EnvPlansProvider = "MERGEPACE_PLANS_PROVIDER"

// plansFrom is the server's plan provider when the host named a registered
// one (a wrong name is logged plainly and leaves plans off).
func plansFrom(getenv func(string) string, keeper *persister, log *slog.Logger) web.Plans {
	kind := strings.TrimSpace(getenv(EnvPlansProvider))
	if kind == "" || keeper == nil {
		return web.Plans{}
	}
	p, ok := plans.Registry.Lookup(kind)
	if !ok {
		log.Warn("plans: off: " + EnvPlansProvider + " names no registered provider. Fix it and restart Mergepace.")
		return web.Plans{}
	}
	return web.Plans{Provider: p, Store: plansDB{keeper.conn.Load}}
}

// plansDB is web.PlansStore on the database, read when it connects.
type plansDB struct{ conn func() *store.DB }

func (d plansDB) ApplyPlanChange(ctx context.Context, c plans.Change) (bool, error) {
	return onDB(openConn(d.conn), func(db *store.DB) (bool, error) { return db.ApplyPlanChange(ctx, c) })
}

func (d plansDB) PlanOf(ctx context.Context, org string) (plans.Plan, bool, error) {
	var has bool
	p, err := onDB(openConn(d.conn), func(db *store.DB) (plans.Plan, error) {
		p, ok, err := db.PlanOf(ctx, org)
		has = ok
		return p, err
	})
	return p, has, err
}
