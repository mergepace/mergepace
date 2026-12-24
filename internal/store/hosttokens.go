package store

// People's own sign-ins with a code host, kept sealed for as long as their
// web session (host_tokens; internal/hosttoken).

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/hosttoken"
	"github.com/mergepace/mergepace/internal/integration/secret"
)

var _ hosttoken.Store = (*DB)(nil)

// SaveHostToken keeps the sealed pair the web session with hash session has
// for host (its config ID), replacing an earlier one. The session must be
// saved: the pair goes with it.
func (db *DB) SaveHostToken(ctx context.Context, session, host string, sealed []byte) error {
	if err := secret.CheckSealed(sealed); err != nil {
		return err
	}
	_, err := db.pool.Exec(ctx, `INSERT INTO host_tokens (id, session_hash, pair) VALUES ($1, $2, $3)
		ON CONFLICT (id) DO UPDATE SET pair = $3, changed = now()`, hosttoken.ID(session, host), session, sealed)
	return err
}

// HostToken reads the pair named id (hosttoken.ID); ok is false when there
// is none.
func (db *DB) HostToken(ctx context.Context, id string) ([]byte, bool, error) {
	return hostToken(ctx, db.pool, id, "")
}

func hostToken(ctx context.Context, q interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}, id, lock string) ([]byte, bool, error) {
	var sealed []byte
	err := q.QueryRow(ctx, `SELECT pair FROM host_tokens WHERE id = $1`+lock, id).Scan(&sealed)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	return sealed, err == nil, err
}

// RenewHostToken is hosttoken.Store's: it hands the pair named id to renew
// with its row locked, so only one renewal of it runs at a time over every
// server copy, and saves or drops it before letting go. renew's own limit
// bounds how long the lock is held.
func (db *DB) RenewHostToken(ctx context.Context, id string, renew func(sealed []byte) (next []byte, drop bool, err error)) (bool, error) {
	found, renewed := false, error(nil)
	err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		sealed, ok, err := hostToken(ctx, tx, id, " FOR UPDATE")
		if err != nil || !ok {
			return err
		}
		found = true
		next, drop, err := renew(sealed)
		renewed = err // the transaction still ends well: a drop is saved
		switch {
		case drop:
			_, err = tx.Exec(ctx, `DELETE FROM host_tokens WHERE id = $1`, id)
			return err
		case renewed != nil || next == nil:
			return nil
		}
		if err := secret.CheckSealed(next); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE host_tokens SET pair = $2, changed = now() WHERE id = $1`, id, next)
		return err
	})
	return found, errors.Join(renewed, err)
}
