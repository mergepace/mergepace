package store

// Workspaces (docs/design/orgs/README.md, build step 2, and
// docs/design/workspace/README.md; migrations 0158_orgs_made_in_mergepace.sql
// and 0197_workspaces.sql say what each table holds): workspaces, the code
// accounts connected to them (workspace_sources, at most one workspace
// each) and their old slugs.
//
// Callers still name an organization's level by its code account
// (OrgKey: host:owner_id, as the code host gives it; moving them onto
// organization IDs is #5093): the settings rows of that level are kept
// under the organization the code account is linked to (orgSettingsKey),
// and saving one makes that organization when the code account has none
// yet (ensureWorkspace), named after its login, so nothing changes for them.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/orglimits"
	"github.com/mergepace/mergepace/internal/workspaces"
)

var _ workspaces.Store = (*DB)(nil)

// orgNamesLock is the advisory lock (in a transaction) under which an
// organization is made, renamed or given a slug, so two never take the
// same name or slug, an old slug included.
const orgNamesLock = `SELECT pg_advisory_xact_lock(hashtextextended('orgs:names', 0))`

// maxSlugTries caps the WithSuffix tries for a free slug or name.
const maxSlugTries = 1000

// workspaceCols are the columns scanWorkspace reads.
const workspaceCols = `id::text, name, slug, made_by_id, made_by_login, made_at`

func scanWorkspace(row pgx.Row) (workspaces.Workspace, error) {
	var o workspaces.Workspace
	err := row.Scan(&o.ID, &o.Name, &o.Slug, &o.MadeBy.ID, &o.MadeBy.Login, &o.MadeAt)
	return o, err
}

// whoOf is the person as the audit records them: Mergepace itself when
// empty.
func whoOf(p workspaces.Person) Who {
	if p.ID == "" && p.Login == "" {
		return ServerWho
	}
	return Who(p)
}

// orgLevelRef is the organization's level as its own audit names it.
func orgLevelRef(o workspaces.Workspace) levels.Ref {
	return levels.Ref{Kind: levels.Org, ID: o.ID, Name: o.Name}
}

// orgSettingsKey is the key level's settings rows are kept under: for an
// organization named by its code account (OrgKey), the ID of the
// organization it is linked to, "" when it is linked to none (no rows
// have that key: the level has nothing set); for an organization ID, the
// ID; for any other level, its key as stored (storedRef).
func orgSettingsKey(ctx context.Context, q queryRower, level levels.Ref) (string, error) {
	level = storedRef(level)
	if level.Kind != levels.Org {
		return level.ID, nil
	}
	if isUUID(level.ID) {
		return strings.ToLower(level.ID), nil
	}
	var id string
	err := q.QueryRow(ctx, `SELECT org_id::text FROM workspace_sources WHERE host || ':' || owner_id = $1`, level.ID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return id, err
}

// orgSettingsKeyMaking is orgSettingsKey for a change: a code account
// linked to no organization gets one first (ensureWorkspace).
func orgSettingsKeyMaking(ctx context.Context, tx pgx.Tx, level levels.Ref) (string, error) {
	key, err := orgSettingsKey(ctx, tx, level)
	if err != nil || key != "" || level.Kind != levels.Org {
		return key, err
	}
	var host, ownerID, login string
	err = tx.QueryRow(ctx, `SELECT host, owner_id, owner_login FROM host_owners WHERE host || ':' || owner_id = $1 LIMIT 1`, level.ID).Scan(&host, &ownerID, &login)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		i := strings.LastIndexByte(level.ID, ':')
		if i <= 0 || i == len(level.ID)-1 {
			return "", fmt.Errorf("The organization's key %q isn't a code host and owner ID. Read it from the code host again.", level.ID)
		}
		host, ownerID = level.ID[:i], level.ID[i+1:]
	case err != nil:
		return "", err
	}
	return ensureWorkspace(ctx, tx, host, ownerID, cmp.Or(login, level.Name))
}

