package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/workspaces"
)

// LinkWorkspaceSource links the code account a to the organization (workspaces.Store):
// workspaces.ErrLinkedElsewhere when another organization holds it (workspace_sources'
// primary key is the code account), nothing when this one does already.
// The settings version moves on: its repositories' settings come from
// the organization now.
func (db *DB) LinkWorkspaceSource(ctx context.Context, id string, a workspaces.Account, by workspaces.Person) error {
	if a.Host == "" || a.OwnerID == "" {
		return workspaces.ErrNoAccount
	}
	if !isUUID(id) {
		return workspaces.ErrNotFound
	}
	return pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		// The organization's row is locked, so two links at once can't pass
		// the cap together.
		o, err := scanWorkspace(tx.QueryRow(ctx, `SELECT `+workspaceCols+` FROM workspaces WHERE id = $1 FOR UPDATE`, id))
		if errors.Is(err, pgx.ErrNoRows) {
			return workspaces.ErrNotFound
		}
		if err != nil {
			return err
		}
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM workspace_sources WHERE org_id = $1`, id).Scan(&n); err != nil {
			return err
		}
		if n >= workspaces.MaxAccounts {
			return workspaces.ErrTooManyAccounts
		}
		tag, err := tx.Exec(ctx, `INSERT INTO workspace_sources (host, owner_id, org_id, linked_by_id, linked_by_login) VALUES ($1, $2, $3, $4, $5)
			ON CONFLICT (host, owner_id) DO NOTHING`, a.Host, a.OwnerID, id, by.ID, by.Login)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			held, err := linkedWorkspace(ctx, tx, a.Host, a.OwnerID)
			if err != nil {
				return err
			}
			if held == strings.ToLower(id) {
				return nil
			}
			return workspaces.ErrLinkedElsewhere
		}
		if err := dropLoosePeople(ctx, tx, o, a, whoOf(by)); err != nil {
			return err
		}
		if err := fillOrgIDs(ctx, tx, a.Host, a.OwnerID); err != nil {
			return err
		}
		var v int64
		if err := bumpVersion(ctx, tx, &v); err != nil {
			return err
		}
		return addAudit(ctx, tx, whoOf(by), orgLevelRef(o), "code account linked", fmt.Sprintf("Connected %s to workspace %s.", accountName(a), o.Name))
	})
}

// UnlinkWorkspaceSource unlinks the code account a from the organization
// (workspaces.Store): workspaces.ErrNotLinked when it isn't linked to it. Its
// projects stay in the organization, but its repositories leave the
// organization's projects (repository-level settings stay) and no longer
// take the organization's settings, so the settings version moves on.
func (db *DB) UnlinkWorkspaceSource(ctx context.Context, id string, a workspaces.Account, by workspaces.Person) error {
	if a.Host == "" || a.OwnerID == "" {
		return workspaces.ErrNoAccount
	}
	if !isUUID(id) {
		return workspaces.ErrNotFound
	}
	return pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		o, err := scanWorkspace(tx.QueryRow(ctx, `SELECT `+workspaceCols+` FROM workspaces WHERE id = $1 FOR SHARE`, id))
		if errors.Is(err, pgx.ErrNoRows) {
			return workspaces.ErrNotFound
		}
		if err != nil {
			return err
		}
		return unlinkTx(ctx, tx, o, a, whoOf(by), func(left int64) string {
			what := fmt.Sprintf("Disconnected %s from workspace %s.", accountName(a), o.Name)
			if left > 0 {
				what += fmt.Sprintf(" %d repositories left their projects.", left)
			}
			return what
		})
	})
}

// unlinkTx unlinks the code account a from organization o in tx
// (UnlinkWorkspaceSource): workspaces.ErrNotLinked when it isn't linked to it.
// Everyone keeps their role in o (keepPeople). Its
// repositories leave o's projects, the marks of its keys and places
// follow, the settings version moves on, and the audit entry, by who,
// says summary(how many repositories left their projects).
func unlinkTx(ctx context.Context, tx pgx.Tx, o workspaces.Workspace, a workspaces.Account, who Who, summary func(left int64) string) error {
	tag, err := tx.Exec(ctx, `DELETE FROM workspace_sources WHERE host = $1 AND owner_id = $2 AND org_id = $3`, a.Host, a.OwnerID, o.ID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return workspaces.ErrNotLinked
	}
	if err := keepPeople(ctx, tx, o.ID, a); err != nil {
		return err
	}
	// Who has access on a's host is nothing of o's any more.
	if _, err := tx.Exec(ctx, `DELETE FROM workspace_host_people WHERE org_id = $1`, o.ID); err != nil {
		return err
	}
	// A repository belongs to the account whose login starts its name.
	left, err := tx.Exec(ctx, `DELETE FROM project_repos r USING projects p, host_owners h
		WHERE p.id = r.project_id AND p.org_id = $1
		AND h.host = $2 AND h.owner_id = $3 AND h.owner_login <> ''
		AND r.host = h.host AND lower(split_part(r.repo_name, '/', 1)) = lower(h.owner_login)`, o.ID, a.Host, a.OwnerID)
	if err != nil {
		return err
	}
	if err := fillOrgIDs(ctx, tx, a.Host, a.OwnerID); err != nil {
		return err
	}
	var v int64
	if err := bumpVersion(ctx, tx, &v); err != nil {
		return err
	}
	return addAudit(ctx, tx, who, orgLevelRef(o), orgUnlinkedWhat, summary(left.RowsAffected()))
}

// orgUnlinkedWhat is the audit entry of a code account unlinked, by a
// person or because the code host says it can't be reached.
const orgUnlinkedWhat = "code account unlinked"

// UnlinkAccountGone unlinks the code account a from the organization it
// is linked to because its code host says Mergepace can't reach it any
// more (docs/design/orgs, "On a shared server": the app removed from it,
// or a lost connection): as UnlinkWorkspaceSource, by the code host, so its
// repositories stop being served and leave the organization's projects
// while the organization keeps everything else. name is the code account
// as people read it ("GitHub organization mergepace") and why the reason
// ("the app was removed"); the audit entry, listed on the organization's
// page for workspaces.UnlinkedKeep (WorkspaceUnlinked), says "<name> was unlinked on
// <date>: <why>." It answers the organization, and false when the code
// account is linked to none (nothing changes, so a delivery sent again
// changes nothing).
func (db *DB) UnlinkAccountGone(ctx context.Context, a workspaces.Account, name, why string, now time.Time) (workspaces.Workspace, bool, error) {
	if a.Host == "" || a.OwnerID == "" {
		return workspaces.Workspace{}, false, workspaces.ErrNoAccount
	}
	var o workspaces.Workspace
	unlinked := false
	err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		unlinked = false
		var err error
		o, err = scanWorkspace(tx.QueryRow(ctx, `SELECT `+workspaceCols+` FROM workspaces
			WHERE id = (SELECT org_id FROM workspace_sources WHERE host = $1 AND owner_id = $2) FOR SHARE`, a.Host, a.OwnerID))
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		err = unlinkTx(ctx, tx, o, a, CodeHostWho, func(int64) string {
			return fmt.Sprintf("%s was disconnected on %s: %s.", cmp.Or(strings.TrimSpace(name), accountName(a)), now.UTC().Format("2 Jan 2006"), why)
		})
		if errors.Is(err, workspaces.ErrNotLinked) {
			return nil // unlinked meanwhile
		}
		if err == nil {
			err = rememberGone(ctx, tx, o.ID, a)
		}
		unlinked = err == nil
		return err
	})
	if err != nil || !unlinked {
		return workspaces.Workspace{}, false, err
	}
	return o, true, nil
}

var _ workspaces.UnlinkedStore = (*DB)(nil)

// WorkspaceUnlinked lists the code accounts unlinked from the organization
// since since (workspaces.UnlinkedStore), newest first: the audit entries of
// UnlinkWorkspaceSource and UnlinkAccountGone, at most workspaces.MaxAccounts.
func (db *DB) WorkspaceUnlinked(ctx context.Context, id string, since time.Time) ([]workspaces.Unlinked, error) {
	if !isUUID(id) {
		return nil, workspaces.ErrNotFound
	}
	rows, err := db.pool.Query(ctx, `SELECT at, summary, by_login = $4 FROM audit
		WHERE level_kind = 'org' AND level_key = $1 AND what = $2 AND at >= $3
		ORDER BY at DESC, id DESC LIMIT $5`, id, orgUnlinkedWhat, since.UTC(), CodeHostWho.Login, workspaces.MaxAccounts)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanUnlinked)
}

// scanAccount reads a code account from a row of its host, owner ID and
// login (pgx.CollectRows).
func scanAccount(r pgx.CollectableRow) (workspaces.Account, error) {
	var a workspaces.Account
	err := r.Scan(&a.Host, &a.OwnerID, &a.Login)
	return a, err
}

// scanUnlinked reads an unlinked code account from a row of when, the
// audit's words and whether the code host did it (pgx.CollectRows).
func scanUnlinked(r pgx.CollectableRow) (workspaces.Unlinked, error) {
	var u workspaces.Unlinked
	err := r.Scan(&u.At, &u.Text, &u.ByCodeHost)
	return u, err
}

// accountName is a code account as the audit names it: its login, else
// its host and ID.
func accountName(a workspaces.Account) string {
	if a.Login != "" {
		return a.Login
	}
	return a.Host + " " + a.OwnerID
}

// DeleteWorkspace deletes the organization (workspaces.Store): workspaces.ErrHasProjects
// while it has projects (deleted ones waiting for their 30 days count).
// Its keys go first (deleteOrgKeys), then its roles, invite links and
// stops under its ID (deleteWorkspaceRoles), its settings and their history,
// its code accounts are unlinked and its old slugs freed; its places are
// no longer marked as its.
func (db *DB) DeleteWorkspace(ctx context.Context, id string, by workspaces.Person) error {
	if !isUUID(id) {
		return workspaces.ErrNotFound
	}
	return pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		o, err := scanWorkspace(tx.QueryRow(ctx, `SELECT `+workspaceCols+` FROM workspaces WHERE id = $1 FOR UPDATE`, id))
		if errors.Is(err, pgx.ErrNoRows) {
			return workspaces.ErrNotFound
		}
		if err != nil {
			return err
		}
		var has bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM projects WHERE org_id = $1)
			OR EXISTS (SELECT 1 FROM deleted_projects WHERE org_id = $1)`, id).Scan(&has); err != nil {
			return err
		}
		if has {
			return workspaces.ErrHasProjects
		}
		// Its key first: none of its secrets opens from here on.
		rows, err := tx.Query(ctx, `SELECT lower(h.owner_login) FROM workspace_sources l
			JOIN host_owners h ON h.host = l.host AND h.owner_id = l.owner_id
			WHERE l.org_id = $1 AND h.owner_login <> ''`, id)
		if err != nil {
			return err
		}
		logins, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		if _, err := deleteOrgKeys(ctx, tx, o.ID, logins); err != nil {
			return err
		}
		if err := deleteWorkspaceRoles(ctx, tx, []string{o.ID}); err != nil {
			return err
		}
		for _, q := range []string{
			`DELETE FROM level_settings WHERE level_kind = 'org' AND level_key = $1`,
			`DELETE FROM level_settings_history WHERE level_kind = 'org' AND level_key = $1`,
			`UPDATE org_repos SET org_id = NULL WHERE org_id::text = $1`,
			`DELETE FROM workspaces WHERE id::text = $1`,
		} {
			if _, err := tx.Exec(ctx, q, o.ID); err != nil {
				return err
			}
		}
		var v int64
		if err := bumpVersion(ctx, tx, &v); err != nil {
			return err
		}
		return addAudit(ctx, tx, whoOf(by), orgLevelRef(o), "organization deleted", fmt.Sprintf("Deleted workspace %s.", o.Name))
	})
}

