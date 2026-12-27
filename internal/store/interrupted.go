package store

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/interrupted"
)

// Interrupted tasks (#1467; internal/interrupted): one row per task whose
// run stopped holding its claim with no hand-off and no pull request.

// SaveInterrupted keeps s for repo (s.Task and s.At are needed) and returns
// it as kept: a later stop of the same task replaces the earlier one, and
// InARow goes on from it when s.Head is the same (nothing new pushed),
// else starts at 1 (interrupted.After), in one statement, so two server
// copies never count the same stop apart. In the same write it deletes
// repo's rows saved more than keep before s.At and, past most, the oldest.
func (db *DB) SaveInterrupted(ctx context.Context, repo string, s interrupted.Stop, keep time.Duration, most int) (interrupted.Stop, error) {
	if repo == "" || s.Task == "" || s.At.IsZero() || keep <= 0 || most <= 0 {
		return s, errors.New("store: an interrupted task needs a repository, a task, a time, how long it is kept and a cap")
	}
	repo = strings.ToLower(repo)
	paths := s.Paths
	if paths == nil {
		paths = []string{}
	}
	var saved *time.Time
	if !s.SavedAt.IsZero() {
		at := s.SavedAt.UTC()
		saved = &at
	}
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return s, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := tx.QueryRow(ctx, `INSERT INTO interrupted_tasks (repo, task, start_id, account, agent, why, head, work_saved, paths, saved_at, in_a_row)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, 1)
		ON CONFLICT (repo, task) DO UPDATE SET start_id = EXCLUDED.start_id, account = EXCLUDED.account,
			agent = EXCLUDED.agent, why = EXCLUDED.why, head = EXCLUDED.head, work_saved = EXCLUDED.work_saved,
			paths = EXCLUDED.paths, saved_at = EXCLUDED.saved_at,
			in_a_row = CASE WHEN interrupted_tasks.head = EXCLUDED.head THEN interrupted_tasks.in_a_row + 1 ELSE 1 END
		RETURNING in_a_row`,
		repo, strings.ToLower(s.Task), s.Start, s.Account, s.Agent, s.Why, s.Head, saved, paths, s.At.UTC()).Scan(&s.InARow); err != nil {
		return s, err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM interrupted_tasks WHERE repo = $1 AND saved_at <= $2`, repo, s.At.Add(-keep).UTC()); err != nil {
		return s, err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM interrupted_tasks WHERE (repo, task) IN (
			SELECT repo, task FROM interrupted_tasks WHERE repo = $1
			ORDER BY saved_at DESC, task OFFSET $2)`, repo, most); err != nil {
		return s, err
	}
	return s, tx.Commit(ctx)
}

// InterruptedTasks returns repo's interrupted tasks, at most most of them,
// the newest first. Task is in lower case, as kept.
func (db *DB) InterruptedTasks(ctx context.Context, repo string, most int) ([]interrupted.Stop, error) {
	rows, err := db.pool.Query(ctx, `SELECT task, start_id, account, agent, why, head, work_saved, paths, saved_at, in_a_row
		FROM interrupted_tasks WHERE repo = $1 ORDER BY saved_at DESC, task LIMIT $2`, strings.ToLower(repo), max(most, 0))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []interrupted.Stop
	for rows.Next() {
		var s interrupted.Stop
		var saved *time.Time
		if err := rows.Scan(&s.Task, &s.Start, &s.Account, &s.Agent, &s.Why, &s.Head, &saved, &s.Paths, &s.At, &s.InARow); err != nil {
			return nil, err
		}
		if saved != nil {
			s.SavedAt = *saved
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// EndInterrupted deletes repo's interrupted task saved at or before
// through: a newer stop (saved after through, by another server copy) is
// kept.
func (db *DB) EndInterrupted(ctx context.Context, repo, task string, through time.Time) error {
	return db.endTaskRow(ctx, `DELETE FROM interrupted_tasks WHERE repo = $1 AND task = $2 AND saved_at <= $3`, repo, task, through)
}

// endTaskRow runs del, a delete of repo's row of task saved at or before
// through ($1, $2 and $3: repo and task in lower case, as kept).
func (db *DB) endTaskRow(ctx context.Context, del, repo, task string, through time.Time) error {
	_, err := db.pool.Exec(ctx, del, strings.ToLower(repo), strings.ToLower(task), through.UTC())
	return err
}
