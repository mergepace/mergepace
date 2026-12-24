package store

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/apperrors"
)

// The error tasks that wait for another's fix, and the issues made from
// errors. Migration 0215_app_error_waits.sql says what each column holds.

func init() {
	orgDeleteStages = append(orgDeleteStages,
		orgDeleteStage{table: "app_error_waits", key: "repo"},
		orgDeleteStage{table: "app_error_issues", key: "repo"})
}

var _ apperrors.Waits = (*DB)(nil)

// SaveErrorWait saves that repo's task w.Ref waits, replacing its wait.
func (db *DB) SaveErrorWait(ctx context.Context, repo string, w apperrors.Wait) error {
	if !strings.Contains(repo, "/") || w.Ref == "" || w.For == "" {
		return errors.New("store: a wait needs its repository, its task and the task it waits for")
	}
	task, err := json.Marshal(w.Task)
	if err != nil {
		return err
	}
	_, err = db.pool.Exec(ctx, `INSERT INTO app_error_waits (repo, ref, waits_for, since, task) VALUES (lower($1), $2, $3, $4, $5)
		ON CONFLICT (repo, ref) DO UPDATE SET waits_for = EXCLUDED.waits_for, since = EXCLUDED.since, task = EXCLUDED.task`,
		strings.TrimSpace(repo), w.Ref, w.For, w.Since.UTC(), task)
	return err
}

// ErrorWaits are repo's waiting tasks, the longest waiting first, at most
// apperrors.MaxWatches.
func (db *DB) ErrorWaits(ctx context.Context, repo string) ([]apperrors.Wait, error) {
	rows, err := db.pool.Query(ctx, `SELECT ref, waits_for, since, task FROM app_error_waits
		WHERE repo = lower($1) ORDER BY since, ref LIMIT $2`, strings.TrimSpace(repo), apperrors.MaxWatches)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (apperrors.Wait, error) {
		var w apperrors.Wait
		var task []byte
		if err := row.Scan(&w.Ref, &w.For, &w.Since, &task); err != nil {
			return w, err
		}
		w.Since = w.Since.UTC()
		return w, json.Unmarshal(task, &w.Task)
	})
}

// EndErrorWait ends the wait of repo's task ref; ended is false when it had
// none (another server copy ended it first).
func (db *DB) EndErrorWait(ctx context.Context, repo, ref string) (bool, error) {
	tag, err := db.pool.Exec(ctx, `DELETE FROM app_error_waits WHERE repo = lower($1) AND ref = $2`, strings.TrimSpace(repo), ref)
	return err == nil && tag.RowsAffected() == 1, err
}

// ErrorWatchRepos are the repositories (lower case) with a fix still
// watched or a task still waiting: the ones time alone may change.
func (db *DB) ErrorWatchRepos(ctx context.Context) ([]string, error) {
	rows, err := db.pool.Query(ctx, `SELECT repo FROM app_error_watches WHERE state = $1
		UNION SELECT repo FROM app_error_waits ORDER BY repo`, apperrors.Watching)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// SaveErrorIssue saves that repo's issue number was made from an error.
func (db *DB) SaveErrorIssue(ctx context.Context, repo string, number int, now time.Time) error {
	_, err := db.pool.Exec(ctx, `INSERT INTO app_error_issues (repo, number, made_at) VALUES (lower($1), $2, $3) ON CONFLICT DO NOTHING`,
		strings.TrimSpace(repo), number, now.UTC())
	return err
}

// AnyErrorIssue reports whether one of repo's issues numbers was made from
// an error.
func (db *DB) AnyErrorIssue(ctx context.Context, repo string, numbers []int) (bool, error) {
	if len(numbers) == 0 {
		return false, nil
	}
	var found bool
	err := db.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM app_error_issues WHERE repo = lower($1) AND number = ANY($2))`,
		strings.TrimSpace(repo), numbers).Scan(&found)
	return found, err
}
