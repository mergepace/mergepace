package store

import (
	"context"
	"errors"
	"strings"
	"time"
)

// reopenedIssuesStage deletes the rows of an organization's repositories
// with its data ("Delete this organization's data"), as issue_states'.
// Added after the stages already listed, so a deletion under way keeps its
// place in them.
var reopenedIssuesStage = orgDeleteStage{table: "reopened_issues", key: "repo"}

func init() { orgDeleteStages = append(orgDeleteStages, reopenedIssuesStage) }

// SaveReopenedIssue keeps that issue number of repo was put back as a task
// (reopened, or given the task label again) at at (#1210), so every server
// copy, and the same one after a restart, knows that a pull request merged
// before then didn't finish it. A later reopen replaces the time; an older
// one never does. In the same write it deletes repo's rows older than keep
// before at and, past most rows, the oldest.
func (db *DB) SaveReopenedIssue(ctx context.Context, repo string, number int, at time.Time, keep time.Duration, most int) error {
	if repo == "" || number <= 0 || keep <= 0 || most <= 0 {
		return errors.New("store: a reopened issue needs a repository, its number, how long it is kept and a cap")
	}
	repo = strings.ToLower(repo)
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `INSERT INTO reopened_issues (repo, number, reopened_at) VALUES ($1, $2, $3)
		ON CONFLICT (repo, number) DO UPDATE
		SET reopened_at = GREATEST(reopened_issues.reopened_at, EXCLUDED.reopened_at)`,
		repo, number, at.UTC()); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM reopened_issues WHERE repo = $1 AND reopened_at < $2`,
		repo, at.Add(-keep).UTC()); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM reopened_issues WHERE (repo, number) IN (
			SELECT repo, number FROM reopened_issues WHERE repo = $1
			ORDER BY reopened_at DESC, number OFFSET $2)`, repo, most); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// ReopenedIssues returns repo's issues put back as tasks after since, each
// with when, at most most of them, the newest first.
func (db *DB) ReopenedIssues(ctx context.Context, repo string, since time.Time, most int) (map[int]time.Time, error) {
	rows, err := db.pool.Query(ctx, `SELECT number, reopened_at FROM reopened_issues
		WHERE repo = $1 AND reopened_at > $2
		ORDER BY reopened_at DESC, number LIMIT $3`, strings.ToLower(repo), since.UTC(), max(most, 0))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int]time.Time{}
	for rows.Next() {
		var n int
		var at time.Time
		if err := rows.Scan(&n, &at); err != nil {
			return nil, err
		}
		out[n] = at
	}
	return out, rows.Err()
}
