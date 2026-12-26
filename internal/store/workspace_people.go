package store

// The people of a workspace (#1432): roles (grants), invites and stops of
// group roles belong to the workspace itself and are kept under its ID,
// whichever of its accounts they were given through, so connecting, moving
// or disconnecting an account changes nobody's role. Rows under an
// account's key (OrgKey) are those of an account in no workspace, or
// written by a server copy from before migration 0229: every read finds
// them (grantLevelKeys), and they move or go when the account's workspace
// changes (keepPeople, dropLoosePeople).

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/hostconnect"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/workspaces"
)

// peopleKey is the key the people of the level kind/id are kept under: the
// workspace's ID, asked by it or by the key of an account in it; id itself
// for an account in no workspace.
func peopleKey(ctx context.Context, tx pgx.Tx, level levels.Kind, id string) (string, error) {
	if level != levels.Org {
		return id, nil
	}
	key := id
	err := tx.QueryRow(ctx, `SELECT coalesce((SELECT org_id::text FROM workspace_sources WHERE host || ':' || owner_id = $1),
		(SELECT o.id::text FROM workspaces o WHERE o.id::text = lower($1)), $1)`, id).Scan(&key)
	return key, err
}

// keepPeople keeps, in tx, what is still kept under the code account a's key
// with workspace id: its roles, invites and stops go under the workspace's
// ID. Someone with a role under both keeps the higher one, and a stop is
// never lost. An emailed invite's address stays sealed as it was
// (Invite.AddressSealID).
func keepPeople(ctx context.Context, tx pgx.Tx, id string, a workspaces.Account) error {
	from, to := OrgKey(a.Host, a.OwnerID), strings.ToLower(id)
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
		if _, err := tx.Exec(ctx, q, from, to); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE invites SET level_id = $2,
			address_seal = CASE WHEN address IS NOT NULL AND address_seal = '' THEN $3 ELSE address_seal END
		WHERE level = 'org' AND level_id = $1`, from, to, InviteAddressSealID(levels.Org, from)); err != nil {
		return err
	}
	for _, table := range []string{"grants", "grant_stops"} {
		if _, err := tx.Exec(ctx, `DELETE FROM `+table+` WHERE level = 'org' AND level_id = $1`, from); err != nil {
			return err
		}
	}
	return nil
}

// dropLoosePeople removes, in tx, what was given on the code account a while
// it was in no workspace, as it joins o: connecting an account never gives
// anyone a role in the workspace. o's history says how many went, by who.
func dropLoosePeople(ctx context.Context, tx pgx.Tx, o workspaces.Workspace, a workspaces.Account, who Who) error {
	key := OrgKey(a.Host, a.OwnerID)
	roles, err := tx.Exec(ctx, `DELETE FROM grants WHERE level = 'org' AND level_id = $1`, key)
	if err != nil {
		return err
	}
	var open int64
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM invites WHERE level = 'org' AND level_id = $1
		AND used_at IS NULL AND withdrawn_at IS NULL AND expires > now()`, key).Scan(&open); err != nil {
		return err
	}
	for _, table := range []string{"invites", "grant_stops"} {
		if _, err := tx.Exec(ctx, `DELETE FROM `+table+` WHERE level = 'org' AND level_id = $1`, key); err != nil {
			return err
		}
	}
	if roles.RowsAffected() == 0 && open == 0 {
		return nil
	}
	return addAudit(ctx, tx, who, orgLevelRef(o), "roles removed",
		fmt.Sprintf("Removed %s given on %s before it was connected here. Connecting an account gives no one a role.",
			peopleCount(roles.RowsAffected(), open), accountName(a)))
}

// peopleCount is "2 roles and 1 open invite".
func peopleCount(roles, invites int64) string {
	count := func(n int64, one string) string {
		if n == 1 {
			return "1 " + one
		}
		return fmt.Sprintf("%d %ss", n, one)
	}
	return count(roles, "role") + " and " + count(invites, "open invite")
}

