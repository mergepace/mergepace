package store

import (
	"context"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
)

// NameHostOwner saves login as the name of the code account (host, ownerID)
// when it is in a workspace and none is saved (#1506): installing the app
// alone saves none, and without it nothing kept by login, as the
// repositories taken on (org_repos), finds the account's workspace. The
// caller has it from a signed delivery that names the owner of a repository
// recorded as this account's. known says the account has a name now, so there
// is nothing more to do; false for one in no workspace, which gets none.
//
// A saved name is never replaced (a rename is read from the code host first,
// RenameHostOrg), and none is saved (fail closed) while another account of
// the host has it, or a repository under it is recorded as another account's:
// an old delivery sent again may name a login the account has left. kind is
// OrgKind's.
func (db *DB) NameHostOwner(ctx context.Context, host, ownerID, login, kind string) (known bool, err error) {
	login = strings.TrimSpace(login)
	id, err := strconv.ParseInt(ownerID, 10, 64)
	if host == "" || err != nil || id <= 0 || login == "" || strings.Contains(login, "/") || kind == "" {
		return false, nil
	}
	err = pgx.BeginTxFunc(ctx, db.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		var linked, taken bool
		if err := tx.QueryRow(ctx, `SELECT
			EXISTS (SELECT 1 FROM host_owners WHERE host = $1 AND owner_id = $2 AND owner_login <> ''),
			EXISTS (SELECT 1 FROM workspace_sources WHERE host = $1 AND owner_id = $2),
			EXISTS (SELECT 1 FROM host_owners WHERE host = $1 AND owner_id <> $2 AND lower(owner_login) = lower($3))
				OR EXISTS (SELECT 1 FROM org_repos WHERE org = lower($3) AND owner_id <> $4)`,
			host, ownerID, login, id).Scan(&known, &linked, &taken); err != nil || known || !linked || taken {
			return err
		}
		old, _, _, err := lockOrgRow(ctx, tx, host, ownerID, login, kind)
		if err != nil {
			return err
		}
		known = true
		if old != "" { // another copy was first
			return nil
		}
		_, err = renameOrgTx(ctx, tx, host, ownerID, old, login)
		return err
	})
	return known && err == nil, err
}
