package store

// Company sync (#1432; internal/scim): the people and groups a workspace's
// company sends. Each change is one transaction under the workspace's company
// sign-in lock, so a sign-in, a change of the sign-in and a sync never cross.
//
// Rules kept here: a person is found by the company's fixed ID only (the
// subject of their sign-in); nobody is made an Owner; the last Owner given in
// Mergepace keeps the role; nothing is ever changed on a code host.

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/scim"
	"github.com/mergepace/mergepace/internal/workspaces"
)

// companySyncBy is who the audit log says made a change the company sent.
var companySyncBy = Who{ID: "company-sync", Login: "company sync"}

// syncKeyPrefix starts every sync key, so a leaked one is told for what it is.
const syncKeyPrefix = "mpc_"

func syncKeyHash(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}

// CompanySync is a workspace's sync, never its key.
type CompanySync struct {
	SetBy  Who
	SetAt  time.Time
	UsedAt time.Time // when the company last called; zero: never
	People int       // who are on
	Off    int       // who left, or were turned off
	Groups int
}

// Errors of turning sync on.
var (
	ErrSyncNeedsSignIn = errors.New("Set up your company's sign-in first.")
	ErrSyncTenants     = errors.New("Keeping people in sync works with one allowed tenant. Leave one in the company sign-in's settings first.")
)

// CompanySyncOf is the workspace's sync; false when it is off.
func (db *DB) CompanySyncOf(ctx context.Context, workspace string) (CompanySync, bool, error) {
	var c CompanySync
	if !isUUID(workspace) {
		return c, false, nil
	}
	var used *time.Time
	err := db.pool.QueryRow(ctx, `SELECT set_by, set_by_login, set_at, used_at,
			(SELECT count(*) FROM company_people p WHERE p.org_id = s.org_id AND p.active),
			(SELECT count(*) FROM company_people p WHERE p.org_id = s.org_id AND NOT p.active),
			(SELECT count(*) FROM company_sync_groups g WHERE g.org_id = s.org_id)
		FROM company_sync s WHERE org_id = $1`, workspace).Scan(&c.SetBy.ID, &c.SetBy.Login, &c.SetAt, &used, &c.People, &c.Off, &c.Groups)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, false, nil
	}
	if used != nil {
		c.UsedAt = *used
	}
	return c, err == nil, err
}

// StartCompanySync turns the workspace's sync on, or replaces its key when it
// is on: the old key stops at once, who was sent stays. The key is answered
// here only: just its hash is kept.
func (db *DB) StartCompanySync(ctx context.Context, workspace string, by Who, at time.Time) (string, error) {
	if err := by.check(); err != nil {
		return "", err
	}
	if !isUUID(workspace) {
		return "", workspaces.ErrNotFound
	}
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err) // crypto/rand doesn't fail on supported systems
	}
	key := syncKeyPrefix + base64.RawURLEncoding.EncodeToString(b)
	err := db.inCompany(ctx, workspace, func(tx pgx.Tx, o workspaces.Workspace) error {
		var options map[string]string
		err := tx.QueryRow(ctx, `SELECT options FROM company_signins WHERE org_id = $1`, o.ID).Scan(&options)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrSyncNeedsSignIn
		}
		if err != nil {
			return err
		}
		issuer, tenants, err := issuerAndTenants(options)
		if err != nil {
			return err
		}
		tenant := issuer
		switch len(tenants) {
		case 0:
		case 1:
			tenant = tenants[0]
		default:
			return ErrSyncTenants
		}
		var replaced bool
		if err := tx.QueryRow(ctx, `INSERT INTO company_sync (org_id, key_hash, tenant, set_by, set_by_login, set_at) VALUES ($1, $2, $3, $4, $5, $6)
			ON CONFLICT (org_id) DO UPDATE SET key_hash = $2, tenant = $3, set_by = $4, set_by_login = $5, set_at = $6, used_at = NULL
			RETURNING xmax <> 0`, o.ID, syncKeyHash(key), tenant, by.ID, by.Login, at).Scan(&replaced); err != nil {
			return err
		}
		if replaced {
			return addAudit(ctx, tx, by, orgLevelRef(o), "company sync key replaced", "Replaced the key the company keeps people in sync with. The old one stopped.")
		}
		return addAudit(ctx, tx, by, orgLevelRef(o), "company sync on", fmt.Sprintf("Turned on keeping the people of %s in sync with the company.", o.Name))
	})
	if err != nil {
		return "", err
	}
	return key, nil
}