// WorkspaceByID is the organization with this ID (workspaces.Store).
func (db *DB) WorkspaceByID(ctx context.Context, id string) (workspaces.Workspace, error) {
	if !isUUID(id) {
		return workspaces.Workspace{}, workspaces.ErrNotFound
	}
	o, err := scanWorkspace(db.pool.QueryRow(ctx, `SELECT `+workspaceCols+` FROM workspaces WHERE id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return workspaces.Workspace{}, workspaces.ErrNotFound
	}
	return o, err
}

// WorkspaceHasSettings says whether workspace id has a setting or a lock of
// its own.
func (db *DB) WorkspaceHasSettings(ctx context.Context, id string) (bool, error) {
	if !isUUID(id) {
		return false, workspaces.ErrNotFound
	}
	var has bool
	err := db.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM level_settings
		WHERE level_kind = 'org' AND level_key = lower($1) AND (value IS NOT NULL OR lock <> 'open'))`, id).Scan(&has)
	return has, err
}

// WorkspaceBySlug is the organization at slug (workspaces.Store), or the one that had
// it until a rename less than workspaces.OldSlugKeep before now (moved).
func (db *DB) WorkspaceBySlug(ctx context.Context, slug string, now time.Time) (workspaces.Workspace, bool, error) {
	o, err := scanWorkspace(db.pool.QueryRow(ctx, `SELECT `+workspaceCols+` FROM workspaces WHERE slug = $1`, slug))
	if err == nil {
		return o, false, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return workspaces.Workspace{}, false, err
	}
	o, err = scanWorkspace(db.pool.QueryRow(ctx, `SELECT `+workspaceCols+` FROM workspaces WHERE id = (SELECT org_id FROM org_old_slugs WHERE slug = $1 AND until > $2)`, slug, now.UTC()))
	if errors.Is(err, pgx.ErrNoRows) {
		return workspaces.Workspace{}, false, workspaces.ErrNotFound
	}
	return o, err == nil, err
}

// WorkspaceOfAccount is the organization the code account (host, ownerID) is
// linked to (workspaces.Store); ok is false when it is linked to none.
func (db *DB) WorkspaceOfAccount(ctx context.Context, host, ownerID string) (workspaces.Workspace, bool, error) {
	o, err := scanWorkspace(db.pool.QueryRow(ctx, `SELECT `+workspaceCols+` FROM workspaces
		WHERE id = (SELECT org_id FROM workspace_sources WHERE host = $1 AND owner_id = $2)`, host, ownerID))
	if errors.Is(err, pgx.ErrNoRows) {
		return workspaces.Workspace{}, false, nil
	}
	return o, err == nil, err
}

// WorkspacesMadeWithNoAccount lists, by name, up to limit organizations the
// person with Mergepace ID madeBy made that have no code account linked:
// the ones whose only member is their maker (docs/design/orgs, "Roles"),
// which no code account leads to. An empty madeBy (Mergepace itself)
// lists none.
func (db *DB) WorkspacesMadeWithNoAccount(ctx context.Context, madeBy string, limit int) ([]workspaces.Workspace, error) {
	if madeBy == "" || limit <= 0 {
		return nil, nil
	}
	rows, err := db.pool.Query(ctx, `SELECT `+workspaceCols+` FROM workspaces o
		WHERE made_by_id = $1 AND NOT EXISTS (SELECT 1 FROM workspace_sources l WHERE l.org_id = o.id)
		ORDER BY lower(name), id LIMIT $2`, madeBy, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (workspaces.Workspace, error) {
		return scanWorkspace(r)
	})
}

// WorkspaceAccounts lists the code accounts linked to the organization
// (workspaces.Store), by host and ID.
func (db *DB) WorkspaceAccounts(ctx context.Context, id string) ([]workspaces.Account, error) {
	if !isUUID(id) {
		return nil, workspaces.ErrNotFound
	}
	rows, err := db.pool.Query(ctx, `SELECT l.host, l.owner_id, coalesce(h.owner_login, '') FROM workspace_sources l
		LEFT JOIN host_owners h ON h.host = l.host AND h.owner_id = l.owner_id
		WHERE l.org_id = $1 ORDER BY l.host, l.owner_id LIMIT $2`, id, workspaces.MaxAccounts)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanAccount)
}