// ensureWorkspace is the ID of the organization the code account (host,
// ownerID) is linked to, making an organization for it when there is
// none: named after login (else the host and ID), its slug from the
// name, the first free one of each. It writes no host_owners row: that
// row holds only what the code host says.
func ensureWorkspace(ctx context.Context, tx pgx.Tx, host, ownerID, login string) (string, error) {
	if host == "" || ownerID == "" {
		return "", workspaces.ErrNoAccount
	}
	id, err := linkedWorkspace(ctx, tx, host, ownerID)
	if err != nil || id != "" {
		return id, err
	}
	if _, err := tx.Exec(ctx, orgNamesLock); err != nil {
		return "", err
	}
	// Linked by another transaction while this one waited for the lock.
	if id, err := linkedWorkspace(ctx, tx, host, ownerID); err != nil || id != "" {
		return id, err
	}
	// The one it was the only account of, when the app was removed and is
	// installed again: as it was, its people included.
	if id, err := workspaceAgain(ctx, tx, host, ownerID); err != nil {
		return "", err
	} else if id != "" {
		if err := joinWorkspace(ctx, tx, id, host, ownerID); err != nil {
			return "", err
		}
		// Its settings count again, so the settings version moves on.
		var v int64
		return id, bumpVersion(ctx, tx, &v)
	}
	base, err := workspaces.CheckName(login)
	if err != nil {
		// As the migration does: cut by characters, then trim spaces.
		base = host + " " + ownerID
		if r := []rune(base); len(r) > workspaces.MaxName {
			base = string(r[:workspaces.MaxName])
		}
		base = strings.TrimSpace(base)
	}
	name, err := freeName(ctx, tx, base, host)
	if err != nil {
		return "", err
	}
	o, err := makeWorkspaceTx(ctx, tx, name, workspaces.SlugFrom(cmp.Or(login, host+"-"+ownerID)), workspaces.Person{})
	if err != nil {
		return "", err
	}
	return o.ID, joinWorkspace(ctx, tx, o.ID, host, ownerID)
}

// joinWorkspace puts the code account (host, ownerID), in none, in its own
// workspace id, with the roles given on it before (keepPeople).
func joinWorkspace(ctx context.Context, tx pgx.Tx, id, host, ownerID string) error {
	if _, err := tx.Exec(ctx, `INSERT INTO workspace_sources (host, owner_id, org_id) VALUES ($1, $2, $3)`, host, ownerID, id); err != nil {
		return err
	}
	if err := keepPeople(ctx, tx, id, workspaces.Account{Host: host, OwnerID: ownerID}); err != nil {
		return err
	}
	return fillOrgIDs(ctx, tx, host, ownerID)
}

// ownerSeen is a code account seen with login (an installation, the
// one-time copy): it is linked to the server file's organization when the
// file named it (applyPendingLink), else gets its organization when it
// has none (ensureWorkspace); that organization's file projects are set
// (setFileProjectsOf);
// and its keys and places the organization's ID (fillOrgIDs).
func ownerSeen(ctx context.Context, tx pgx.Tx, host, ownerID, login string) error {
	// A pending link from the server file first, so the code account
	// joins the file's organization rather than one of its own.
	if err := applyPendingLink(ctx, tx, host, ownerID, login); err != nil {
		return err
	}
	id, err := ensureWorkspace(ctx, tx, host, ownerID, login)
	if err != nil {
		return err
	}
	if err := fillOrgIDs(ctx, tx, host, ownerID); err != nil {
		return err
	}
	// Its organization's file projects take the repositories known now
	// (the one-time copy has just read this one's ID).
	return setFileProjectsOf(ctx, tx, id)
}