// StopCompanySync turns the workspace's sync off and forgets who was sent;
// false when it was off. Groups come from sign-ins again.
func (db *DB) StopCompanySync(ctx context.Context, workspace string, by Who) (bool, error) {
	if err := by.check(); err != nil {
		return false, err
	}
	stopped := false
	err := db.inCompany(ctx, workspace, func(tx pgx.Tx, o workspaces.Workspace) error {
		tag, err := tx.Exec(ctx, `DELETE FROM company_sync WHERE org_id = $1`, o.ID)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		stopped = true
		return addAudit(ctx, tx, by, orgLevelRef(o), "company sync off", fmt.Sprintf("Turned off keeping the people of %s in sync with the company.", o.Name))
	})
	return stopped, err
}

// inCompany runs f in one transaction under the workspace's company lock.
func (db *DB) inCompany(ctx context.Context, workspace string, f func(tx pgx.Tx, o workspaces.Workspace) error) error {
	if !isUUID(workspace) {
		return workspaces.ErrNotFound
	}
	return pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		id := strings.ToLower(workspace)
		if _, err := tx.Exec(ctx, companyLock, id); err != nil {
			return err
		}
		o, err := scanWorkspace(tx.QueryRow(ctx, `SELECT `+workspaceCols+` FROM workspaces WHERE id = $1`, id))
		if errors.Is(err, pgx.ErrNoRows) {
			return workspaces.ErrNotFound
		}
		if err != nil {
			return err
		}
		return f(tx, o)
	})
}

