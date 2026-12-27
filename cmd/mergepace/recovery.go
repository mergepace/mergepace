package main

import (
	"context"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/model"
	_ "github.com/mergepace/mergepace/internal/model/anthropic"    // registers the adapter
	_ "github.com/mergepace/mergepace/internal/model/groq"         // registers the adapter
	_ "github.com/mergepace/mergepace/internal/model/openai"       // registers the adapter
	_ "github.com/mergepace/mergepace/internal/model/openaicompat" // registers the adapter
	"github.com/mergepace/mergepace/internal/operator"
	"github.com/mergepace/mergepace/internal/recovery"
	"github.com/mergepace/mergepace/internal/recovery/askwho"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web"
)

// The server's own model for recovery (docs/design/recovery/README.md,
// "Who works it out": the hosted service's model). The host sets all of
// these, or none; the key comes from the environment (a secret manager on
// a hosted server) and is never logged or shown.
const (
	EnvRecoveryModelKind  = "MERGEPACE_RECOVERY_MODEL_KIND" // a model adapter, by name (anthropic, openai, groq, openai_compatible)
	EnvRecoveryModelURL   = "MERGEPACE_RECOVERY_MODEL_URL"  // its API address (optional where the adapter has its own)
	EnvRecoveryModelName  = "MERGEPACE_RECOVERY_MODEL"      // the model's name
	EnvRecoveryModelKey   = "MERGEPACE_RECOVERY_MODEL_KEY"  // the API key
	EnvRecoveryModelTitle = "MERGEPACE_RECOVERY_MODEL_TITLE"
	// EnvRecoveryModelPerMonth is the most checks a month each organization
	// gets from it: the host's number, which no setting can raise. Unset or
	// not a whole number above 0: no checks (the rules' own words).
	EnvRecoveryModelPerMonth = "MERGEPACE_RECOVERY_MODEL_PER_MONTH"
)

// errRecoveryNoDatabase: recovery's state needs the database.
var errRecoveryNoDatabase = errors.New("recovery needs the database; it isn't connected yet")

// recoveryFrom is what the server needs for recovery: its saved state, and
// the server's own model when the host set one (logged plainly when only
// part of it is set, without the key).
func recoveryFrom(getenv func(string) string, keeper *persister, log *slog.Logger) web.Recovery {
	if keeper == nil {
		return web.Recovery{}
	}
	r := web.Recovery{Store: recoveryDB{keeper.conn.Load}, Uses: helperUses(keeper.conn.Load), Cases: stuckCases(keeper.conn.Load, log),
		Fixes: &operator.Fixes{Store: recoveryDB{keeper.conn.Load}}}
	kind := strings.TrimSpace(getenv(EnvRecoveryModelKind))
	cfg := model.Config{URL: strings.TrimSpace(getenv(EnvRecoveryModelURL)), Model: strings.TrimSpace(getenv(EnvRecoveryModelName)), Key: strings.TrimSpace(getenv(EnvRecoveryModelKey))}
	if kind == "" && cfg.Model == "" && cfg.Key == "" {
		return r
	}
	m, ok := model.Registry.Lookup(kind)
	if !ok {
		log.Warn("recovery: the server's model is off: " + EnvRecoveryModelKind + " must be one of: " + strings.Join(model.Registry.Names(), ", ") + ". Fix it and restart Mergepace.")
		return r
	}
	if err := model.Check(cfg, askwho.DefaultURL(m)); err != nil {
		log.Warn("recovery: the server's model is off: " + err.Error())
		return r
	}
	per, err := strconv.Atoi(strings.TrimSpace(getenv(EnvRecoveryModelPerMonth)))
	if err != nil || per <= 0 {
		log.Warn("recovery: the server's model gets no checks: set " + EnvRecoveryModelPerMonth + " to the most checks a month each organization may use, and restart Mergepace.")
		per = 0
	}
	r.Hosted = &askwho.ServerModel{Model: m, Config: cfg, Title: strings.TrimSpace(getenv(EnvRecoveryModelTitle)), PerMonth: per}
	return r
}

// useRecovery gives app what recovery needs (recoveryFrom) and, with the
// database and the sealing key (MERGEPACE_TOKEN_KEY), organizations' own
// model keys (#264): each check opens the chosen connection's sealed key
// for that one call only. Without either, no key could be opened, so none
// is offered on Rules.
func useRecovery(app *web.Server, getenv func(string) string, keeper *persister, log *slog.Logger) {
	app.Recovery = recoveryFrom(getenv, keeper, log)
	app.Recovery.Refused = &askwho.Refusals{}
	if keeper != nil && app.Launch.Sealer != nil {
		app.Recovery.Models = app.OwnModelKeys()
	}
}

// stuckCases turns stuck work into operator cases (#735), with recovery on
// or off, saved in the database once it connects. Nobody is sent a
// notification for one: it is on the operators' Cases list, and the
// workspace's own people are told by recovery.
func stuckCases(conn func() *store.DB, log *slog.Logger) *operator.Feed {
	return &operator.Feed{Store: stuckCasesDB{conn}, Opened: func(_ context.Context, ids []int64) {
		log.Info("operator: stuck work opened a case", "cases", ids)
	}}
}

// stuckCasesDB is operator.StuckStore on the database, read when it
// connects.
type stuckCasesDB struct{ conn func() *store.DB }