// linkedWorkspace is the organization (host, ownerID) is linked to, "" for none.
func linkedWorkspace(ctx context.Context, q queryRower, host, ownerID string) (string, error) {
	var id string
	err := q.QueryRow(ctx, `SELECT org_id::text FROM workspace_sources WHERE host = $1 AND owner_id = $2`, host, ownerID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return id, err
}

// freeName is base, or the first of "base (host 2)", "base (host 3)" …
// no organization has (whatever the letter case), as the migration names
// them.
func freeName(ctx context.Context, tx pgx.Tx, base, host string) (string, error) {
	for n := 1; n <= maxSlugTries; n++ {
		name := base
		if n > 1 {
			suffix := fmt.Sprintf(" (%s %d)", host, n)
			r := []rune(base)
			if keep := workspaces.MaxName - len([]rune(suffix)); len(r) > keep {
				if keep < 1 {
					keep = 1
				}
				r = r[:keep]
			}
			name = strings.TrimSpace(string(r)) + suffix
			if len([]rune(name)) > workspaces.MaxName {
				name = string([]rune(name)[:workspaces.MaxName])
			}
		}
		var taken bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM workspaces WHERE lower(btrim(name)) = lower(btrim($1)))`, name).Scan(&taken); err != nil {
			return "", err
		}
		if !taken {
			return name, nil
		}
	}
	return "", workspaces.ErrNameTaken
}

// freeSlug is slug, or the first WithSuffix of it, that no organization
// but self ("" for none) has or had in the last OldSlugKeep. Old slugs
// past their time are dropped first. Within orgNamesLock.
func freeSlug(ctx context.Context, tx pgx.Tx, slug, self string, now time.Time) (string, error) {
	if err := workspaces.CheckSlug(slug); err != nil {
		return "", err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM org_old_slugs WHERE until <= $1`, now.UTC()); err != nil {
		return "", err
	}
	for n := 1; n <= maxSlugTries; n++ {
		s := slug
		if n > 1 {
			s = workspaces.WithSuffix(slug, n)
		}
		var taken bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM workspaces WHERE slug = $1 AND id::text <> $2)
			OR EXISTS (SELECT 1 FROM org_old_slugs WHERE slug = $1 AND org_id::text <> $2)`, s, self).Scan(&taken); err != nil {
			return "", err
		}
		if !taken {
			return s, nil
		}
	}
	return "", workspaces.ErrSlugTaken
}

// makeWorkspaceTx makes the organization within tx, under orgNamesLock (taken
// by the caller).
func makeWorkspaceTx(ctx context.Context, tx pgx.Tx, name, slug string, by workspaces.Person) (workspaces.Workspace, error) {
	now := time.Now()
	slug, err := freeSlug(ctx, tx, slug, "", now)
	if err != nil {
		return workspaces.Workspace{}, err
	}
	id, err := newUUIDv7(now)
	if err != nil {
		return workspaces.Workspace{}, err
	}
	o, err := scanWorkspace(tx.QueryRow(ctx, `INSERT INTO workspaces (id, name, slug, made_by_id, made_by_login) VALUES ($1, $2, $3, $4, $5)
		RETURNING `+workspaceCols, id, name, slug, by.ID, by.Login))
	if err != nil {
		return workspaces.Workspace{}, workspaceNameErr(err)
	}
	return o, addAudit(ctx, tx, whoOf(by), orgLevelRef(o), "organization made", fmt.Sprintf("Made workspace %s.", o.Name))
}

// workspaceNameErr turns a unique violation of a name or slug into its refusal.
func workspaceNameErr(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		switch pgErr.ConstraintName {
		case "workspaces_name":
			return workspaces.ErrNameTaken
		case "workspaces_slug":
			return workspaces.ErrSlugTaken
		}
	}
	return err
}

// fillOrgIDs gives the code account's org_keys and org_repos rows (by its
// login) the ID of the organization it is linked to now, or none when it
// is linked to none or another host's account has the same login
// (org_id_of_login, migration 0158; their triggers do it when a row is
// added or its login changes).
func fillOrgIDs(ctx context.Context, tx pgx.Tx, host, ownerID string) error {
	var login string
	err := tx.QueryRow(ctx, `SELECT lower(owner_login) FROM host_owners WHERE host = $1 AND owner_id = $2`, host, ownerID).Scan(&login)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && login == "") {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE org_keys SET org_id = org_id_of_login(org) WHERE org = $1`, login); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE org_repos SET org_id = org_id_of_login(org) WHERE org = $1`, login)
	return err
}

// MakeWorkspace makes an organization named name (workspaces.Store), at slug or the
// first free workspaces.WithSuffix of it. workspaces.ErrNameTaken when another
// organization has the name, whatever the letter case, and
// *orglimits.FullError (orglimits.OrgsPerAccount) when by has made as
// many as the server allows each person (workspacesMadeRoom).
func (db *DB) MakeWorkspace(ctx context.Context, name, slug string, by workspaces.Person) (workspaces.Workspace, error) {
	name, err := workspaces.CheckName(name)
	if err != nil {
		return workspaces.Workspace{}, err
	}
	var o workspaces.Workspace
	err = pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, orgNamesLock); err != nil {
			return err
		}
		var taken bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM workspaces WHERE lower(name) = lower($1))`, name).Scan(&taken); err != nil {
			return err
		}
		if taken {
			return workspaces.ErrNameTaken
		}
		if err := db.workspacesMadeRoom(ctx, tx, by); err != nil {
			return err
		}
		var err error
		o, err = makeWorkspaceTx(ctx, tx, name, slug, by)
		return err
	})
	return o, err
}

