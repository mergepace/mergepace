package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// FactRotationFinished is the server fact saved when a rotation of a
// server secret finished while its old value is still set (#4547): its
// value names the setting left to remove (MERGEPACE_TOKEN_KEY_OLD), never
// the secret itself. Its Sealed is that name sealed with the server key in
// use when it was found, so the fact counts only under that key.
const FactRotationFinished = "rotation_finished"

// ServerFact is a saved fact about the server itself (server_facts).
type ServerFact struct {
	Value string
	// Sealed ties the fact to the server key it was found under
	// (secret.Sealer.Seal of something that isn't a secret); empty when
	// the fact needs no key.
	Sealed []byte
	At     time.Time
}

// ServerFact reads the fact name: ok false when none is saved.
func (db *DB) ServerFact(ctx context.Context, name string) (f ServerFact, ok bool, err error) {
	err = db.pool.QueryRow(ctx, `SELECT value, sealed, at FROM server_facts WHERE name = $1`, name).Scan(&f.Value, &f.Sealed, &f.At)
	if errors.Is(err, pgx.ErrNoRows) {
		return ServerFact{}, false, nil
	}
	if err != nil {
		return ServerFact{}, false, err
	}
	return f, true, nil
}

// ServerFacts reads the facts whose name starts with prefix, by name.
func (db *DB) ServerFacts(ctx context.Context, prefix string) (map[string]ServerFact, error) {
	rows, err := db.pool.Query(ctx, `SELECT name, value, sealed, at FROM server_facts WHERE starts_with(name, $1)`, prefix)
	if err != nil {
		return nil, err
	}
	out := map[string]ServerFact{}
	var name string
	var f ServerFact
	_, err = pgx.ForEachRow(rows, []any{&name, &f.Value, &f.Sealed, &f.At}, func() error {
		out[name] = f
		f.Sealed = nil // the next row gets its own bytes
		return nil
	})
	return out, err
}

// SetServerFact saves the fact name as f, in place of any saved before.
func (db *DB) SetServerFact(ctx context.Context, name string, f ServerFact) error {
	if f.Sealed == nil {
		f.Sealed = []byte{}
	}
	_, err := db.pool.Exec(ctx, `INSERT INTO server_facts (name, value, sealed, at) VALUES ($1, $2, $3, $4)
		ON CONFLICT (name) DO UPDATE SET value = EXCLUDED.value, sealed = EXCLUDED.sealed, at = EXCLUDED.at`, name, f.Value, f.Sealed, f.At.UTC())
	return err
}

// ClearServerFact removes the fact name; none saved is no error.
func (db *DB) ClearServerFact(ctx context.Context, name string) error {
	_, err := db.pool.Exec(ctx, `DELETE FROM server_facts WHERE name = $1`, name)
	return err
}