// inSync is inCompany for a call of the company: scim.ErrNotFound once its
// sync is off.
func (db *DB) inSync(ctx context.Context, workspace string, f func(tx pgx.Tx, o workspaces.Workspace) error) error {
	err := db.inCompany(ctx, workspace, func(tx pgx.Tx, o workspaces.Workspace) error {
		var on bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM company_sync WHERE org_id = $1)`, o.ID).Scan(&on); err != nil {
			return err
		}
		if !on {
			return scim.ErrNotFound
		}
		return f(tx, o)
	})
	var pg *pgconn.PgError
	switch {
	case errors.Is(err, workspaces.ErrNotFound):
		return scim.ErrNotFound
	case errors.As(err, &pg) && pg.Code == "23505":
		return scim.ErrTaken
	}
	return err
}

// LeftCompany is the GitHub accounts, by user ID, of the people the workspace's
// company turned off or removed who had linked one (the account page): what
// they still have there is GitHub's to say.
func (db *DB) LeftCompany(ctx context.Context, workspace string) (map[string]bool, error) {
	if !isUUID(workspace) {
		return nil, nil
	}
	rows, err := db.pool.Query(ctx, `SELECT DISTINCT g.subject FROM company_people p JOIN company_signins c ON c.org_id = p.org_id
		JOIN identities i ON i.provider_config = c.provider_config AND i.subject = p.external_id
		JOIN identities g ON g.account_id = i.account_id AND g.provider_config = $2
		WHERE p.org_id = $1 AND NOT p.active`, workspace, auth.ProviderGitHub)
	if err != nil {
		return nil, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, id := range ids {
		out[id] = true
	}
	return out, nil
}

// SyncLeaving is what company sync's changes about some of a workspace's
// people reach (#1681): the code host accounts known to be theirs, and the
// workspace's code accounts, where their document sign-ins are kept.
type SyncLeaving struct {
	// Accounts are code host account IDs: each sign-in with the code host
	// of a Mergepace account that also signed in as one of the people with
	// the company's sign-in.
	Accounts []int64
	// Sources are the workspace's code accounts: their level keys (OrgKey)
	// and logins ("" when none is saved).
	Sources []CodeAccount
}

// CodeAccount is a code account of a workspace: its level key and login.
type CodeAccount struct{ Key, Login string }

// SyncLeaving reads, from what is saved only, whom changes about people
// (their company sync IDs, or scim.FormerID of an externalId someone had
// before) of workspace reach. Someone removed keeps their company ID, so
// they are found too; a former externalId finds the accounts that signed in
// with it, in this workspace's company sign-in only (#1749). With no
// account known for them, the answer has no Sources either: there is
// nothing to check.
func (db *DB) SyncLeaving(ctx context.Context, workspace string, people []string) (SyncLeaving, error) {
	var out SyncLeaving
	ids, former := []string{}, []string{}
	for _, p := range people {
		if ext, ok := scim.ParseFormerID(p); ok {
			former = append(former, ext)
		} else if isUUID(p) {
			ids = append(ids, p)
		}
	}
	if !isUUID(workspace) || len(ids)+len(former) == 0 {
		return out, nil
	}
	rows, err := db.pool.Query(ctx, `SELECT DISTINCT g.subject FROM company_signins c
		JOIN identities i ON i.provider_config = c.provider_config
		JOIN identities g ON g.account_id = i.account_id AND g.provider_config = $4
		WHERE c.org_id = $1 AND i.subject = ANY($3::text[] || ARRAY(SELECT p.external_id FROM company_people p WHERE p.org_id = $1 AND p.id = ANY($2::uuid[])))
		ORDER BY 1`, workspace, ids, former, codeHostIdentity)
	if err != nil {
		return out, err
	}
	subjects, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return out, err
	}
	for _, subject := range subjects {
		if id, err := strconv.ParseInt(subject, 10, 64); err == nil && id > 0 {
			out.Accounts = append(out.Accounts, id)
		}
	}
	if len(out.Accounts) == 0 {
		return out, nil
	}
	rows, err = db.pool.Query(ctx, `SELECT s.host || ':' || s.owner_id, lower(coalesce(h.owner_login, '')) FROM workspace_sources s
		LEFT JOIN host_owners h ON h.host = s.host AND h.owner_id = s.owner_id
		WHERE s.org_id = $1 ORDER BY 1`, workspace)
	if err != nil {
		return out, err
	}
	out.Sources, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (c CodeAccount, err error) { return c, r.Scan(&c.Key, &c.Login) })
	return out, err
}

// SyncWorkspace implements scim.Store.
func (db *DB) SyncWorkspace(ctx context.Context, key string, now time.Time) (string, bool, error) {
	if !strings.HasPrefix(key, syncKeyPrefix) {
		return "", false, nil
	}
	var id string
	var used *time.Time
	err := db.pool.QueryRow(ctx, `SELECT org_id::text, used_at FROM company_sync WHERE key_hash = $1`, syncKeyHash(key)).Scan(&id, &used)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	if used == nil || now.Sub(*used) > time.Minute {
		if _, err := db.pool.Exec(ctx, `UPDATE company_sync SET used_at = $2 WHERE key_hash = $1`, syncKeyHash(key), now); err != nil {
			return "", false, err
		}
	}
	return id, true, nil
}

// syncPersonCols are a person's columns; one the company removed has no
// user_name and is never listed.
const syncPersonCols = `id::text, external_id, user_name, name, active, created, updated`

func scanSyncPerson(row pgx.CollectableRow) (p scim.Person, err error) {
	return p, row.Scan(&p.ID, &p.ExternalID, &p.UserName, &p.Name, &p.Active, &p.Created, &p.Updated)
}

// SyncPeople implements scim.Store.
func (db *DB) SyncPeople(ctx context.Context, workspace string, f scim.Find, offset, limit int) ([]scim.Person, int, error) {
	where, args := `org_id = $1 AND user_name IS NOT NULL`, []any{workspace}
	switch f.Attr {
	case scim.ByUserName:
		where, args = where+` AND lower(user_name) = lower($2)`, append(args, f.Value)
	case scim.ByExternalID:
		where, args = where+` AND external_id = $2`, append(args, f.Value)
	}
	return syncList(ctx, db, `company_people`, syncPersonCols, where, args, offset, limit, scanSyncPerson)
}

func syncList[T any](ctx context.Context, db *DB, table, cols, where string, args []any, offset, limit int, scan pgx.RowToFunc[T]) ([]T, int, error) {
	var n int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM `+table+` WHERE `+where, args...).Scan(&n); err != nil {
		return nil, 0, err
	}
	rows, err := db.pool.Query(ctx, fmt.Sprintf(`SELECT %s FROM %s WHERE %s ORDER BY created, id OFFSET %d LIMIT %d`, cols, table, where, max(offset, 0), max(limit, 0)), args...)
	if err != nil {
		return nil, 0, err
	}
	list, err := pgx.CollectRows(rows, scan)
	return list, n, err
}

