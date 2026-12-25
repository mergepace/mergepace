package store

// People's own sign-ins with a code host, kept sealed for as long as their
// web session (host_tokens; internal/hosttoken).

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/access"
	"github.com/mergepace/mergepace/internal/auth"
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

// AddHostSignIn adds the sign-in si, of identity id, to the live session with
// hash session, with its sealed token pair, when id is on account and the session
// is that account's; false, with nothing kept, when either isn't.
func (db *DB) AddHostSignIn(ctx context.Context, session string, account int64, id auth.Identity, si access.SignIn, sealed []byte) (bool, error) {
	var identity int64
	err := db.pool.QueryRow(ctx, `SELECT i.id FROM identities i JOIN sign_in_sessions s ON s.account_id = i.account_id
		WHERE s.id = $1 AND s.expires > now() AND i.account_id = $2 AND i.provider_config = $3 AND i.issuer = $4 AND i.subject = $5`,
		session, account, id.Provider, id.Issuer, id.Subject).Scan(&identity)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err := db.SaveSessionSignIn(ctx, session, identity, si); err != nil {
		return false, err
	}
	err = db.SaveHostToken(ctx, session, id.Provider, sealed)
	return err == nil, err
}

// HostToken reads the pair named id (hosttoken.ID); ok is false when there
// is none.
func (db *DB) HostToken(ctx context.Context, id string) ([]byte, bool, error) {
	return sealedPair(ctx, db.pool, `SELECT pair FROM host_tokens WHERE id = $1`, id)
}

// sealedPair reads the one sealed value sql gives for id; ok is false when
// there is none.
func sealedPair(ctx context.Context, q interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}, sql, id string) ([]byte, bool, error) {
	var sealed []byte
	err := q.QueryRow(ctx, sql, id).Scan(&sealed)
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
	return db.renewPair(ctx, pairSQL{
		lock: `SELECT pair FROM host_tokens WHERE id = $1 FOR UPDATE`,
		save: `UPDATE host_tokens SET pair = $2, changed = now() WHERE id = $1`,
		drop: `DELETE FROM host_tokens WHERE id = $1`,
	}, id, renew)
}

// pairSQL is how one table's sealed pairs are renewed: lock reads the pair
// $1 and locks its row, save replaces it with $2 and drop ends it.
type pairSQL struct{ lock, save, drop string }

func (db *DB) renewPair(ctx context.Context, sql pairSQL, id string, renew func(sealed []byte) (next []byte, drop bool, err error)) (bool, error) {
	found, renewed := false, error(nil)
	err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		sealed, ok, err := sealedPair(ctx, tx, sql.lock, id)
		if err != nil || !ok {
			return err
		}
		found = true
		next, drop, err := renew(sealed)
		renewed = err // the transaction still ends well: a drop is saved
		switch {
		case drop:
			_, err = tx.Exec(ctx, sql.drop, id)
			return err
		case renewed != nil || next == nil:
			return nil
		}
		if err := secret.CheckSealed(next); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, sql.save, id, next)
		return err
	})
	return found, errors.Join(renewed, err)
}
