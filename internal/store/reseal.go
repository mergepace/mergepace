package store

// Re-sealing after MERGEPACE_TOKEN_KEY is rotated (#3289; trust design,
// "Rotating server secrets"): every value sealed with the server key
// (secret.Sealer.Seal) is read a batch at a time and replaced with the
// same secret sealed with the new key, and every organization's key
// (org_keys) is re-wrapped with it. Each write replaces a value only if it
// is still the one read, so two server copies can run it at once and a
// value already on the new key, or changed meanwhile, is never undone.
// Nothing is kept about how far it got: a value on the new key is simply
// skipped, so a restart resumes where the values say.

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/integration/secret"
)

// The tables holding values sealed with the server key, each with a text
// primary key, id, and one sealed column or more (SealedColumns). A value
// sealed with the server key starts with byte 1 (secret.Sealer.Seal); one
// sealed with an organization's key (byte 2) stays as it is: only that key
// is re-wrapped.
const (
	SealedLaunchers    = "launchers"         // secret, bound to the launcher's ID
	SealedConnections  = "connections"       // sealed_secret, bound to the connection's ID
	SealedSignIns      = "sign_in_sessions"  // token, the person's GitHub token
	SealedCLICodes     = "cli_codes"         // tokens, access keys waiting for their CLI
	SealedDeviceCodes  = "device_codes"      // tokens, once the code is approved
	SealedNewKeys      = "new_keys"          // token, an access key shown once
	SealedOAuthGrants  = "oauth_grants"      // last, the connector's last answer
	SealedTaskHooks    = "task_hook_secrets" // secret, a task webhook's (TaskHookSealID)
	SealedSetupCodes   = "setup_codes"       // code, and tokens once the code is approved
	SealedHostTokens   = "host_tokens"       // pair, a person's sign-in with a code host (hosttoken.SealID)
	SealedHostConns    = "host_connections"  // pair and hook_secret, a connected group's (hosttoken.SealID, hostconnect.HookKeySealID)
	maxSealedValuePage = 1000
)

// SealedTables lists every table with values sealed with the server key,
// in the order the re-seal reads them.
var SealedTables = []string{SealedLaunchers, SealedConnections, SealedSignIns, SealedCLICodes, SealedDeviceCodes, SealedNewKeys, SealedOAuthGrants, SealedTaskHooks, SealedSetupCodes, SealedHostTokens, SealedHostConns}

// sealedColumns is each table's sealed columns. Only these names ever
// reach a query: a table or column not listed is refused.
var sealedColumns = map[string][]string{
	SealedLaunchers:   {"secret"},
	SealedConnections: {"sealed_secret"},
	SealedSignIns:     {"token"},
	SealedCLICodes:    {"tokens"},
	SealedDeviceCodes: {"tokens"},
	SealedNewKeys:     {"token"},
	SealedOAuthGrants: {"last"},
	SealedTaskHooks:   {"secret"},
	SealedSetupCodes:  {"code", "tokens"},
	SealedHostTokens:  {"pair"},
	SealedHostConns:   {"pair", "hook_secret"},
}

// SealedColumns returns table's sealed columns, in the order
// ServerSealedValues lists a row's values (nil for a table not in
// SealedTables). Each column's values are bound (secret.Sealer.Seal's id)
// in their own way, so the re-seal needs one binding for each.
func SealedColumns(table string) []string {
	return slices.Clone(sealedColumns[table])
}

// SealedValue is one value sealed with the server key: its table, its
// column, its row's ID and the sealed bytes as read.
type SealedValue struct {
	Table, Column, ID string
	Sealed            []byte
}

// serverSealed is the SQL condition that col holds a value sealed with
// the server key.
func serverSealed(col string) string {
	return col + ` IS NOT NULL AND substring(` + col + ` from 1 for 1) = '\x01'::bytea`
}