// SyncPerson implements scim.Store.
func (db *DB) SyncPerson(ctx context.Context, workspace, id string) (scim.Person, error) {
	return syncPerson(ctx, db.pool, workspace, id)
}

type rowsQueryer interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

func syncPerson(ctx context.Context, q rowsQueryer, workspace, id string) (scim.Person, error) {
	if !isUUID(id) {
		return scim.Person{}, scim.ErrNotFound
	}
	rows, err := q.Query(ctx, `SELECT `+syncPersonCols+` FROM company_people WHERE org_id = $1 AND id = $2 AND user_name IS NOT NULL`, workspace, id)
	if err != nil {
		return scim.Person{}, err
	}
	p, err := pgx.CollectOneRow(rows, scanSyncPerson)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, scim.ErrNotFound
	}
	return p, err
}

// SaveSyncPerson implements scim.Store.
func (db *DB) SaveSyncPerson(ctx context.Context, workspace string, p scim.Person, now time.Time) (scim.Person, error) {
	err := db.inSync(ctx, workspace, func(tx pgx.Tx, o workspaces.Workspace) error {
		old := scim.Person{}
		if p.ID == "" {
			// Someone the company removed before comes back as the same person.
			err := tx.QueryRow(ctx, `SELECT id::text FROM company_people WHERE org_id = $1 AND external_id = $2 AND user_name IS NULL`, o.ID, p.ExternalID).Scan(&p.ID)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
		} else {
			var err error
			if old, err = syncPerson(ctx, tx, o.ID, p.ID); err != nil {
				return err
			}
		}
		if p.ID == "" {
			var n int
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM company_people WHERE org_id = $1`, o.ID).Scan(&n); err != nil {
				return err
			}
			if n >= scim.MaxPeople {
				return scim.ErrFull
			}
			id, err := newUUIDv7(now)
			if err != nil {
				return err
			}
			p.ID = id
		}
		if _, err := tx.Exec(ctx, `INSERT INTO company_people (id, org_id, external_id, user_name, name, active, off_at, created, updated)
			VALUES ($1, $2, $3, $4, $5, $6, CASE WHEN $6 THEN NULL ELSE $7::timestamptz END, $7, $7)
			ON CONFLICT (id) DO UPDATE SET external_id = $3, user_name = $4, name = $5, active = $6, updated = $7,
				off_at = CASE WHEN $6 THEN NULL ELSE coalesce(company_people.off_at, $7) END`,
			p.ID, o.ID, p.ExternalID, p.UserName, p.Name, p.Active, now); err != nil {
			return err
		}
		// The ID of another sign-in from now on: what the old one had ends.
		if old.ExternalID != "" && old.ExternalID != p.ExternalID {
			if err := companyPersonLeft(ctx, tx, o, old, now); err != nil {
				return err
			}
		}
		if !p.Active && (old.Active || old.ID == "" || old.ExternalID != p.ExternalID) {
			if err := companyPersonLeft(ctx, tx, o, p, now); err != nil {
				return err
			}
		}
		var err error
		p, err = syncPerson(ctx, tx, o.ID, p.ID)
		return err
	})
	return p, err
}

// RemoveSyncPerson implements scim.Store: the company's ID stays, off, so they
// can't sign in with the company again, and their names go.
func (db *DB) RemoveSyncPerson(ctx context.Context, workspace, id string, now time.Time) error {
	return db.inSync(ctx, workspace, func(tx pgx.Tx, o workspaces.Workspace) error {
		p, err := syncPerson(ctx, tx, o.ID, id)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM company_sync_members WHERE person_id = $1`, id); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE company_people SET user_name = NULL, name = '', active = false, off_at = coalesce(off_at, $2), updated = $2 WHERE id = $1`, id, now); err != nil {
			return err
		}
		if !p.Active {
			return nil
		}
		return companyPersonLeft(ctx, tx, o, p, now)
	})
}

// companyPersonLeft ends, in tx, what p has through their company in o: each
// sign-in through it, the agent apps signed in with it, and the roles given to
// them there. An Owner given in Mergepace keeps that role (the audit log says
// so) until another Owner removes it: a company's call never makes or removes
// an Owner. What they have on a code host is never touched.
func companyPersonLeft(ctx context.Context, tx pgx.Tx, o workspaces.Workspace, p scim.Person, now time.Time) error {
	rows, err := tx.Query(ctx, `SELECT i.id, i.account_id FROM identities i JOIN company_signins c ON c.provider_config = i.provider_config
		WHERE c.org_id = $1 AND i.subject = $2`, o.ID, p.ExternalID)
	if err != nil {
		return err
	}
	type identity struct{ id, account int64 }
	found, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (i identity, err error) { return i, r.Scan(&i.id, &i.account) })
	if err != nil {
		return err
	}
	for _, i := range found {
		// A session made by this sign-in alone goes whole; one signed in with a
		// code host too keeps that.
		if _, err := tx.Exec(ctx, `DELETE FROM sign_in_sessions s WHERE s.user_id IS NULL
			AND EXISTS (SELECT 1 FROM session_signins x WHERE x.session_hash = s.id AND x.identity_id = $1)
			AND NOT EXISTS (SELECT 1 FROM session_signins x WHERE x.session_hash = s.id AND x.identity_id <> $1)`, i.id); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM session_signins WHERE identity_id = $1`, i.id); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE oauth_grants SET ended = true, last = NULL, last_at = NULL WHERE identity_id = $1 AND NOT ended`, i.id); err != nil {
			return err
		}
		if err := endGivenRole(ctx, tx, o, i.account, now); err != nil {
			return err
		}
	}
	name := p.Name
	if name == "" {
		name = p.UserName
	}
	return addAudit(ctx, tx, companySyncBy, orgLevelRef(o), "left the company", fmt.Sprintf("%s was turned off by the company: their sign-ins through it and the roles given to them here ended.", name))
}

// endGivenRole removes the Viewer, Member or Admin role given to account at o.
// An Owner role is kept, with a "role kept" audit entry.
func endGivenRole(ctx context.Context, tx pgx.Tx, o workspaces.Workspace, account int64, now time.Time) error {
	keys, err := lockWorkspaceKeys(ctx, tx, levels.Org, o.ID, grantsLockKey)
	if err != nil {
		return err
	}
	grantee := fmt.Sprint(account)
	g, held, err := grantHeld(ctx, tx, levels.Org, keys, GranteeAccount, grantee)
	if err != nil || !held {
		return err
	}
	if g.Role == GrantOwner {
		// The company never decides who is an Owner: only another Owner
		// removes one.
		return addAudit(ctx, tx, companySyncBy, orgLevelRef(o), "role kept", "Kept the Owner role of someone who left the company. Another Owner can remove it on People.")
	}
	if _, err := tx.Exec(ctx, `DELETE FROM grants WHERE level = $1 AND level_id = ANY($2) AND grantee_kind = $3 AND grantee = $4`,
		string(levels.Org), keys, GranteeAccount, grantee); err != nil {
		return err
	}
	return auditGrant(ctx, tx, GrantChange{By: companySyncBy, Level: levels.Org, LevelID: o.ID, GranteeKind: g.GranteeKind, Grantee: g.Grantee,
		CodeHost: g.CodeHost, CodeHostUserID: g.CodeHostUserID, OldRole: g.Role, At: now})
}

const syncGroupCols = `id::text, external_id, name, created, updated`

func scanSyncGroup(row pgx.CollectableRow) (g scim.Group, err error) {
	return g, row.Scan(&g.ID, &g.ExternalID, &g.Name, &g.Created, &g.Updated)
}

// SyncGroups implements scim.Store.
func (db *DB) SyncGroups(ctx context.Context, workspace string, f scim.Find, offset, limit int, members bool) ([]scim.Group, int, error) {
	where, args := `org_id = $1`, []any{workspace}
	switch f.Attr {
	case scim.ByName:
		where, args = where+` AND lower(name) = lower($2)`, append(args, f.Value)
	case scim.ByExternalID:
		where, args = where+` AND external_id = $2`, append(args, f.Value)
	}
	list, n, err := syncList(ctx, db, `company_sync_groups`, syncGroupCols, where, args, offset, limit, scanSyncGroup)
	for i := range list {
		if err == nil && members {
			list[i].Members, err = syncMembers(ctx, db.pool, list[i].ID)
		}
	}
	return list, n, err
}

func syncMembers(ctx context.Context, q rowsQueryer, group string) ([]string, error) {
	rows, err := q.Query(ctx, `SELECT person_id::text FROM company_sync_members WHERE group_id = $1 ORDER BY 1`, group)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// SyncGroup implements scim.Store.
func (db *DB) SyncGroup(ctx context.Context, workspace, id string, members bool) (scim.Group, error) {
	return syncGroup(ctx, db.pool, workspace, id, members)
}

func syncGroup(ctx context.Context, q rowsQueryer, workspace, id string, members bool) (scim.Group, error) {
	if !isUUID(id) {
		return scim.Group{}, scim.ErrNotFound
	}
	rows, err := q.Query(ctx, `SELECT `+syncGroupCols+` FROM company_sync_groups WHERE org_id = $1 AND id = $2`, workspace, id)
	if err != nil {
		return scim.Group{}, err
	}
	g, err := pgx.CollectOneRow(rows, scanSyncGroup)
	if errors.Is(err, pgx.ErrNoRows) {
		return g, scim.ErrNotFound
	}
	if err == nil && members {
		g.Members, err = syncMembers(ctx, q, id)
	}
	return g, err
}

// SaveSyncGroup implements scim.Store. A new group is known to roles by the ID
// its sign-ins would carry, so a role given to it before sync goes on: the
// company's ID for it, else its name. A name that names another group's roles
// already gets an ID of its own, never those roles.
func (db *DB) SaveSyncGroup(ctx context.Context, workspace string, g scim.Group, m scim.Members, now time.Time) (scim.Group, error) {
	err := db.inSync(ctx, workspace, func(tx pgx.Tx, o workspaces.Workspace) error {
		if g.ID == "" {
			var n int
			key := g.ExternalID
			if key == "" {
				key = g.Name
			}
			var taken bool
			if err := tx.QueryRow(ctx, `SELECT count(*), coalesce(bool_or(group_key = $2), false) FROM company_sync_groups WHERE org_id = $1`, o.ID, key).Scan(&n, &taken); err != nil {
				return err
			}
			if n >= scim.MaxGroups {
				return scim.ErrFull
			}
			id, err := newUUIDv7(now)
			if err != nil {
				return err
			}
			if g.ID = id; taken || len(key) > maxGrantField {
				key = "sync:" + id
			}
			if _, err := tx.Exec(ctx, `INSERT INTO company_sync_groups (id, org_id, external_id, name, group_key, created, updated) VALUES ($1, $2, $3, $4, $5, $6, $6)`,
				g.ID, o.ID, g.ExternalID, g.Name, key, now); err != nil {
				return err
			}
		} else {
			tag, err := tx.Exec(ctx, `UPDATE company_sync_groups SET external_id = $3, name = $4, updated = $5 WHERE org_id = $1 AND id = $2`, o.ID, g.ID, g.ExternalID, g.Name, now)
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 0 {
				return scim.ErrNotFound
			}
		}
		if err := changeSyncMembers(ctx, tx, o.ID, g.ID, m); err != nil {
			return err
		}
		if err := keepSyncGroups(ctx, tx, o.ID, g.ID, now); err != nil {
			return err
		}
		var err error
		g, err = syncGroup(ctx, tx, o.ID, g.ID, true)
		return err
	})
	return g, err
}

// keepSyncGroups puts, in tx, the group in the list an Owner picks from.
func keepSyncGroups(ctx context.Context, tx pgx.Tx, workspace, group string, now time.Time) error {
	_, err := tx.Exec(ctx, `INSERT INTO company_groups (provider_config, tenant, group_id, name, seen_at)
		SELECT c.provider_config, s.tenant, g.group_key, g.name, $3 FROM company_sync_groups g
			JOIN company_sync s ON s.org_id = g.org_id JOIN company_signins c ON c.org_id = g.org_id WHERE g.org_id = $1 AND g.id = $2
		ON CONFLICT (provider_config, tenant, group_id) DO UPDATE SET name = EXCLUDED.name, seen_at = EXCLUDED.seen_at`, workspace, group, now)
	return err
}

func changeSyncMembers(ctx context.Context, tx pgx.Tx, workspace, group string, m scim.Members) error {
	add := slices.DeleteFunc(slices.Clone(m.Add), func(id string) bool { return slices.Contains(m.Remove, id) })
	slices.Sort(add)
	add = slices.Compact(add)
	if slices.ContainsFunc(add, func(id string) bool { return !isUUID(id) }) {
		return scim.ErrNoSuchMember
	}
	remove := slices.DeleteFunc(slices.Clone(m.Remove), func(id string) bool { return !isUUID(id) }) // not a member of anything
	if m.Replace {
		if _, err := tx.Exec(ctx, `DELETE FROM company_sync_members WHERE group_id = $1 AND NOT person_id = ANY($2::uuid[])`, group, add); err != nil {
			return err
		}
	} else if len(remove) > 0 {
		if _, err := tx.Exec(ctx, `DELETE FROM company_sync_members WHERE group_id = $1 AND person_id = ANY($2::uuid[])`, group, remove); err != nil {
			return err
		}
	}
	if len(add) == 0 {
		return nil
	}
	var known int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM company_people WHERE org_id = $1 AND user_name IS NOT NULL AND id = ANY($2::uuid[])`, workspace, add).Scan(&known); err != nil {
		return err
	}
	if known != len(add) {
		return scim.ErrNoSuchMember
	}
	_, err := tx.Exec(ctx, `INSERT INTO company_sync_members (group_id, person_id) SELECT $1, unnest($2::uuid[]) ON CONFLICT DO NOTHING`, group, add)
	return err
}

