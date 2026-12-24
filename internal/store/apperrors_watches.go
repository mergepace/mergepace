package store

import (
	"context"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/apperrors"
)

// AppErrorWatchesAll are repo's watches in every state, the newest change
// first, at most apperrors.MaxWatches: the task's page and the Report read
// how each fix turned out. ErrorWatches is the ones still watching.
func (db *DB) AppErrorWatchesAll(ctx context.Context, repo string) ([]apperrors.Watch, error) {
	rows, err := db.pool.Query(ctx, `SELECT ref, by_, kinds, commit_sha, merged_at, fixes, waits_for, old, deployed_at, state, since, version
		FROM app_error_watches WHERE repo = lower($1) ORDER BY since DESC, ref LIMIT $2`,
		strings.TrimSpace(repo), apperrors.MaxWatches)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (apperrors.Watch, error) {
		var w apperrors.Watch
		var deployed *time.Time
		err := row.Scan(&w.Ref, &w.By, &w.Kinds, &w.Commit, &w.MergedAt, &w.Fixes, &w.WaitsFor, &w.Old, &deployed, &w.State, &w.Since, &w.Version)
		w.MergedAt, w.Since, w.DeployedAt = w.MergedAt.UTC(), w.Since.UTC(), fromNull(deployed)
		return w, err
	})
}
