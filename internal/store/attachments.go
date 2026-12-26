package store

// The files attached to handed-out tasks (#1261; migration
// 0224_attached_files.sql says what each column holds): names and types
// only, found in the task's text. Nothing here reads the git host or any
// file. The names are outside text, cleaned by attachments.NewFile before
// they are kept.

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/mergepace/mergepace/internal/attachments"
)

// Limits of what is kept.
const (
	// attachedKeep is how long a handed-out task's facts are kept: the
	// stats read 30 days, and the owner looks at them after 30.
	attachedKeep = 90 * 24 * time.Hour
	// attachedMost is the most tasks kept per repository: a new one drops
	// the oldest past it.
	attachedMost = 5000
)

// attachedStages delete the attached files of an organization's
// repositories with its data ("Delete this organization's data").
var attachedStages = []orgDeleteStage{
	{table: "attached_files", key: "repo"},
	{table: "attached_tasks", key: "repo"},
}

func init() { orgDeleteStages = append(orgDeleteStages, attachedStages...) }

var _ attachments.Store = (*DB)(nil)

// SaveAttached keeps s for repo, in place of what was kept for its task,
// and drops repo's tasks older than attachedKeep before s.At or past
// attachedMost.
func (db *DB) SaveAttached(ctx context.Context, repo string, s attachments.Saved) error {
	repo = strings.ToLower(strings.TrimSpace(repo))
	if repo == "" || s.Task == "" || s.At.IsZero() {
		return errors.New("store: attached files need a repository, a task and a time")
	}
	files, more := attachments.Limit(s.Files)
	more += max(s.More, 0)
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `INSERT INTO attached_tasks (repo, task, handed_at, author, more) VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (repo, task) DO UPDATE SET handed_at = EXCLUDED.handed_at, author = EXCLUDED.author, more = EXCLUDED.more`,
		repo, s.Task, s.At.UTC(), string(attachments.AuthorOf(string(s.Author))), more); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM attached_files WHERE repo = $1 AND task = $2`, repo, s.Task); err != nil {
		return err
	}
	for i, f := range files {
		kind := f.Kind
		if !kind.Known() {
			kind = attachments.Other
		}
		if _, err := tx.Exec(ctx, `INSERT INTO attached_files (repo, task, n, name, kind) VALUES ($1, $2, $3, $4, $5)`,
			repo, s.Task, i, attachments.CleanName(f.Name), string(kind)); err != nil {
			return err
		}
	}
	if err := trimAttached(ctx, tx, repo, s.At); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// trimAttached deletes repo's tasks (and their files) handed out more than
// attachedKeep before at, and past attachedMost the oldest.
func trimAttached(ctx context.Context, tx pgx.Tx, repo string, at time.Time) error {
	_, err := tx.Exec(ctx, `WITH gone AS (
			DELETE FROM attached_tasks WHERE (repo, task) IN (
				SELECT repo, task FROM attached_tasks WHERE repo = $1 AND handed_at <= $2
				UNION
				SELECT repo, task FROM (SELECT repo, task FROM attached_tasks WHERE repo = $1
					ORDER BY handed_at DESC, task OFFSET $3) past)
			RETURNING repo, task)
		DELETE FROM attached_files f USING gone WHERE f.repo = gone.repo AND f.task = gone.task`,
		repo, at.Add(-attachedKeep).UTC(), attachedMost)
	return err
}

// Attached is what is kept for task of repo: ok false when nothing is.
func (db *DB) Attached(ctx context.Context, repo, task string) (attachments.Saved, bool, error) {
	got, err := db.attached(ctx, `WHERE t.repo = $1 AND t.task = $2`, strings.ToLower(strings.TrimSpace(repo)), task)
	if err != nil || len(got) == 0 {
		return attachments.Saved{}, false, err
	}
	return got[0], true, nil
}

// AttachedSince is repo's tasks handed out at or after since, the newest
// first (at most attachedMost, as kept).
func (db *DB) AttachedSince(ctx context.Context, repo string, since time.Time) ([]attachments.Saved, error) {
	return db.attached(ctx, `WHERE t.repo = $1 AND t.handed_at >= $2`, strings.ToLower(strings.TrimSpace(repo)), since.UTC())
}

// attached reads the tasks where says, each with its files in order.
func (db *DB) attached(ctx context.Context, where string, args ...any) ([]attachments.Saved, error) {
	rows, err := db.pool.Query(ctx, `SELECT t.task, t.handed_at, t.author, t.more, f.name, f.kind
		FROM attached_tasks t LEFT JOIN attached_files f ON f.repo = t.repo AND f.task = t.task
		`+where+` ORDER BY t.handed_at DESC, t.task, f.n`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []attachments.Saved
	for rows.Next() {
		var (
			task, author string
			at           time.Time
			more         int
			name, kind   *string
		)
		if err := rows.Scan(&task, &at, &author, &more, &name, &kind); err != nil {
			return nil, err
		}
		if n := len(out); n == 0 || out[n-1].Task != task {
			out = append(out, attachments.Saved{Task: task, At: at.UTC(), Author: attachments.AuthorOf(author), More: more})
		}
		if name != nil && kind != nil {
			k := attachments.Kind(*kind)
			if !k.Known() {
				k = attachments.Other
			}
			last := &out[len(out)-1]
			last.Files = append(last.Files, attachments.File{Name: *name, Kind: k})
		}
	}
	return out, rows.Err()
}
