package store

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/savework"
)

// BranchPushKeep is how long a branch's last push is kept: a leftover
// branch older than that no longer moves a task's suggested branch on.
const BranchPushKeep = 90 * 24 * time.Hour

// maxBranchPushes bounds what BranchPushes reads for one branch.
const maxBranchPushes = 100

// SaveBranchPush saves a push to repo's branch at at (#4220), replacing
// the one saved before, and drops the repository's pushes older than
// BranchPushKeep.
func (db *DB) SaveBranchPush(ctx context.Context, repo, branch string, at time.Time) error {
	if repo == "" || branch == "" {
		return errors.New("store: a branch push needs its repository and branch")
	}
	key := strings.ToLower(repo)
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `INSERT INTO branch_pushes (repo, branch, pushed_at) VALUES ($1, $2, $3)
		ON CONFLICT (repo, branch) DO UPDATE SET pushed_at = GREATEST(branch_pushes.pushed_at, EXCLUDED.pushed_at)`,
		key, branch, at.UTC()); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM branch_pushes WHERE repo = $1 AND pushed_at < $2`, key, at.Add(-BranchPushKeep).UTC()); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// DropBranchPush forgets repo's branch: it was deleted.
func (db *DB) DropBranchPush(ctx context.Context, repo, branch string) error {
	_, err := db.pool.Exec(ctx, `DELETE FROM branch_pushes WHERE repo = $1 AND branch = $2`, strings.ToLower(repo), branch)
	return err
}

// BranchPushes is when repo's branch and its numbered branches
// (<branch>-2, <branch>-3, …) were last pushed to, by branch: those with
// a saved push only, at most maxBranchPushes.
func (db *DB) BranchPushes(ctx context.Context, repo, branch string) (map[string]time.Time, error) {
	rows, err := db.pool.Query(ctx, `SELECT branch, pushed_at FROM branch_pushes
		WHERE repo = $1 AND (branch = $2 OR (left(branch, length($2) + 1) = $2 || '-' AND substr(branch, length($2) + 2) ~ '^[0-9]+$'))
		ORDER BY branch LIMIT $3`, strings.ToLower(repo), branch, maxBranchPushes)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]time.Time{}
	for rows.Next() {
		var b string
		var at time.Time
		if err := rows.Scan(&b, &at); err != nil {
			return nil, err
		}
		out[b] = at.UTC()
	}
	return out, rows.Err()
}

// PushesUnder lists the branches that start with prefix and were last
// pushed before before, the oldest first, at most most: of repo, or of
// every repository when repo is "" (the saved branches, internal/savework).
func (db *DB) PushesUnder(ctx context.Context, repo, prefix string, before time.Time, most int) ([]savework.Push, error) {
	rows, err := db.pool.Query(ctx, `SELECT repo, branch, pushed_at FROM branch_pushes
		WHERE ($1 = '' OR repo = $1) AND starts_with(branch, $2) AND pushed_at < $3
		ORDER BY pushed_at, repo, branch LIMIT $4`, strings.ToLower(repo), prefix, before.UTC(), max(most, 0))
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (p savework.Push, err error) {
		err = row.Scan(&p.Repo, &p.Branch, &p.At)
		p.At = p.At.UTC()
		return p, err
	})
}

// BranchTry is Mergepace's tries to merge the base branch into one head of
// a pull request (#3856), as saved (#4706).
type BranchTry struct {
	PR    int
	Head  string
	Tries int
	// Next is when the next try may be made; zero: at once.
	Next time.Time
	// Done: refused or updated, no more tries. GaveUp: refused, or every
	// try failed, so only a builder can bring the branch up to date.
	Done, GaveUp bool
	// First is when this head was first tried.
	First time.Time
}

// BranchTriesKeep is how long a pull request's tries are kept after their
// last save, and MaxBranchTries how many one repository keeps (the newest
// saved).
const (
	BranchTriesKeep = 30 * 24 * time.Hour
	MaxBranchTries  = 500
)

// SaveBranchTry saves repo's tries on a pull request's head at at,
// replacing those of an earlier head. Saved again for the same head, it
// never loosens what was saved (another server copy's tries): the tries
// add up to the larger count, done and given up stay set, the first try
// stays the earliest and the next try the latest. It drops the
// repository's rows older than BranchTriesKeep and those beyond its newest
// MaxBranchTries.
func (db *DB) SaveBranchTry(ctx context.Context, repo string, t BranchTry, at time.Time) error {
	if repo == "" || t.PR <= 0 || t.Head == "" || t.First.IsZero() {
		return errors.New("store: a branch try needs its repository, pull request, head and first try")
	}
	key := strings.ToLower(repo)
	var next *time.Time
	if !t.Next.IsZero() {
		n := t.Next.UTC()
		next = &n
	}
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `INSERT INTO branch_tries (repo, pr, head, tries, next_at, done, gave_up, first_at, saved_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		ON CONFLICT (repo, pr) DO UPDATE SET
			tries    = CASE WHEN branch_tries.head = EXCLUDED.head THEN GREATEST(branch_tries.tries, EXCLUDED.tries) ELSE EXCLUDED.tries END,
			next_at  = CASE WHEN branch_tries.head = EXCLUDED.head THEN GREATEST(branch_tries.next_at, EXCLUDED.next_at) ELSE EXCLUDED.next_at END,
			done     = CASE WHEN branch_tries.head = EXCLUDED.head THEN branch_tries.done OR EXCLUDED.done ELSE EXCLUDED.done END,
			gave_up  = CASE WHEN branch_tries.head = EXCLUDED.head THEN branch_tries.gave_up OR EXCLUDED.gave_up ELSE EXCLUDED.gave_up END,
			first_at = CASE WHEN branch_tries.head = EXCLUDED.head THEN LEAST(branch_tries.first_at, EXCLUDED.first_at) ELSE EXCLUDED.first_at END,
			head     = EXCLUDED.head,
			saved_at = GREATEST(branch_tries.saved_at, EXCLUDED.saved_at)`,
		key, t.PR, t.Head, t.Tries, next, t.Done, t.GaveUp, t.First.UTC(), at.UTC()); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM branch_tries WHERE repo = $1 AND (saved_at < $2 OR pr IN (
		SELECT pr FROM branch_tries WHERE repo = $1 ORDER BY saved_at DESC, pr DESC OFFSET $3))`,
		key, at.Add(-BranchTriesKeep).UTC(), MaxBranchTries); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// BranchTries is repo's saved tries, the newest saved first, at most
