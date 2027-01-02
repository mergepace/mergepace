package store

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/events"
)

// TaskPaths is the paths a person kept for a task with no Paths line
// (#4123): Today's "Use these" on the files Mergepace suggested. Repo and
// Task are kept in lower case.
type TaskPaths struct {
	Repo   string
	Task   string
	Paths  []string
	KeptBy string
	KeptAt time.Time
}

// KeepTaskPaths keeps paths for task of repo, pressed by by at at,
// replacing what was kept for it before. In the same write it deletes,
// past most, repo's oldest rows, so a repository's rows stay bounded even
// if no Paths line ever replaces them.
func (db *DB) KeepTaskPaths(ctx context.Context, repo, task string, paths []string, by string, at time.Time, most int) error {
	if repo == "" || task == "" || len(paths) == 0 || most <= 0 {
		return errors.New("store: kept paths need a repository, a task, at least one path and a cap")
	}
	repo, task = strings.ToLower(repo), strings.ToLower(task)
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `INSERT INTO task_paths (repo, task, paths, kept_by, kept_at) VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (repo, task) DO UPDATE SET paths = EXCLUDED.paths, kept_by = EXCLUDED.kept_by, kept_at = EXCLUDED.kept_at`,
		repo, task, paths, by, at.UTC()); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM task_paths WHERE (repo, task) IN (
			SELECT repo, task FROM task_paths WHERE repo = $1
			ORDER BY kept_at DESC, task OFFSET $2)`, repo, most); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// KeptTaskPaths returns repo's kept paths, at most most rows, the newest
// first.
func (db *DB) KeptTaskPaths(ctx context.Context, repo string, most int) ([]TaskPaths, error) {
	rows, err := db.pool.Query(ctx, `SELECT repo, task, paths, kept_by, kept_at FROM task_paths
		WHERE repo = $1 ORDER BY kept_at DESC, task LIMIT $2`, strings.ToLower(repo), max(most, 0))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TaskPaths
	for rows.Next() {
		var p TaskPaths
		if err := rows.Scan(&p.Repo, &p.Task, &p.Paths, &p.KeptBy, &p.KeptAt); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// DropTaskPaths deletes what was kept for tasks of repo (any case): a
// Paths line on the task wins over it.
func (db *DB) DropTaskPaths(ctx context.Context, repo string, tasks []string) error {
	if len(tasks) == 0 {
		return nil
	}
	lower := make([]string, len(tasks))
	for i, t := range tasks {
		lower[i] = strings.ToLower(t)
	}
	_, err := db.pool.Exec(ctx, `DELETE FROM task_paths WHERE repo = $1 AND task = ANY($2)`, strings.ToLower(repo), lower)
	return err
}

// FirstTaskClaim returns the oldest claim_granted event of task in repo
// (repo compared without case, task exactly, as the events kept in memory
// match it), with its paths: the claim the task was handed out with, so
// its Paths can be read after the task left the list or the server
// restarted (#4325). A later claim to fix the task's pull request lists
// the files the pull request already changes, so only the first one
// counts. found is false when none is saved. It reads the
// events_repo_task index.
func (db *DB) FirstTaskClaim(ctx context.Context, repo, task string) (e events.Event, found bool, err error) {
	if repo == "" || task == "" {
		return events.Event{}, false, nil
	}
	var paths []string
	err = db.pool.QueryRow(ctx, `SELECT at, repo, kind, agent, task, pr, detail, maker_id, maker, holder, launcher_id, account_id, paths, program, machine FROM events
		WHERE lower(repo) = lower($1) AND task = $2 AND kind = 'claim_granted'
		ORDER BY at, id LIMIT 1`, repo, task).
		Scan(&e.At, &e.Repo, &e.Kind, &e.Agent, &e.Task, &e.PR, &e.Detail, &e.MakerID, &e.Maker, &e.Holder, &e.Launcher, &e.AccountID, &paths, &e.Program, &e.Machine)
	if errors.Is(err, pgx.ErrNoRows) {
		return events.Event{}, false, nil
	}
	if err != nil {
		return events.Event{}, false, err
	}
	e.At, e.Paths = e.At.UTC(), events.ClaimPaths(paths)
	return e, true, nil
}

// TaskAddedPaths returns the files the agents of task in repo added to
// their claims (the saved claim_paths_added events, add_files, #2749),
// each once, in the order they were added (#4389): repo compared without
// case and task exactly, as FirstTaskClaim matches them. At most most
// events are read, the oldest first, so one task's read stays bounded;
// files past them aren't returned, so they count as outside the task's
// Paths (fail closed). An event saved without paths (every file) adds
// nothing. It reads the events_repo_task index.
func (db *DB) TaskAddedPaths(ctx context.Context, repo, task string, most int) ([]string, error) {
	if repo == "" || task == "" || most <= 0 {
		return nil, nil
	}
	rows, err := db.pool.Query(ctx, `SELECT paths FROM events
		WHERE lower(repo) = lower($1) AND task = $2 AND kind = 'claim_paths_added'
		ORDER BY at, id LIMIT $3`, repo, task, most)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	seen := map[string]bool{}
	for rows.Next() {
		var paths []string
		if err := rows.Scan(&paths); err != nil {
			return nil, err
		}
		added := events.ClaimPaths(paths)
		if added == events.AllPaths {
			continue
		}
		for _, p := range added.List() {
			if p != "" && !seen[p] {
				seen[p] = true
				out = append(out, p)
			}
		}
	}
	return out, rows.Err()
}