// workspacesMadeRoom refuses another organization made by by when the
// organizations by made that still exist reach the server's cap on
// organizations one person may make (orglimits.OrgsPerAccount; docs/design/orgs,
// "On a shared server"), with *orglimits.FullError. It runs under the
// names' lock (orgNamesLock), so two makes at once can't both take the
// last place. Mergepace itself (no account ID: the move from code
// accounts, the server file) isn't counted: nobody chose to make those.
func (db *DB) workspacesMadeRoom(ctx context.Context, tx pgx.Tx, by workspaces.Person) error {
	c := db.limits().OrgsPerAccount()
	if c <= 0 || by.ID == "" {
		return nil
	}
	var n int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM workspaces WHERE made_by_id = $1`, by.ID).Scan(&n); err != nil {
		return err
	}
	if n >= c {
		return &orglimits.FullError{Org: by.Login, Kind: orglimits.OrgsPerAccount, Cap: c}
	}
	return nil
}

// RenameWorkspace renames the organization (workspaces.Store) and moves it to slug or
// the first free workspaces.WithSuffix of it; its old slug redirects to it for
// workspaces.OldSlugKeep. Its own old slug can be taken back.
func (db *DB) RenameWorkspace(ctx context.Context, id, name, slug string, by workspaces.Person, now time.Time) (workspaces.Workspace, error) {
	name, err := workspaces.CheckName(name)
	if err != nil {
		return workspaces.Workspace{}, err
	}
	if !isUUID(id) {
		return workspaces.Workspace{}, workspaces.ErrNotFound
	}
	var o workspaces.Workspace
	err = pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, orgNamesLock); err != nil {
			return err
		}
		was, err := scanWorkspace(tx.QueryRow(ctx, `SELECT `+workspaceCols+` FROM workspaces WHERE id = $1 FOR UPDATE`, id))
		if errors.Is(err, pgx.ErrNoRows) {
			return workspaces.ErrNotFound
		}
		if err != nil {
			return err
		}
		var taken bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM workspaces WHERE lower(name) = lower($1) AND id <> $2)`, name, id).Scan(&taken); err != nil {
			return err
		}
		if taken {
			return workspaces.ErrNameTaken
		}
		o, err = renameMadeWorkspaceTx(ctx, tx, was, name, slug, by, now)
		return err
	})
	return o, err
}

// renameMadeWorkspaceTx renames organization was (its row locked, the names' lock
// taken, the new name checked free) to name and slug, or the first free
// workspaces.WithSuffix of slug, keeping its old slug for workspaces.OldSlugKeep.
func renameMadeWorkspaceTx(ctx context.Context, tx pgx.Tx, was workspaces.Workspace, name, slug string, by workspaces.Person, now time.Time) (workspaces.Workspace, error) {
	to := was.Slug
	if slug != was.Slug {
		var err error
		if to, err = freeSlug(ctx, tx, slug, was.ID, now); err != nil {
			return workspaces.Workspace{}, err
		}
	}
	if name == was.Name && to == was.Slug {
		return was, nil
	}
	if to != was.Slug {
		if _, err := tx.Exec(ctx, `DELETE FROM org_old_slugs WHERE slug = $1 AND org_id = $2`, to, was.ID); err != nil {
			return workspaces.Workspace{}, err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO org_old_slugs (slug, org_id, until) VALUES ($1, $2, $3)
			ON CONFLICT (slug) DO UPDATE SET org_id = EXCLUDED.org_id, until = EXCLUDED.until`, was.Slug, was.ID, now.Add(workspaces.OldSlugKeep).UTC()); err != nil {
			return workspaces.Workspace{}, err
		}
	}
	o, err := scanWorkspace(tx.QueryRow(ctx, `UPDATE workspaces SET name = $2, slug = $3 WHERE id = $1 RETURNING `+workspaceCols, was.ID, name, to))
	if err != nil {
		return workspaces.Workspace{}, workspaceNameErr(err)
	}
	// The name and slug are kept with the settings chains (StoredChain).
	var v int64
	if err := bumpVersion(ctx, tx, &v); err != nil {
		return workspaces.Workspace{}, err
	}
	return o, addAudit(ctx, tx, whoOf(by), orgLevelRef(o), "organization renamed", fmt.Sprintf("Renamed workspace %s to %s.", was.Name, o.Name))
}