// rememberGone keeps, in tx, that the code account a was the only one of
// workspace id when its code host said Mergepace can't reach it any more, so
// it finds the workspace again (workspaceAgain).
func rememberGone(ctx context.Context, tx pgx.Tx, id string, a workspaces.Account) error {
	_, err := tx.Exec(ctx, `INSERT INTO workspace_sources_gone (host, owner_id, org_id, at)
		SELECT $1, $2, $3::uuid, now() WHERE NOT EXISTS (SELECT 1 FROM workspace_sources WHERE org_id = $3::uuid)
		ON CONFLICT (host, owner_id) DO UPDATE SET org_id = EXCLUDED.org_id, at = EXCLUDED.at`, a.Host, a.OwnerID, id)
	return err
}

// workspaceAgain is the workspace the code account (host, ownerID) was the
// only one of when it went (rememberGone), "" when there is none or another
// account is in it now. The workspace's row is locked until tx ends.
func workspaceAgain(ctx context.Context, tx pgx.Tx, host, ownerID string) (string, error) {
	var id string
	err := tx.QueryRow(ctx, `SELECT o.id::text FROM workspaces o JOIN workspace_sources_gone g ON g.org_id = o.id
		WHERE g.host = $1 AND g.owner_id = $2 AND NOT EXISTS (SELECT 1 FROM workspace_sources s WHERE s.org_id = o.id)
		FOR UPDATE OF o`, host, ownerID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return id, err
}

// orgPeopleKeys is orgGrantKeys with the ID of the workspace the
// organization is, or was when it went, the only account of: its people go
// with its data, and those of a workspace other accounts are in stay.
func orgPeopleKeys(ctx context.Context, tx pgx.Tx, d OrgDelete) ([]string, error) {
	keys, err := orgGrantKeys(ctx, tx, d)
	if err != nil || len(keys) == 0 {
		return keys, err
	}
	rows, err := tx.Query(ctx, `SELECT x.org_id::text FROM (
			SELECT org_id FROM workspace_sources WHERE host = $1 AND owner_id = $2
			UNION SELECT org_id FROM workspace_sources_gone WHERE host = $1 AND owner_id = $2) x
		WHERE NOT EXISTS (SELECT 1 FROM workspace_sources s WHERE s.org_id = x.org_id AND NOT (s.host = $1 AND s.owner_id = $2))`,
		d.Host, d.OwnerID)
	if err != nil {
		return nil, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	return append(keys, ids...), err
}

// maxWorkspaceRepos caps the names WorkspaceRepoNames reads.
const maxWorkspaceRepos = 500

// WorkspaceRepoNames is the repositories workspace id uses, by name (in
// lower case) and at most maxWorkspaceRepos: those of its accounts on the
// main host, and those of its connected groups on the others. A row's org_id
// is empty when its account's login wasn't known as it was added, so the
// account is looked up by its login too. It reads only the database, so it
// says which there are, never what a person may open.
func (db *DB) WorkspaceRepoNames(ctx context.Context, id string) ([]string, error) {
	if !isUUID(id) {
		return nil, workspaces.ErrNotFound
	}
	rows, err := db.pool.Query(ctx, `SELECT '', repo FROM org_repos WHERE org_id = $1 AND freed IS NULL
		UNION SELECT '', r.repo FROM workspace_sources l JOIN host_owners h ON h.host = l.host AND h.owner_id = l.owner_id
			JOIN org_repos r ON r.org = lower(h.owner_login) AND r.org_id IS NULL AND r.freed IS NULL
			WHERE l.org_id = $1 AND h.owner_login <> '' AND org_id_of_login(r.org) = $1
		UNION SELECT r.host, r.repo_path FROM host_connection_repos r JOIN host_connections c ON c.id = r.connection_id
			JOIN workspace_sources s ON s.host = c.host AND s.owner_id = c.owner_id WHERE s.org_id = $1
		ORDER BY 1, 2 LIMIT $2`, id, maxWorkspaceRepos)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (string, error) {
		var host, name string
		err := r.Scan(&host, &name)
		if host != "" {
			name = hostconnect.RepoName(host, strings.ToLower(name))
		}
		return name, err
	})
}