// RemoveSyncGroup implements scim.Store: the role given to it goes too, so a
// later group with its name never has it.
func (db *DB) RemoveSyncGroup(ctx context.Context, workspace, id string, now time.Time) error {
	return db.inSync(ctx, workspace, func(tx pgx.Tx, o workspaces.Workspace) error {
		if !isUUID(id) {
			return scim.ErrNotFound
		}
		var key string
		err := tx.QueryRow(ctx, `DELETE FROM company_sync_groups WHERE org_id = $1 AND id = $2 RETURNING group_key`, o.ID, id).Scan(&key)
		if errors.Is(err, pgx.ErrNoRows) {
			return scim.ErrNotFound
		}
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM company_groups WHERE group_id = $2 AND provider_config = (SELECT provider_config FROM company_signins WHERE org_id = $1)`, o.ID, key); err != nil {
			return err
		}
		keys, err := lockWorkspaceKeys(ctx, tx, levels.Org, o.ID, grantsLockKey)
		if err != nil {
			return err
		}
		g, held, err := grantHeld(ctx, tx, levels.Org, keys, GranteeGroup, key)
		if err != nil || !held {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM grants WHERE level = $1 AND level_id = ANY($2) AND grantee_kind = $3 AND grantee = $4`,
			string(levels.Org), keys, GranteeGroup, key); err != nil {
			return err
		}
		return auditGrant(ctx, tx, GrantChange{By: companySyncBy, Level: levels.Org, LevelID: o.ID, GranteeKind: g.GranteeKind, Grantee: g.Grantee,
			ProviderConfig: g.ProviderConfig, Tenant: g.Tenant, OldRole: g.Role, At: now})
	})
}

var _ scim.Store = (*DB)(nil)
