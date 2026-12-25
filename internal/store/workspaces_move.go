package store

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/workspaces"
)

// MoveWorkspaceSource moves the code account a from the workspace from to the
// workspace to, in one transaction (docs/design/workspace, "Connected
// source"; #1199), so a failed move changes nothing:
//
//   - its sealing key and its places go with it (fillOrgIDs), and so do its
//     launchers and this period's counts, which are kept under the account;
//   - its repositories keep their own changes and leave from's projects;
//   - roles, invites and stops of group roles that from kept under the
//     account's key stay with from (keepRoles): they were given on from, and
//     left under that key they would count on everything in to;
//   - the settings version moves on, so its repositories take to's rules at
//     once, and each workspace's history says what happened, neither naming
//     the other: its readers may not know of it.
//
// workspaces.ErrNotLinked when a isn't in from (moved meanwhile),
// ErrLinkedElsewhere when from and to are the same, ErrNotFound when either
// is gone and ErrTooManyAccounts when to is full. Who may is the caller's to
// check: an Admin of both (workspaces.MayMove), after the preview.
func (db *DB) MoveWorkspaceSource(ctx context.Context, from, to string, a workspaces.Account, by workspaces.Person) (workspaces.Workspace, error) {
	switch {
	case a.Host == "" || a.OwnerID == "":
		return workspaces.Workspace{}, workspaces.ErrNoAccount
	case !isUUID(from) || !isUUID(to):
		return workspaces.Workspace{}, workspaces.ErrNotFound
	case strings.EqualFold(from, to):
		return workspaces.Workspace{}, workspaces.ErrLinkedElsewhere
	}
	var joined workspaces.Workspace
	err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		// Both rows, always in the order of their IDs: two moves the other
		// way round never wait on each other, and two into one workspace
		// can't pass the cap together.
		rows, err := tx.Query(ctx, `SELECT `+workspaceCols+` FROM workspaces WHERE id = ANY($1::uuid[]) ORDER BY id FOR UPDATE`, []string{from, to})
		if err != nil {
			return err
		}
		both, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (workspaces.Workspace, error) { return scanWorkspace(r) })
		if err != nil {
			return err
		}
		if len(both) != 2 {
			return workspaces.ErrNotFound
		}
		was, o := both[0], both[1]
		if !strings.EqualFold(was.ID, from) {
			was, o = o, was
		}
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM workspace_sources WHERE org_id = $1`, o.ID).Scan(&n); err != nil {
			return err
		}
		if n >= workspaces.MaxAccounts {
			return workspaces.ErrTooManyAccounts
		}
		// One Mergepace made by itself and nobody set up holds nothing else:
		// left with no account, nobody could ever open it, so it goes too.
		var fresh bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM workspaces o WHERE o.id = $1 AND `+notSetUp+`)`, was.ID).Scan(&fresh); err != nil {
			return err
		}
		// It leaves as Disconnect has it leave: its projects, its key's mark
		// and the settings version, with from's history.
		if err := unlinkTx(ctx, tx, was, a, whoOf(by), func(left int64) string {
			what := fmt.Sprintf("Moved %s to another workspace.", accountName(a))
			if left > 0 {
				what += fmt.Sprintf(" %d repositories left their projects.", left)
			}
			return what
		}); err != nil {
			return err
		}
		if err := keepRoles(ctx, tx, was.ID, a); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO workspace_sources (host, owner_id, org_id, linked_by_id, linked_by_login) VALUES ($1, $2, $3, $4, $5)`,
			a.Host, a.OwnerID, o.ID, by.ID, by.Login); err != nil {
			return err
		}
		if err := fillOrgIDs(ctx, tx, a.Host, a.OwnerID); err != nil {
			return err
		}
		var v int64
		if err := bumpVersion(ctx, tx, &v); err != nil {
			return err
		}
		if fresh {
			if _, err := tx.Exec(ctx, `DELETE FROM workspaces WHERE id = $1`, was.ID); err != nil {
				return err
			}
		}
		joined = o
		return addAudit(ctx, tx, whoOf(by), orgLevelRef(o), "code account linked",
			fmt.Sprintf("Moved %s here from another workspace.", accountName(a)))
	})
	if err != nil {
		return workspaces.Workspace{}, err
	}
	return joined, nil
}

// keepRoles keeps, in tx, what workspace id gave people under the key of the
// code account a, which has just left it: the roles, open invite links and
// stops of group roles go under the key of another of its accounts (its
// People lists them there), or under its own ID when it has none left.
// Someone with a role under both keys keeps the higher one, and a stop is
// never lost. An emailed invite's address stays sealed as it was
// (Invite.AddressSealID).
func keepRoles(ctx context.Context, tx pgx.Tx, id string, a workspaces.Account) error {
	gone, key := OrgKey(a.Host, a.OwnerID), id
	err := tx.QueryRow(ctx, `SELECT host || ':' || owner_id FROM workspace_sources WHERE org_id = $1 ORDER BY host, owner_id LIMIT 1`, id).Scan(&key)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	const rank = `coalesce(array_position(ARRAY['viewer', 'member', 'admin', 'owner'], %s.role), 0)`
	for _, q := range []string{
		`INSERT INTO grants (level, level_id, grantee_kind, grantee, code_host, code_host_user_id, provider_config, tenant, role, by, by_login, at)
			SELECT level, $2, grantee_kind, grantee, code_host, code_host_user_id, provider_config, tenant, role, by, by_login, at
			FROM grants WHERE level = 'org' AND level_id = $1
			ON CONFLICT (level, level_id, grantee_kind, grantee) DO UPDATE SET role = EXCLUDED.role, by = EXCLUDED.by, by_login = EXCLUDED.by_login, at = EXCLUDED.at
			WHERE ` + fmt.Sprintf(rank, "grants") + ` < ` + fmt.Sprintf(rank, "EXCLUDED"),
		`INSERT INTO grant_stops (level, level_id, account_id, by, by_login, at)
			SELECT level, $2, account_id, by, by_login, at FROM grant_stops WHERE level = 'org' AND level_id = $1
			ON CONFLICT (level, level_id, account_id) DO UPDATE SET by = EXCLUDED.by, by_login = EXCLUDED.by_login, at = EXCLUDED.at
			WHERE grant_stops.at < EXCLUDED.at`,
	} {
		if _, err := tx.Exec(ctx, q, gone, key); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE invites SET level_id = $2,
			address_seal = CASE WHEN address IS NOT NULL AND address_seal = '' THEN $3 ELSE address_seal END
		WHERE level = 'org' AND level_id = $1`, gone, key, InviteAddressSealID(levels.Org, gone)); err != nil {
		return err
	}
	for _, table := range []string{"grants", "grant_stops"} {
		if _, err := tx.Exec(ctx, `DELETE FROM `+table+` WHERE level = 'org' AND level_id = $1`, gone); err != nil {
			return err
		}
	}
	return nil
}
