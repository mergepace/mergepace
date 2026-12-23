package store

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/mergecount"
)

// The reads that end a merge hold (mergecount.Store, #510): one server fact
// for each repository with a hold in the last hour, so every server copy and
// a restart see which read was made for it, and what it found.

var _ mergecount.Store = (*DB)(nil)

// holdReadFact starts the server fact's name; the repository, in lower case,
// follows.
const holdReadFact = "merge_hold_read:"

// holdReadLock is the first key of these reads' advisory locks (the second
// is the repository's).
const holdReadLock int32 = 0x6d686c64 // "mhld"

// HoldRead is repo's saved read, the zero Read when there is none.
func (db *DB) HoldRead(ctx context.Context, repo string) (mergecount.Read, error) {
	return holdRead(ctx, db.pool, strings.ToLower(repo))
}

func holdRead(ctx context.Context, q queryRower, repo string) (r mergecount.Read, err error) {
	var value string
	err = q.QueryRow(ctx, `SELECT value FROM server_facts WHERE name = $1`, holdReadFact+repo).Scan(&value)
	if errors.Is(err, pgx.ErrNoRows) {
		return mergecount.Read{}, nil
	}
	if err != nil {
		return mergecount.Read{}, err
	}
	if err := json.Unmarshal([]byte(value), &r); err != nil {
		return mergecount.Read{}, err
	}
	return r, nil
}

// EditHoldRead saves what edit makes of repo's saved read, one edit at a
// time across server copies, and returns what is saved then. Reads begun
// over mergecount.Window before now are deleted first: their holds are over.
func (db *DB) EditHoldRead(ctx context.Context, repo string, now time.Time, edit mergecount.Edit) (mergecount.Read, error) {
	repo = strings.ToLower(repo)
	var out mergecount.Read
	err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1, $2)`, holdReadLock, repoLockKey(repo)); err != nil {
			return err
		}
		cur, err := holdRead(ctx, tx, repo)
		if err != nil {
			return err
		}
		next, save := edit(cur)
		out = next
		if !save {
			return nil
		}
		if _, err := tx.Exec(ctx, `DELETE FROM server_facts WHERE starts_with(name, $1) AND at <= $2`, holdReadFact, now.Add(-mergecount.Window).UTC()); err != nil {
			return err
		}
		value, err := json.Marshal(next)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO server_facts (name, value, at) VALUES ($1, $2, $3)
			ON CONFLICT (name) DO UPDATE SET value = EXCLUDED.value, at = EXCLUDED.at`, holdReadFact+repo, string(value), next.Tried.UTC())
		return err
	})
	if err != nil {
		return mergecount.Read{}, err
	}
	return out, nil
}