// WorkspaceAccountDelete is one code account whose data DeleteWorkspaceWithData
// asked to delete: its login, as org_deletes keeps it.
type WorkspaceAccountDelete struct {
	Account workspaces.Account
	Org     string
}

// DeleteWorkspaceWithData deletes the organization from its page (#5094;
// docs/design/orgs, "On a shared server": "Deleting an organization"),
// in one transaction: its sealing keys go first (deleteOrgKeys), so none
// of its secrets opens from then on; then the deletion of each linked
// code account's data is asked (AskOrgDelete: its projects, settings below, history,
// connections and key go in batches, as "Delete this organization's
// data" does), then the organization goes with its roles, invite links
// and stops (deleteWorkspaceRoles), its own settings, their history and its audit rows (both kinds: under its ID and under each
// code account's key, host:ID), its links (so its code accounts are
// unlinked) and its old slugs. Its projects no longer name it: the
// deletions remove them. A code account with no login known can't be
// asked by name: nothing is deleted then (ErrNoAccountLogin), so nothing
// of it is left behind unseen. The server's audit keeps that it was
// deleted, and by whom. It answers the deletions asked.
func (db *DB) DeleteWorkspaceWithData(ctx context.Context, id string, by workspaces.Person, now time.Time) ([]WorkspaceAccountDelete, error) {
	if !isUUID(id) {
		return nil, workspaces.ErrNotFound
	}
	var asked []WorkspaceAccountDelete
	err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		asked = nil
		o, err := scanWorkspace(tx.QueryRow(ctx, `SELECT `+workspaceCols+` FROM workspaces WHERE id = $1 FOR UPDATE`, id))
		if errors.Is(err, pgx.ErrNoRows) {
			return workspaces.ErrNotFound
		}
		if err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT l.host, l.owner_id, coalesce(h.owner_login, '') FROM workspace_sources l
			LEFT JOIN host_owners h ON h.host = l.host AND h.owner_id = l.owner_id
			WHERE l.org_id = $1 ORDER BY l.host, l.owner_id`, id)
		if err != nil {
			return err
		}
		accounts, err := pgx.CollectRows(rows, scanAccount)
		if err != nil {
			return err
		}
		logins := make([]string, 0, len(accounts))
		for _, a := range accounts {
			if strings.TrimSpace(a.Login) == "" {
				return ErrNoAccountLogin
			}
			logins = append(logins, a.Login)
		}
		// Its key first, before its data is asked to go: none of its
		// secrets opens from here on (docs/design/orgs, "On a shared
		// server").
		if _, err := deleteOrgKeys(ctx, tx, o.ID, logins); err != nil {
			return err
		}
		keys := []string{o.ID}
		for _, a := range accounts {
			d, err := askOrgDelete(ctx, tx, OrgDelete{Org: a.Login, Host: a.Host, OwnerID: a.OwnerID, By: by.Login}, now)
			if err != nil {
				return err
			}
			asked = append(asked, WorkspaceAccountDelete{Account: a, Org: d.Org})
			keys = append(keys, a.Host+":"+a.OwnerID)
		}
		if err := deleteWorkspaceRoles(ctx, tx, keys); err != nil {
			return err
		}
		for _, q := range []string{
			`DELETE FROM level_settings WHERE level_kind = 'org' AND level_key = ANY($1)`,
			`DELETE FROM level_settings_history WHERE level_kind = 'org' AND level_key = ANY($1)`,
			`DELETE FROM audit WHERE level_kind = 'org' AND level_key = ANY($1)`,
		} {
			if _, err := tx.Exec(ctx, q, keys); err != nil {
				return err
			}
		}
		for _, q := range []string{
			`UPDATE projects SET org_id = NULL WHERE org_id::text = $1`,
			`UPDATE deleted_projects SET org_id = NULL WHERE org_id::text = $1`,
			`UPDATE org_repos SET org_id = NULL WHERE org_id::text = $1`,
			`DELETE FROM workspaces WHERE id::text = $1`,
		} {
			if _, err := tx.Exec(ctx, q, o.ID); err != nil {
				return err
			}
		}
		var v int64
		if err := bumpVersion(ctx, tx, &v); err != nil {
			return err
		}
		// Its own audit rows are gone: the server's keeps that it was.
		return addAudit(ctx, tx, whoOf(by), levels.Ref{Kind: levels.Server}, "organization deleted",
			fmt.Sprintf("Deleted workspace %s and asked to delete the data of its %d connected accounts.", o.Name, len(asked)))
	})
	if err != nil {
		return nil, err
	}
	return asked, nil
}

// deleteWorkspaceRoles deletes, in tx, the roles (grants), invite links
// and stops of group roles (grant_stops) kept at the organization level
// under any of keys (#1154): the workspace's own ID, and for
// DeleteWorkspaceWithData its code accounts' keys too, so nobody keeps a
// role in a workspace that is gone.
func deleteWorkspaceRoles(ctx context.Context, tx pgx.Tx, keys []string) error {
	for _, table := range []string{"grants", "invites", "grant_stops"} {
		if _, err := tx.Exec(ctx, `DELETE FROM `+table+` WHERE level = 'org' AND level_id = ANY($1)`, keys); err != nil {
			return err
		}
	}
	return nil
}

// ErrNoAccountLogin is DeleteWorkspaceWithData's refusal when a linked code
// account's login isn't known yet.
var ErrNoAccountLogin = errors.New("Mergepace doesn't know the name of one of this workspace's accounts yet, so it can't delete its data. Open one of its repositories here, then try again.")

// WorkspaceProjectRepoCounts is how many repositories the organization's
// projects hold, by the code account they're under (its login in lower
// case, the first part of each repository's name): "3 repositories in
// projects" on its Linked tab.
func (db *DB) WorkspaceProjectRepoCounts(ctx context.Context, id string) (map[string]int, error) {
	if !isUUID(id) {
		return nil, workspaces.ErrNotFound
	}
	rows, err := db.pool.Query(ctx, `SELECT lower(split_part(r.repo_name, '/', 1)), count(*) FROM project_repos r
		JOIN projects p ON p.id = r.project_id WHERE p.org_id = $1 AND r.repo_name <> '' GROUP BY 1`, id)
	if err != nil {
		return nil, err
	}
	out := map[string]int{}
	for rows.Next() {
		var login string
		var n int
		if err := rows.Scan(&login, &n); err != nil {
			rows.Close()
			return nil, err
		}
		out[login] = n
	}
	return out, rows.Err()
}