func (d stuckCasesDB) SyncStuckCases(ctx context.Context, repo string, due []operator.Found, still map[string]bool, now time.Time) ([]int64, error) {
	db := d.conn()
	if db == nil {
		return nil, errRecoveryNoDatabase
	}
	return db.SyncStuckCases(ctx, repo, due, still, now)
}

// recoveryDB is web.RecoveryStore on the database, read when it connects.
type recoveryDB struct{ conn func() *store.DB }

func (r recoveryDB) db() (*store.DB, error) {
	if db := r.conn(); db != nil {
		return db, nil
	}
	return nil, errRecoveryNoDatabase
}

func (r recoveryDB) OpenRecoveryCheck(ctx context.Context, repo, key, helper, conn string, due, now time.Time) (int64, bool, error) {
	db, err := r.db()
	if err != nil {
		return 0, false, err
	}
	return db.OpenRecoveryCheck(ctx, repo, key, helper, conn, due, now)
}

func (r recoveryDB) CloseRecoveryCheck(ctx context.Context, id int64, end store.RecoveryEnd, now time.Time) error {
	db, err := r.db()
	if err != nil {
		return err
	}
	return db.CloseRecoveryCheck(ctx, id, end, now)
}

func (r recoveryDB) LastRecoveryCheck(ctx context.Context, repo string) (store.RecoveryCheck, bool, error) {
	db, err := r.db()
	if err != nil {
		return store.RecoveryCheck{}, false, err
	}
	return db.LastRecoveryCheck(ctx, repo)
}

// recoveryCall runs f on the database once it is connected.
func recoveryCall[T any](r recoveryDB, f func(*store.DB) (T, error)) (T, error) {
	return onDB(r.db, f)
}

func (r recoveryDB) CountModelCheck(ctx context.Context, conn string, perMonth int, now time.Time) (bool, error) {
	return recoveryCall(r, func(db *store.DB) (bool, error) { return db.CountModelCheck(ctx, conn, perMonth, now) })
}

func (r recoveryDB) RecoveryTried(ctx context.Context, repo string, now time.Time) (map[string]bool, error) {
	return recoveryCall(r, func(db *store.DB) (map[string]bool, error) { return db.RecoveryTried(ctx, repo, now) })
}

func (r recoveryDB) RecoveryActionsToday(ctx context.Context, repo string, now time.Time) (int, error) {
	return recoveryCall(r, func(db *store.DB) (int, error) { return db.RecoveryActionsToday(ctx, repo, now) })
}

func (r recoveryDB) TryRecoveryAction(ctx context.Context, repo, key string, perDay int, now time.Time) (bool, error) {
	return recoveryCall(r, func(db *store.DB) (bool, error) { return db.TryRecoveryAction(ctx, repo, key, perDay, now) })
}

func (r recoveryDB) AnswerRecoveryCheck(ctx context.Context, repo, startID, raw string, now time.Time) error {
	_, err := recoveryCall(r, func(db *store.DB) (struct{}, error) {
		return struct{}{}, db.AnswerRecoveryCheck(ctx, repo, startID, raw, now)
	})
	return err
}

func (r recoveryDB) SaveRecoveryCase(ctx context.Context, id int64, caseText string) error {
	_, err := recoveryCall(r, func(db *store.DB) (struct{}, error) {
		return struct{}{}, db.SaveRecoveryCase(ctx, id, caseText)
	})
	return err
}

func (r recoveryDB) LinkRecoveryStart(ctx context.Context, repo string, id int64, startID string) (store.RecoveryCheck, error) {
	return recoveryCall(r, func(db *store.DB) (store.RecoveryCheck, error) {
		return db.LinkRecoveryStart(ctx, repo, id, startID)
	})
}

// SyncOperatorFixes, TakeAsked and EndOperatorFix make recoveryDB
// operator.FixStore too (#827): the fixes an operator may press.
func (r recoveryDB) SyncOperatorFixes(ctx context.Context, repo string, now []recovery.Candidate, at time.Time) error {
	_, err := recoveryCall(r, func(db *store.DB) (struct{}, error) {
		return struct{}{}, db.SyncOperatorFixes(ctx, repo, now, at)
	})
	return err
}

// TakeAsked is store.DB.TakeOperatorFixes as operator.Asked: a fix with a
// suggestion saved was applied by one of the workspace's admins.
func (r recoveryDB) TakeAsked(ctx context.Context, repo string) ([]operator.Asked, error) {
	fixes, err := recoveryCall(r, func(db *store.DB) ([]store.OperatorFix, error) { return db.TakeOperatorFixes(ctx, repo) })
	if err != nil {
		return nil, err
	}
	out := make([]operator.Asked, 0, len(fixes))
	for _, f := range fixes {
		out = append(out, operator.Asked{ID: f.ID, Fix: f.Candidate(), AskedBy: f.AskedBy, AskedWhy: f.AskedWhy,
			Suggested: !f.SuggestedAt.IsZero(), SuggestedWhy: f.SuggestedWhy})
	}
	return out, nil
}

func (r recoveryDB) EndOperatorFix(ctx context.Context, id int64, state operator.FixState, result string, at time.Time) error {
	_, err := recoveryCall(r, func(db *store.DB) (struct{}, error) {
		return struct{}{}, db.EndOperatorFix(ctx, id, state, result, at)
	})
	return err
}
