package store

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// CheckRunID is the check run Mergepace made on a commit (#2011): the code
// host's ID for it, in the adapter's own words, and the state it last
// posted there.
type CheckRunID struct {
	Repo  string
	Head  string
	Ref   string
	State string
	Saved time.Time
}

// checkRunIDsKeep is how long a row nobody saved again is kept: a commit
// checked again later looks its run up once more, as without a row.
const checkRunIDsKeep = 14 * 24 * time.Hour

// SaveCheckRunID saves c, replacing the row for the same commit, and
// deletes rows not saved for checkRunIDsKeep.
func (db *DB) SaveCheckRunID(ctx context.Context, c CheckRunID) error {
	if _, err := db.pool.Exec(ctx, `INSERT INTO check_run_ids (repo_key, head, ref, state, saved_at)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (repo_key, head) DO UPDATE SET ref = EXCLUDED.ref, state = EXCLUDED.state, saved_at = EXCLUDED.saved_at`,
		strings.ToLower(c.Repo), c.Head, c.Ref, c.State, c.Saved); err != nil {
		return err
	}
	_, err := db.pool.Exec(ctx, `DELETE FROM check_run_ids WHERE saved_at < $1`, c.Saved.Add(-checkRunIDsKeep))
	return err
}

// CheckRunIDOf is the check run saved for repo's commit head; ok is false
// when none is saved.
func (db *DB) CheckRunIDOf(ctx context.Context, repo, head string) (CheckRunID, bool, error) {
	c := CheckRunID{Repo: repo, Head: head}
	err := db.pool.QueryRow(ctx, `SELECT ref, state, saved_at FROM check_run_ids WHERE repo_key = $1 AND head = $2`,
		strings.ToLower(repo), head).Scan(&c.Ref, &c.State, &c.Saved)
	if errors.Is(err, pgx.ErrNoRows) {
		return CheckRunID{}, false, nil
	}
	if err != nil {
		return CheckRunID{}, false, err
	}
	return c, true, nil
}

// ForgetCheckRunID removes the check run saved for repo's commit head, so
// the next post looks it up.
func (db *DB) ForgetCheckRunID(ctx context.Context, repo, head string) error {
	_, err := db.pool.Exec(ctx, `DELETE FROM check_run_ids WHERE repo_key = $1 AND head = $2`, strings.ToLower(repo), head)
	return err
}