// MaxBranchTries.
func (db *DB) BranchTries(ctx context.Context, repo string) ([]BranchTry, error) {
	rows, err := db.pool.Query(ctx, `SELECT pr, head, tries, next_at, done, gave_up, first_at FROM branch_tries
		WHERE repo = $1 ORDER BY saved_at DESC, pr DESC LIMIT $2`, strings.ToLower(repo), MaxBranchTries)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []BranchTry
	for rows.Next() {
		var t BranchTry
		var next *time.Time
		if err := rows.Scan(&t.PR, &t.Head, &t.Tries, &next, &t.Done, &t.GaveUp, &t.First); err != nil {
			return nil, err
		}
		if next != nil {
			t.Next = next.UTC()
		}
		t.First = t.First.UTC()
		out = append(out, t)
	}
	return out, rows.Err()
}

// DropBranchTries forgets repo's tries on the pull requests prs: they
// merged or closed.
func (db *DB) DropBranchTries(ctx context.Context, repo string, prs []int) error {
	if len(prs) == 0 {
		return nil
	}
	ids := make([]int32, 0, len(prs))
	for _, pr := range prs {
		ids = append(ids, int32(pr))
	}
	_, err := db.pool.Exec(ctx, `DELETE FROM branch_tries WHERE repo = $1 AND pr = ANY($2)`, strings.ToLower(repo), ids)
	return err
}
