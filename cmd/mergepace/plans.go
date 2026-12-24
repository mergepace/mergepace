package main

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/integration/plans"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web"
)

// EnvPlansProvider names the registered plan provider a shared server
// sells plans through (#91), when the server file's plans.provider names
// none: the way to turn plans on before the server file could.
const EnvPlansProvider = "MERGEPACE_PLANS_PROVIDER"

// plansFrom is the server's plan provider: the one the server file's
// plans.provider names, else the one EnvPlansProvider names, else none
// (nothing about plans appears). A file that names no registered provider
// stops the server at start, saying what to fix; a wrong environment name
// is logged plainly and leaves plans off. Without a database there is
// nowhere to save plans, so they stay off.
func plansFrom(file config.Plans, getenv func(string) string, keeper *persister, log *slog.Logger) (web.Plans, error) {
	kind, from := file.Provider, "plans.provider in the server file"
	if kind == "" {
		kind, from = strings.TrimSpace(getenv(EnvPlansProvider)), EnvPlansProvider
	}
	if kind == "" {
		return web.Plans{}, nil
	}
	p, ok := plans.Registry.Lookup(kind)
	if !ok {
		if file.Provider != "" {
			return web.Plans{}, fmt.Errorf("plans.provider in the server file is %q, but no plan provider has that name: give the name your adapter registers, or leave it out for no plans", kind)
		}
		log.Warn("plans: off: " + from + " names no registered provider. Fix it and restart Mergepace.")
		return web.Plans{}, nil
	}
	if keeper == nil {
		log.Warn("plans: off: " + from + " names a provider, but plans are saved in the database and DATABASE_URL isn't set.")
		return web.Plans{}, nil
	}
	return web.Plans{Provider: p, Store: plansDB{keeper.conn.Load}}, nil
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

func (d plansDB) PlanStanding(ctx context.Context, org string) (plans.Standing, error) {
	return onDB(openConn(d.conn), func(db *store.DB) (plans.Standing, error) { return db.PlanStanding(ctx, org) })
}