// ServerSealedValues returns the values sealed with the server key in at
// most limit (1 to 1000) of table's rows, by row ID after after: one for
// each of a row's sealed columns that holds one, in SealedColumns' order,
// so a page may hold more values than rows. Which key sealed them isn't
// known here: only the sealer can tell (SealedWithOld).
func (db *DB) ServerSealedValues(ctx context.Context, table, after string, limit int) ([]SealedValue, error) {
	cols, ok := sealedColumns[table]
	if !ok {
		return nil, fmt.Errorf("no sealed values in table %q", table)
	}
	conds := make([]string, len(cols))
	for i, col := range cols {
		conds[i] = "(" + serverSealed(col) + ")"
	}
	rows, err := db.pool.Query(ctx, `SELECT id, `+strings.Join(cols, ", ")+` FROM `+table+`
		WHERE id > $1 AND (`+strings.Join(conds, " OR ")+`)
		ORDER BY id LIMIT $2`, after, min(max(limit, 1), maxSealedValuePage))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SealedValue
	for rows.Next() {
		var id string
		vals := make([][]byte, len(cols))
		dest := []any{&id}
		for i := range vals {
			dest = append(dest, &vals[i])
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, err
		}
		for i, v := range vals {
			if len(v) > 0 && v[0] == 1 {
				out = append(out, SealedValue{Table: table, Column: cols[i], ID: id, Sealed: v})
			}
		}
	}
	return out, rows.Err()
}

// ResealValue replaces v's value (its column only) with sealed (the same secret sealed with
// the new server key) only if the row still holds v.Sealed: a value
// re-sealed by another copy, replaced or deleted meanwhile is left as it
// is. It reports whether it was replaced.
func (db *DB) ResealValue(ctx context.Context, v SealedValue, sealed []byte) (bool, error) {
	if !slices.Contains(sealedColumns[v.Table], v.Column) {
		return false, fmt.Errorf("no sealed values in table %q, column %q", v.Table, v.Column)
	}
	col := v.Column
	if err := secret.CheckSealed(sealed); err != nil {
		return false, err
	}
	tag, err := db.pool.Exec(ctx, `UPDATE `+v.Table+` SET `+col+` = $3 WHERE id = $1 AND `+col+` = $2`, v.ID, v.Sealed, sealed)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// RewrapOrgKeysAfter re-wraps at most limit (1 to orgKeysPage) of the
// organizations' keys with rewrap, by ID after after, in one transaction
// under the keys' advisory lock (as RewrapOrgKeys, so no key is added
// while they are re-wrapped). rewrap returns the key wrapped with the new
// server key, or nil to leave it as it is (already on it, or no server key
// opens it); an error stops the batch and changes nothing. It returns how
// many it re-wrapped, the last ID it read ("" for none: there are no more)
// and whether there may be more after it.
func (db *DB) RewrapOrgKeysAfter(ctx context.Context, after string, limit int, now time.Time, rewrap func(id string, wrapped []byte) ([]byte, error)) (n int, last string, more bool, err error) {
	limit = min(max(limit, 1), orgKeysPage)
	err = pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		n, last, more = 0, "", false
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, orgSealKeysLock); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT id, wrapped FROM org_keys WHERE id > $1 ORDER BY id LIMIT $2 FOR UPDATE`, after, limit)
		if err != nil {
			return err
		}
		type key struct {
			id      string
			wrapped []byte
		}
		page, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (key, error) {
			var k key
			return k, r.Scan(&k.id, &k.wrapped)
		})
		if err != nil {
			return err
		}
		for _, k := range page {
			w, err := rewrap(k.id, k.wrapped)
			if err != nil {
				return fmt.Errorf("re-wrapping organization key %s: %w", k.id, err)
			}
			if w == nil {
				continue
			}
			if _, err := tx.Exec(ctx, `UPDATE org_keys SET wrapped = $2, rewrapped = $3 WHERE id = $1`, k.id, w, now); err != nil {
				return err
			}
			n++
		}
		if len(page) > 0 {
			last = page[len(page)-1].id
		}
		more = len(page) == limit
		return nil
	})
	if err != nil {
		return 0, "", false, err
	}
	return n, last, more, nil
}
