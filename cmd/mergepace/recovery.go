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
	_ "github.com/mergepace/mergepace/internal/model/openaicompat" // registers the adapter
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web"
)

// The server's own model for recovery (docs/design/recovery/README.md,
// "Who works it out": the hosted service's model). The host sets all of
// these, or none; the key comes from the environment (a secret manager on
// a hosted server) and is never logged or shown.
const (
	EnvRecoveryModelKind  = "MERGEPACE_RECOVERY_MODEL_KIND" // a model adapter: openai_compatible or anthropic
	EnvRecoveryModelURL   = "MERGEPACE_RECOVERY_MODEL_URL"  // its API address (optional for anthropic)
	EnvRecoveryModelName  = "MERGEPACE_RECOVERY_MODEL"      // the model's name
	EnvRecoveryModelKey   = "MERGEPACE_RECOVERY_MODEL_KEY"  // the API key
	EnvRecoveryModelTitle = "MERGEPACE_RECOVERY_MODEL_TITLE"
	// What the host pays for the model, in cents per million tokens read
	// and written: set both to count each organization's use against its
	// plan's included use (#91). Unset: nothing is counted.
	EnvRecoveryModelCentsIn  = "MERGEPACE_RECOVERY_MODEL_CENTS_PER_MTOK_IN"
	EnvRecoveryModelCentsOut = "MERGEPACE_RECOVERY_MODEL_CENTS_PER_MTOK_OUT"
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
	r := web.Recovery{Store: recoveryDB{keeper.conn.Load}}
	kind := strings.TrimSpace(getenv(EnvRecoveryModelKind))
	cfg := model.Config{URL: strings.TrimSpace(getenv(EnvRecoveryModelURL)), Model: strings.TrimSpace(getenv(EnvRecoveryModelName)), Key: strings.TrimSpace(getenv(EnvRecoveryModelKey))}
	if kind == "" && cfg.Model == "" && cfg.Key == "" {
		return r
	}
	m, ok := model.Registry.Lookup(kind)
	if !ok {
		log.Warn("recovery: the server's model is off: " + EnvRecoveryModelKind + " must be openai_compatible or anthropic. Fix it and restart Mergepace.")
		return r
	}
	def := ""
	if kind == "anthropic" {
		def = "https://api.anthropic.com"
	}
	if err := model.Check(cfg, def); err != nil {
		log.Warn("recovery: the server's model is off: " + err.Error())
		return r
	}
	hosted := &web.ServerModel{Model: m, Config: cfg, Title: strings.TrimSpace(getenv(EnvRecoveryModelTitle))}
	in, errIn := strconv.ParseInt(strings.TrimSpace(getenv(EnvRecoveryModelCentsIn)), 10, 64)
	out, errOut := strconv.ParseInt(strings.TrimSpace(getenv(EnvRecoveryModelCentsOut)), 10, 64)
	switch {
	case errIn == nil && errOut == nil && in >= 0 && out >= 0 && in+out > 0:
		hosted.InPerMTok, hosted.OutPerMTok, hosted.Spend = in, out, recoveryDB{keeper.conn.Load}
	case getenv(EnvRecoveryModelCentsIn) != "" || getenv(EnvRecoveryModelCentsOut) != "":
		log.Warn("recovery: the hosted model's use isn't counted: " + EnvRecoveryModelCentsIn + " and " + EnvRecoveryModelCentsOut + " must both be whole numbers of cents. Fix them and restart Mergepace.")
	}
	r.Hosted = hosted
	return r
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

func (r recoveryDB) CountModelCheck(ctx context.Context, conn string, perMonth int, now time.Time) (bool, error) {
	db, err := r.db()
	if err != nil {
		return false, err
	}
	return db.CountModelCheck(ctx, conn, perMonth, now)
}

func (r recoveryDB) AddModelSpend(ctx context.Context, org string, at time.Time, cents int64) error {
	_, err := onDB(r.db, func(db *store.DB) (struct{}, error) { return struct{}{}, db.AddModelSpend(ctx, org, at, cents) })
	return err
}

func (r recoveryDB) ModelSpend(ctx context.Context, org string, at time.Time) (int64, error) {
	return onDB(r.db, func(db *store.DB) (int64, error) { return db.ModelSpend(ctx, org, at) })
}
