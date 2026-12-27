package store

import (
	"context"
	"errors"
	"strings"
	"time"
)

// PendingHandoff is one pending hand-off (#6256): a builder pushed its work for
// Task to Branch but couldn't open the pull request, and gave its claim
// back with that branch. Paths are the files its claim held, kept held for
// other tasks while the row is kept. Why is the builder's one line, kept as
// data. Repo and Task are kept in lower case; Branch as sent.
type PendingHandoff struct {
	Repo    string
	Task    string
	Branch  string
	Why     string
	Agent   string
	Paths   []string
	SavedAt time.Time
	// Tries is how many times Mergepace started opening the pull request
	// itself (handoff.open_pull_request, #6283); TriedAt when the last one
	// started (zero: never), LastError how it failed, in plain words.
	Tries     int
	TriedAt   time.Time
	LastError string
}

// SavePendingHandoff keeps h (Repo, Task, Branch and SavedAt are needed). A later
// hand-off of the same task replaces the earlier one, its tries included
// (h's own Tries, TriedAt and LastError aren't saved: a new hand-off
// starts with none). In the same write it
// deletes repo's rows saved more than keep before h.SavedAt and, past most,
// the oldest, so a repository's rows stay bounded even if no event ever
// ends them.
func (db *DB) SavePendingHandoff(ctx context.Context, h PendingHandoff, keep time.Duration, most int) error {
	if h.Repo == "" || h.Task == "" || h.Branch == "" || h.SavedAt.IsZero() || keep <= 0 || most <= 0 {
		return errors.New("store: a hand-off needs a repository, a task, a branch, a time, how long it is kept and a cap")
	}
	repo, task := strings.ToLower(h.Repo), strings.ToLower(h.Task)
	paths := h.Paths
	if paths == nil {
		paths = []string{}
	}
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `INSERT INTO pending_handoffs (repo, task, branch, why, agent, paths, saved_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (repo, task) DO UPDATE SET branch = EXCLUDED.branch, why = EXCLUDED.why,
			agent = EXCLUDED.agent, paths = EXCLUDED.paths, saved_at = EXCLUDED.saved_at,
			tries = 0, tried_at = NULL, last_error = ''`,
		repo, task, h.Branch, h.Why, h.Agent, paths, h.SavedAt.UTC()); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM pending_handoffs WHERE repo = $1 AND saved_at <= $2`, repo, h.SavedAt.Add(-keep).UTC()); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM pending_handoffs WHERE (repo, task) IN (
			SELECT repo, task FROM pending_handoffs WHERE repo = $1
			ORDER BY saved_at DESC, task OFFSET $2)`, repo, most); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// PendingHandoffs returns repo's pending hand-offs, at most most of them, the
// newest first.
func (db *DB) PendingHandoffs(ctx context.Context, repo string, most int) ([]PendingHandoff, error) {
	rows, err := db.pool.Query(ctx, `SELECT repo, task, branch, why, agent, paths, saved_at, tries, tried_at, last_error FROM pending_handoffs
		WHERE repo = $1 ORDER BY saved_at DESC, task LIMIT $2`, strings.ToLower(repo), max(most, 0))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PendingHandoff
	for rows.Next() {
		var h PendingHandoff
		var tried *time.Time
		if err := rows.Scan(&h.Repo, &h.Task, &h.Branch, &h.Why, &h.Agent, &h.Paths, &h.SavedAt, &h.Tries, &tried, &h.LastError); err != nil {
			return nil, err
		}
		if tried != nil {
			h.TriedAt = *tried
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// EndPendingHandoff deletes repo's pending hand-off of task saved at or before
// through: a pull request opened from its branch, or its issue closed, as
// seen at through. A newer hand-off of the task (saved after through, by
// another server copy) is kept.
func (db *DB) EndPendingHandoff(ctx context.Context, repo, task string, through time.Time) error {
	return db.endTaskRow(ctx, `DELETE FROM pending_handoffs WHERE repo = $1 AND task = $2 AND saved_at <= $3`, repo, task, through)
}

// HandoffTry is when one try at opening a pending hand-off's pull request
// may start (TakeHandoffTry).
type HandoffTry struct {
	// Now is when the try starts.
	Now time.Time
	// Most is how many tries a hand-off gets in all.
	Most int
	// Backstop: a try may start once the last one started at or before
	// it, whatever happened since.
	Backstop time.Time
	// Event is when the repository's last event arrived, and Burst the
	// latest a last try may have started for that event to start another
	// (so a burst of events makes one try). Zero Event: none counts.
	Event, Burst time.Time
}

// TakeHandoffTry counts a try at opening the pull request of repo's
// pending hand-off of task from branch, and says whether this call may
// make it: the hand-off is still saved with that branch, it has had fewer
// than t.Most tries, and it was never tried, or its last try started at or
// before t.Backstop, or before t.Event and at or before t.Burst. One
// statement, so two server copies never both take the same try.
func (db *DB) TakeHandoffTry(ctx context.Context, repo, task, branch string, t HandoffTry) (bool, error) {
	if t.Now.IsZero() || t.Most <= 0 {
		return false, errors.New("store: a hand-off try needs a time and a most")
	}
	event, burst := t.Event, t.Burst
	if event.IsZero() {
		burst = time.Time{} // matches no row: tried_at is never before the zero time
	}
	tag, err := db.pool.Exec(ctx, `UPDATE pending_handoffs SET tries = tries + 1, tried_at = $4
		WHERE repo = $1 AND task = $2 AND branch = $3 AND tries < $5
		AND (tried_at IS NULL OR tried_at <= $6 OR (tried_at < $7 AND tried_at <= $8))`,
		strings.ToLower(repo), strings.ToLower(task), branch, t.Now.UTC(), t.Most, t.Backstop.UTC(), event.UTC(), burst.UTC())
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// NoteHandoffError saves why the last try at opening the pull request of
// repo's pending hand-off of task from branch failed (plain words, never a
// secret; "" when it didn't), on that hand-off only.
func (db *DB) NoteHandoffError(ctx context.Context, repo, task, branch, why string) error {
	_, err := db.pool.Exec(ctx, `UPDATE pending_handoffs SET last_error = $4 WHERE repo = $1 AND task = $2 AND branch = $3`,
		strings.ToLower(repo), strings.ToLower(task), branch, why)
	return err
}
