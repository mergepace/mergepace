package main

import (
	"context"
	"time"

	"github.com/mergepace/mergepace/internal/learn"
	"github.com/mergepace/mergepace/internal/web"
)

// The Check lines of improvers' issues (#915), through the persister's
// database: saved from issue deliveries, answered for improver starts.

// SaveCheckLine keeps an agent-found issue's Check line.
func (u usageDB) SaveCheckLine(ctx context.Context, repo string, issue int, c learn.Check, at time.Time) error {
	db := u.p.conn.Load()
	if db == nil {
		return web.ErrNoDatabase
	}
	return db.SaveCheckLine(ctx, repo, issue, c, at)
}

// ForgetCheckLine drops an issue's Check line.
func (u usageDB) ForgetCheckLine(ctx context.Context, repo string, issue int) error {
	db := u.p.conn.Load()
	if db == nil {
		return web.ErrNoDatabase
	}
	return db.ForgetCheckLine(ctx, repo, issue)
}

// CheckAnswers answers the Check lines due in (since, now].
func (u usageDB) CheckAnswers(ctx context.Context, repo string, since, now time.Time) ([]learn.CheckResult, error) {
	db := u.p.conn.Load()
	if db == nil {
		return nil, web.ErrNoDatabase
	}
	return db.CheckAnswers(ctx, repo, since, now)
}
