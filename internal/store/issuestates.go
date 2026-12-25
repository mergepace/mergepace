package store

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// ErrIssueReopened is SaveClosedIssue's answer when the issue was reopened
// at or after the read it was asked to save (#3720): the read is older
// than the reopen, so it isn't saved and the issue counts as open. It has
// IssueReopened, so callers outside this package can tell it apart without
// naming it.
var ErrIssueReopened error = issueReopenedError{}

type issueReopenedError struct{}

func (issueReopenedError) Error() string {
	return "store: the issue was reopened after it was read as closed"
}

// IssueReopened marks the error as ErrIssueReopened.
func (issueReopenedError) IssueReopened() bool { return true }

const (
	// reopenSkew is added to a reopen mark, so a read whose time comes
	// from a server clock a little ahead of the database's is still
	// counted as made before the reopen (fail closed): a read just after
	// a reopen is then not saved, and is read again.
	reopenSkew = 5 * time.Second
	// reopenKeep and reopenMost bound a repository's rows when only
	// ForgetClosedIssue writes them (reopens and no saves): longer than
	// the router keeps a closed state (closedFor, 15 minutes), and its cap
	// (maxStates). SaveClosedIssue bounds them by its own keep and most.
	reopenKeep = time.Hour
	reopenMost = 1000
)

// SaveClosedIssue keeps that issue number of repo was read as closed at at
// (an After: prerequisite, #3696), so every server copy, and the same one
// after a restart, uses it while it is younger than keep (ClosedIssues).
// A read made at or before the issue's reopen mark (ForgetClosedIssue) is
// refused with ErrIssueReopened, and a read older than the saved one never
// replaces it. In the same write it deletes repo's rows and marks older
// than keep and, past most rows, the oldest.
func (db *DB) SaveClosedIssue(ctx context.Context, repo string, number int, at time.Time, keep time.Duration, most int) error {
	if repo == "" || number <= 0 || keep <= 0 || most <= 0 {
		return errors.New("store: a closed issue needs a repository, its number, how long it is kept and a cap")
	}
	repo = strings.ToLower(repo)
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// One statement: no row inserts; a row whose mark isn't older than
	// this read is left alone (no row is returned).
	var saved bool
	err = tx.QueryRow(ctx, `INSERT INTO issue_states (repo, number, read_at) VALUES ($1, $2, $3)
		ON CONFLICT (repo, number) DO UPDATE SET read_at = GREATEST(issue_states.read_at, EXCLUDED.read_at)
		WHERE issue_states.reopened_at IS NULL OR issue_states.reopened_at < EXCLUDED.read_at
		RETURNING true`, repo, number, at.UTC()).Scan(&saved)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrIssueReopened
	}
	if err != nil {
		return err
	}
	if err := trimIssueStates(ctx, tx, repo, at.Add(-keep), most); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// trimIssueStates deletes repo's rows whose newer time (read or reopened)
// is at or before before and, past most, the oldest by it.
func trimIssueStates(ctx context.Context, tx pgx.Tx, repo string, before time.Time, most int) error {
	if _, err := tx.Exec(ctx, `DELETE FROM issue_states WHERE repo = $1 AND GREATEST(read_at, reopened_at) <= $2`,
		repo, before.UTC()); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `DELETE FROM issue_states WHERE (repo, number) IN (
			SELECT repo, number FROM issue_states WHERE repo = $1
			ORDER BY GREATEST(read_at, reopened_at) DESC, number OFFSET $2)`,
		repo, most)
	return err
}

// ClosedIssues returns repo's issues read as closed after since and not
// reopened since that read, each with when it was read, at most most of
// them, the newest first.
func (db *DB) ClosedIssues(ctx context.Context, repo string, since time.Time, most int) (map[int]time.Time, error) {
	return db.issueTimes(ctx, `SELECT number, read_at FROM issue_states
		WHERE repo = $1 AND read_at > $2 AND (reopened_at IS NULL OR reopened_at < read_at)
		ORDER BY read_at DESC, number LIMIT $3`, repo, since, most)
}

// issueTimes runs query, which selects an issue's number and a time for
// repo ($1), after since ($2), at most most rows ($3), and returns them by
// number (ClosedIssues, ReopenedIssues).
func (db *DB) issueTimes(ctx context.Context, query, repo string, since time.Time, most int) (map[int]time.Time, error) {
	rows, err := db.pool.Query(ctx, query, strings.ToLower(repo), since.UTC(), max(most, 0))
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

// ForgetClosedIssue marks issue number of repo as reopened now (#3720): its
// saved closed state no longer counts for any copy, and a save of a read
// made before now is refused (SaveClosedIssue), so a copy that read the
// issue as closed just before can't write it back. The mark is the later
// of the database's clock and the saved read, plus reopenSkew. It also
// deletes repo's rows and marks older than reopenKeep and past reopenMost.
func (db *DB) ForgetClosedIssue(ctx context.Context, repo string, number int) error {
	if repo == "" || number <= 0 {
		return errors.New("store: a reopened issue needs a repository and its number")
	}
	repo = strings.ToLower(repo)
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var now time.Time
	if err := tx.QueryRow(ctx, `INSERT INTO issue_states AS s (repo, number, read_at, reopened_at)
		VALUES ($1, $2, clock_timestamp(), clock_timestamp() + $3::float8 * interval '1 second')
		ON CONFLICT (repo, number) DO UPDATE
		SET reopened_at = GREATEST(clock_timestamp(), s.read_at, s.reopened_at) + $3::float8 * interval '1 second'
		RETURNING clock_timestamp()`, repo, number, reopenSkew.Seconds()).Scan(&now); err != nil {
		return err
	}
	if err := trimIssueStates(ctx, tx, repo, now.Add(-reopenKeep), reopenMost); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
