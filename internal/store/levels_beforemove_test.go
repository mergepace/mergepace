package store

import (
	"context"
	"encoding/json"

	"github.com/mergepace/mergepace/internal/levels"
)

// beforeTheMove writes a project's value as a save wrote it before
// projects became groups (#326): the row, its history entry and the
// settings version, straight to the tables, since Save refuses any value
// at a project now. It is for tests of data saved back then (migration
// 0216). It writes the row with allowProjectRows first: migration 0218
// refuses any value at a project now.
func beforeTheMove(ctx context.Context, db *DB, p levels.Ref, who Who, s levels.Setting, value any, clear bool, lock levels.Lock, summary string) (int64, error) {
	if err := allowProjectRows(ctx, db); err != nil {
		return 0, err
	}
	var raw []byte
	if value != nil {
		b, err := json.Marshal(value)
		if err != nil {
			return 0, err
		}
		raw = b
	}
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	var next int64
	if err := tx.QueryRow(ctx, `WITH was AS (SELECT value, lock, version FROM level_settings WHERE level_kind = 'project' AND level_key = lower($1) AND setting = $2),
		up AS (INSERT INTO level_settings (level_kind, level_key, setting, value, lock, version, updated_by_id, updated_by_login)
			VALUES ('project', lower($1), $2, $3::jsonb, coalesce(nullif($5, ''), 'open'), 1, $6, $7)
			ON CONFLICT (level_kind, level_key, setting) DO UPDATE SET
				value = CASE WHEN $4 THEN NULL WHEN $3::jsonb IS NULL THEN level_settings.value ELSE $3::jsonb END,
				lock = coalesce(nullif($5, ''), level_settings.lock), version = level_settings.version + 1, updated_at = now()
			RETURNING version),
		h AS (INSERT INTO level_settings_history (level_kind, level_key, setting, version, value_before, lock_before, by_id, by_login, summary)
			SELECT 'project', lower($1), $2, up.version, (SELECT value FROM was), coalesce((SELECT lock FROM was), 'open'), $6, $7, $8 FROM up)
		SELECT version FROM up`, p.ID, string(s), jsonArg(raw), clear, string(lock), who.ID, who.Login, summary).Scan(&next); err != nil {
		return 0, err
	}
	var v int64
	if err := tx.QueryRow(ctx, `UPDATE settings_version SET version = version + 1 RETURNING version`).Scan(&v); err != nil {
		return 0, err
	}
	if err := addAudit(ctx, tx, who, p, string(s), summary); err != nil {
		return 0, err
	}
	return v, tx.Commit(ctx)
}
