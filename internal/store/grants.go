package store

// Grants (#4361, part 4a of #981; docs/design/access/README.md, "Roles"
// and "Data"): a role given at a workspace (level kind levels.Org) to an
// account or a group. Roles are given on the workspace only: those given
// on a project before were moved to its workspace, at most Member
// (migration 0214_workspace_roles.sql, #808), and a project takes no new
// one (ErrProjectNoRoles). Migration 0139_grants.sql says what each column holds. This
// file keeps them, and each change (a role given, changed or removed) adds
// its audit entry in the same transaction, so no change is ever missing
// from the audit log. The access check (internal/access) and the People
// API decide who may add or remove one, and say the highest role the
// writer may change (mayChange), which the write checks again against the
// row it changes.

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/levels"
)

// MaxLevelGrants is the most grants one level has.
const MaxLevelGrants = 200

// MaxGrantLevels is the most levels AccountGrants reads at once.
const MaxGrantLevels = 100

// maxGrantField caps each text field of a grant, in bytes.
const maxGrantField = 200

// The roles a grant gives, stored by name.
const (
	GrantViewer = "viewer"
	GrantMember = "member"
	GrantAdmin  = "admin"
	GrantOwner  = "owner"
)

// The kinds of grantee.
const (
	GranteeAccount = "account"
	GranteeGroup   = "group"
)

// ErrGrantsFull is returned by AddGrant when the level already has
// MaxLevelGrants and the grant is a new one.
var ErrGrantsFull = fmt.Errorf("This already has %d people and groups with a role, the most it can have. Remove someone first.", MaxLevelGrants)

// ErrProjectNoRoles refuses a role or an invite at a project: projects
// hold no settings, roles included, since they became groups (the
// design's one sentence for every kind of value, ErrProjectNoBudgets).
var ErrProjectNoRoles = ErrProjectNoBudgets

// ErrGrantAbove is returned by AddGrant and RemoveGrant when the role
// given, or the one the grantee has now, is above the highest role the
// writer may change (mayChange): nothing is changed.
var ErrGrantAbove = errors.New("They have a higher role here than you can change, or you asked for one you can't give. Ask an Owner.")

// Grant is one grant's row.
type Grant struct {
	Level   levels.Kind // levels.Org
	LevelID string
	// GranteeKind is GranteeAccount or GranteeGroup.
	GranteeKind string
	// Grantee is the account ID (as text) for an account, or the group's
	// ID at ProviderConfig for a group.
	Grantee string
	// CodeHost and CodeHostUserID are the code host account an account
	// grant was made to: its stable ID, resolved by the caller when the
	// grant is made, never a login. Empty for a group.
	CodeHost       string
	CodeHostUserID string
	// ProviderConfig and Tenant name a group's sign-in provider.
	ProviderConfig string
	Tenant         string
	// Role is GrantViewer, GrantMember, GrantAdmin or GrantOwner.
	Role string
	// By is who made it, or last changed its role, at At.
	By Who
	At time.Time
}

// GrantChange is what an add or a remove changed, for the audit: who did
// it, the grant's level and grantee, and its role before (OldRole, "" when
// it is new) and after (NewRole, "" when removed).
type GrantChange struct {
	By             Who
	Level          levels.Kind
	LevelID        string
	GranteeKind    string
	Grantee        string
	CodeHost       string
	CodeHostUserID string
	ProviderConfig string
	Tenant         string
	OldRole        string
	NewRole        string
	At             time.Time
}

// ValidGrantRole is whether role is one a grant may give.
func ValidGrantRole(role string) bool {
	switch role {
	case GrantViewer, GrantMember, GrantAdmin, GrantOwner:
		return true
	}
	return false
}

// checkGrantLevel refuses a level a grant can't be at: grants are made at
// a workspace only (ErrProjectNoRoles at a project).
func checkGrantLevel(level levels.Kind, levelID string) error {
	switch {
	case level == levels.Group:
		return ErrProjectNoRoles
	case level != levels.Org:
		return fmt.Errorf("Roles are given on the workspace, not at %q.", string(level))
	case levelID == "" || len(levelID) > maxGrantField:
		return errors.New("A role needs the workspace it's given on.")
	}
	return nil
}

// checkGrantee refuses a grantee that isn't one: an account by its ID, or
// a group by its ID and provider.
func checkGrantee(kind, grantee string) error {
	switch kind {
	case GranteeAccount:
		if id, err := strconv.ParseInt(grantee, 10, 64); err != nil || id <= 0 || strconv.FormatInt(id, 10) != grantee {
			return errors.New("A role is given to an account by its ID.")
		}
	case GranteeGroup:
		if grantee == "" || len(grantee) > maxGrantField {
			return errors.New("A role given to a group needs the group's ID.")
		}
	default:
		return fmt.Errorf("A role is given to an account or a group, not to %q.", kind)
	}
	return nil
}

// check refuses a grant that mustn't be saved (fail closed: an unknown
// role, level kind or grantee kind is never saved).
func (g Grant) check() error {
	if err := checkGrantLevel(g.Level, g.LevelID); err != nil {
		return err
	}
	if err := checkGrantee(g.GranteeKind, g.Grantee); err != nil {
		return err
	}
	if !ValidGrantRole(g.Role) {
		return fmt.Errorf("%q isn't a role. Pick viewer, member, admin or owner.", g.Role)
	}
	if err := g.By.check(); err != nil {
		return err
	}
	if g.By.ID == "" {
		return errors.New("A role is given by a signed-in person. Sign in again.")
	}
	if g.At.IsZero() {
		return errors.New("A role needs when it was given.")
	}
	for _, f := range []string{g.CodeHost, g.CodeHostUserID, g.ProviderConfig, g.Tenant, g.By.ID, g.By.Login} {
		if len(f) > maxGrantField {
			return fmt.Errorf("A role's details are at most %d characters each.", maxGrantField)
		}
	}
	switch g.GranteeKind {
	case GranteeAccount:
		// The code host account it was made to, by stable ID: never a
		// login alone, so a rename doesn't move it.
		if g.CodeHost == "" || g.CodeHostUserID == "" {
			return errors.New("A role given to a person needs their code host and account ID. Look them up on the code host again.")
		}
		if g.ProviderConfig != "" || g.Tenant != "" {
			return errors.New("A role given to a person names no group provider.")
		}
	case GranteeGroup:
		if g.ProviderConfig == "" {
			return errors.New("A role given to a group needs the group's sign-in provider.")
		}
		if g.CodeHost != "" || g.CodeHostUserID != "" {
			return errors.New("A role given to a group names no code host account.")
		}
		if g.Role == GrantOwner {
			return errors.New("A group can be Admin at most. Give Owner to a person by name.")
		}
	}
	return nil
}

func grantsLockKey(level levels.Kind, levelID string) int64 {
	h := fnv.New64a()
	h.Write([]byte("mergepace grants " + string(level) + " " + levelID))
	return int64(h.Sum64())
}

const grantCols = `level, level_id, grantee_kind, grantee, code_host, code_host_user_id, provider_config, tenant, role, by, by_login, at`

func scanGrant(row pgx.Row) (Grant, error) {
	var g Grant
	var level string
	err := row.Scan(&level, &g.LevelID, &g.GranteeKind, &g.Grantee, &g.CodeHost, &g.CodeHostUserID,
		&g.ProviderConfig, &g.Tenant, &g.Role, &g.By.ID, &g.By.Login, &g.At)
	g.Level = levels.Kind(level)
	return g, err
}

// AddGrant gives g.Role at g's level to g's grantee, or, when the grantee
// already has a role there, replaces it (one grant per grantee and level).
// mayChange is the highest role the writer may give or take away: a role
// above it, given or held now, is refused with ErrGrantAbove. A new grant
// is refused with ErrGrantsFull when the level already has MaxLevelGrants.
// The change says the role before and after, and is in the audit log
// (written in the same transaction); giving the role the grantee already
// has changes nothing, adds no audit entry and returns OldRole == NewRole.
func (db *DB) AddGrant(ctx context.Context, g Grant, mayChange string) (GrantChange, error) {
	if err := g.check(); err != nil {
		return GrantChange{}, err
	}
	if !ValidGrantRole(mayChange) || grantRank(g.Role) > grantRank(mayChange) {
		return GrantChange{}, ErrGrantAbove
	}
	var change GrantChange
	err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		var err error
		change, err = addGrantTx(ctx, tx, g, false, mayChange)
		if err != nil || change.OldRole == change.NewRole {
			return err
		}
		return auditGrant(ctx, tx, change)
	})
	if err != nil {
		return GrantChange{}, err
	}
	return change, nil
}

// roleTitle is a grant role as people read it: "Member".
func roleTitle(role string) string {
	switch role {
	case GrantViewer:
		return "Viewer"
	case GrantMember:
		return "Member"
	case GrantAdmin:
		return "Admin"
	case GrantOwner:
		return "Owner"
	}
	return "unknown"
}

// grantLevelRef is the grant level kind/id as the audit names it: with
// the workspace's name, or the login of a code account in none, when it is
// kept (empty otherwise: the audit lists entries by kind and key).
func grantLevelRef(ctx context.Context, tx pgx.Tx, kind levels.Kind, id string) (levels.Ref, error) {
	ref := storedRef(levels.Ref{Kind: kind, ID: id})
	host, owner, _ := strings.Cut(id, ":")
	err := tx.QueryRow(ctx, `SELECT owner_login FROM host_owners WHERE host = $1 AND owner_id = $2
		UNION ALL SELECT name FROM workspaces WHERE id::text = lower($3) LIMIT 1`, host, owner, id).Scan(&ref.Name)
	if errors.Is(err, pgx.ErrNoRows) {
		return ref, nil
	}
	return ref, err
}

// granteeName is the grantee as the audit names them: an account's name
// shown, else its ID; a group by its ID.
func granteeName(ctx context.Context, tx pgx.Tx, kind, grantee string) (string, error) {
	if kind == GranteeGroup {
		return "group " + grantee, nil
	}
	var name string
	err := tx.QueryRow(ctx, `SELECT display_name FROM accounts WHERE id::text = $1`, grantee).Scan(&name)
	switch {
	case errors.Is(err, pgx.ErrNoRows) || err == nil && name == "":
		return "account " + grantee, nil
	case err != nil:
		return "", err
	}
	return name, nil
}

// auditGrant adds the audit entry of change, a role given, changed or
// removed, in tx.
func auditGrant(ctx context.Context, tx pgx.Tx, change GrantChange) error {
	ref, err := grantLevelRef(ctx, tx, change.Level, change.LevelID)
	if err != nil {
		return err
	}
	name, err := granteeName(ctx, tx, change.GranteeKind, change.Grantee)
	if err != nil {
		return err
	}
	what, summary := "role given", fmt.Sprintf("Gave %s the %s role.", name, roleTitle(change.NewRole))
	switch {
	case change.NewRole == "":
		what, summary = "role removed", fmt.Sprintf("Removed %s's %s role.", name, roleTitle(change.OldRole))
	case change.OldRole != "":
		what, summary = "role changed", fmt.Sprintf("Changed %s's role from %s to %s.", name, roleTitle(change.OldRole), roleTitle(change.NewRole))
	}
	return addAudit(ctx, tx, change.By, ref, what, summary)
}

// grantRank orders the roles, Viewer lowest; an unknown role ranks above
// every known one, so it is never taken for a lower one (fail closed).
func grantRank(role string) int {
	switch role {
	case GrantViewer:
		return 1
	case GrantMember:
		return 2
	case GrantAdmin:
		return 3
	case GrantOwner:
		return 4
	}
	return 5
}

// errGrantWouldLower is addGrantTx's answer, with neverLower, when the
// grantee already has a higher role at the level.
var errGrantWouldLower = errors.New("store: the grantee already has a higher role there")

// addGrantTx is AddGrant's write, in tx (g already checked): under the
// level's lock, it gives g.Role, replacing the grantee's role there, or
// adds the grant when the level has room. With neverLower, a grantee who
// already has a higher role there keeps it and errGrantWouldLower is
// returned, with nothing changed; a grantee whose role there is above
// mayChange keeps it and ErrGrantAbove is returned.
func addGrantTx(ctx context.Context, tx pgx.Tx, g Grant, neverLower bool, mayChange string) (GrantChange, error) {
	change := GrantChange{By: g.By, Level: g.Level, LevelID: g.LevelID, GranteeKind: g.GranteeKind, Grantee: g.Grantee,
		CodeHost: g.CodeHost, CodeHostUserID: g.CodeHostUserID, ProviderConfig: g.ProviderConfig, Tenant: g.Tenant,
		NewRole: g.Role, At: g.At}
	keys, err := lockWorkspaceKeys(ctx, tx, g.Level, g.LevelID, grantsLockKey)
	if err != nil {
		return GrantChange{}, err
	}
	old, held, err := grantHeld(ctx, tx, g.Level, keys, g.GranteeKind, g.Grantee)
	if err != nil {
		return GrantChange{}, err
	}
	key, err := peopleKey(ctx, tx, g.Level, g.LevelID)
	if err != nil {
		return GrantChange{}, err
	}
	if held {
		change.OldRole = old.Role
		// A role change keeps the row's identifiers: the change reports
		// those stored, not those passed in.
		change.CodeHost, change.CodeHostUserID = old.CodeHost, old.CodeHostUserID
		change.ProviderConfig, change.Tenant = old.ProviderConfig, old.Tenant
		if old.Role == g.Role {
			return change, nil
		}
		if neverLower && grantRank(old.Role) > grantRank(g.Role) {
			return GrantChange{}, errGrantWouldLower
		}
		if grantRank(old.Role) > grantRank(mayChange) {
			return GrantChange{}, ErrGrantAbove
		}
		// One role for each grantee: a second one, kept under one of the
		// workspace's accounts, would still count.
		if _, err := tx.Exec(ctx, `DELETE FROM grants
			WHERE level = $1 AND level_id = ANY($2) AND level_id <> $3 AND grantee_kind = $4 AND grantee = $5`,
			string(g.Level), keys, old.LevelID, g.GranteeKind, g.Grantee); err != nil {
			return GrantChange{}, err
		}
		if _, err := tx.Exec(ctx, `UPDATE grants SET role = $5, by = $6, by_login = $7, at = $8, level_id = $9
			WHERE level = $1 AND level_id = $2 AND grantee_kind = $3 AND grantee = $4`,
			string(g.Level), old.LevelID, g.GranteeKind, g.Grantee, g.Role, g.By.ID, g.By.Login, g.At, key); err != nil {
			return GrantChange{}, err
		}
		return change, nil
	}
	var n int
	if err := tx.QueryRow(ctx, `SELECT count(DISTINCT (grantee_kind, grantee)) FROM grants WHERE level = $1 AND level_id = ANY($2)`,
		string(g.Level), keys).Scan(&n); err != nil {
		return GrantChange{}, err
	}
	if n >= MaxLevelGrants {
		return GrantChange{}, ErrGrantsFull
	}
	_, err = tx.Exec(ctx, `INSERT INTO grants (`+grantCols+`) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)`,
		string(g.Level), key, g.GranteeKind, g.Grantee, g.CodeHost, g.CodeHostUserID,
		g.ProviderConfig, g.Tenant, g.Role, g.By.ID, g.By.Login, g.At)
	if err != nil {
		return GrantChange{}, err
	}
	return change, nil
}

// RemoveGrant removes the grantee's grant at the level (under any of the
// workspace's keys, grantLevelKeys), by who at at,
// with its audit entry in the same transaction. ok is false when there
// was none (nothing changed); otherwise the change says the role it had
// (OldRole) and NewRole is "". mayChange is the highest role the writer
// may take away: a grant above it stays, and ErrGrantAbove is returned.
func (db *DB) RemoveGrant(ctx context.Context, level levels.Kind, levelID, granteeKind, grantee string, by Who, at time.Time, mayChange string) (GrantChange, bool, error) {
	if err := checkGrantLevel(level, levelID); err != nil {
		return GrantChange{}, false, err
	}
	if err := checkGrantee(granteeKind, grantee); err != nil {
		return GrantChange{}, false, err
	}
	if err := by.check(); err != nil {
		return GrantChange{}, false, err
	}
	if by.ID == "" {
		return GrantChange{}, false, errors.New("A role is removed by a signed-in person. Sign in again.")
	}
	if !ValidGrantRole(mayChange) {
		return GrantChange{}, false, ErrGrantAbove
	}
	var change GrantChange
	found := false
	err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		keys, err := lockWorkspaceKeys(ctx, tx, level, levelID, grantsLockKey)
		if err != nil {
			return err
		}
		g, held, err := grantHeld(ctx, tx, level, keys, granteeKind, grantee)
		if err != nil || !held {
			return err
		}
		if grantRank(g.Role) > grantRank(mayChange) {
			return ErrGrantAbove
		}
		if _, err := tx.Exec(ctx, `DELETE FROM grants
			WHERE level = $1 AND level_id = ANY($2) AND grantee_kind = $3 AND grantee = $4`,
			string(level), keys, granteeKind, grantee); err != nil {
			return err
		}
		found = true
		change = GrantChange{By: by, Level: g.Level, LevelID: levelID, GranteeKind: g.GranteeKind, Grantee: g.Grantee,
			CodeHost: g.CodeHost, CodeHostUserID: g.CodeHostUserID, ProviderConfig: g.ProviderConfig, Tenant: g.Tenant,
			OldRole: g.Role, At: at}
		return auditGrant(ctx, tx, change)
	})
	if err != nil || !found {
		return GrantChange{}, false, err
	}
	return change, true, nil
}

// LevelGrants returns the level's grants, by grantee kind and grantee: the
// workspace's whole list, whichever of its keys is asked (grantLevelKeys),
// each grantee once with the role the access check uses (AccountGrants),
// under the key asked. A workspace takes at most MaxLevelGrants; one whose
// accounts had more before they were connected still lists them all.
func (db *DB) LevelGrants(ctx context.Context, level levels.Kind, levelID string) ([]Grant, error) {
	if err := checkGrantLevel(level, levelID); err != nil {
		return nil, err
	}
	rows, err := db.pool.Query(ctx, `WITH `+grantLevelKeys+`
		SELECT DISTINCT ON (g.grantee_kind, g.grantee) `+prefixed("g", grantCols)+`
		FROM grants g JOIN keys k ON g.level = k.kind AND g.level_id = k.key
		ORDER BY g.grantee_kind, g.grantee, array_position($1::text[], g.role) NULLS LAST, g.level_id`,
		[]string{GrantOwner, GrantAdmin, GrantMember, GrantViewer}, []string{string(level)}, []string{levelID})
	if err != nil {
		return nil, err
	}
	out, err := collectGrants(rows)
	for i := range out {
		out[i].LevelID = levelID
	}
	return out, err
}

// AccountGrants returns account's grants on any of refs (a repository's
// workspace, at most MaxGrantLevels), in one query, by level kind and key.
// A ref of a kind grants can't be at (the server, a project, a repository
// or an unknown kind) is refused, so a caller asking about the wrong
// levels gets an error, never fewer grants than there are.
//
// An organization is one level however many code accounts are linked to
// it (docs/design/orgs, "Levels and values"): asked by one code account's
// key (OrgKey) or by its ID, its grants are those kept under its ID and
// under the key of every code account linked to it, each returned under
// the key asked, at most one per level asked (the highest role Mergepace
// knows; one it doesn't know only when there is no other).
func (db *DB) AccountGrants(ctx context.Context, account int64, refs []levels.Ref) ([]Grant, error) {
	if account <= 0 {
		return nil, errors.New("Roles are read for an account by its ID.")
	}
	if len(refs) > MaxGrantLevels {
		return nil, fmt.Errorf("Roles are read on at most %d levels at once.", MaxGrantLevels)
	}
	if len(refs) == 0 {
		return nil, nil
	}
	kinds := make([]string, len(refs))
	ids := make([]string, len(refs))
	for i, r := range refs {
		if err := checkGrantLevel(r.Kind, r.ID); err != nil {
			return nil, err
		}
		kinds[i], ids[i] = string(r.Kind), r.ID
	}
	rows, err := db.pool.Query(ctx, `WITH `+grantLevelKeys+`
		SELECT `+prefixed("g", grantCols)+`, k.asked FROM grants g JOIN keys k ON g.level = k.kind AND g.level_id = k.key
		WHERE g.grantee_kind = 'account' AND g.grantee = $1
		ORDER BY g.level, k.asked, g.level_id`, strconv.FormatInt(account, 10), kinds, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Grant
	at := map[string]int{} // kind and key asked → index in out
	for rows.Next() {
		var g Grant
		var level, asked string
		if err := rows.Scan(&level, &g.LevelID, &g.GranteeKind, &g.Grantee, &g.CodeHost, &g.CodeHostUserID,
			&g.ProviderConfig, &g.Tenant, &g.Role, &g.By.ID, &g.By.Login, &g.At, &asked); err != nil {
			return nil, err
		}
		g.Level, g.LevelID = levels.Kind(level), asked
		k := level + "|" + asked
		i, ok := at[k]
		switch {
		case !ok:
			at[k] = len(out)
			out = append(out, g)
		case knownRank(g.Role) > knownRank(out[i].Role):
			out[i] = g
		}
	}
	return out, rows.Err()
}

// CodeHostGrants is what the grants of the workspace whose code account's
// key is key (store.OrgKey) say of the code host account userID on host
// (#1366: does the person who signed in for a connection still have a
// role there?): account is whether an account grant there was made to
// it, of any role, and groups what the roles it gives company groups say
// of that person (#1639): from the groups their newest company sign-in
// carried, kept with their account, or, while the company keeps its
// people in sync, from what the company sent. The workspace's grants are
// found under any of its keys, as AccountGrants finds them.
func (db *DB) CodeHostGrants(ctx context.Context, key, host string, userID int64) (account bool, groups GroupRole, err error) {
	if err := checkGrantLevel(levels.Org, key); err != nil {
		return false, GroupsUnknown, err
	}
	if host == "" || userID <= 0 {
		return false, GroupsUnknown, errors.New("Roles are read for a code host account by its ID.")
	}
	var anyGroup, signIn, synced, known, companyIdentity, syncIn, saved, savedIn bool
	err = db.pool.QueryRow(ctx, `WITH `+grantLevelKeys+groupRoleSQL+`,
		coalesce((SELECT bool_or(g.grantee_kind = 'account' AND g.code_host = $1 AND g.code_host_user_id = $4)
			FROM grants g JOIN keys k ON g.level = k.kind AND g.level_id = k.key), false)`,
		host, []string{string(levels.Org)}, []string{key}, strconv.FormatInt(userID, 10), codeHostIdentity).
		Scan(&anyGroup, &signIn, &synced, &known, &companyIdentity, &syncIn, &saved, &savedIn, &account)
	if err != nil {
		return false, GroupsUnknown, err
	}
	return account, groupRoleOf(anyGroup, signIn, synced, known, companyIdentity, syncIn, saved, savedIn), nil
}

// grantLevelKeys is the part of a query, after WITH, that names each level
// asked ($2 its kinds and $3 its keys, as text arrays) by every key its
// rows may be kept under: keys (kind, asked, key). An organization asked
// by one code account's key (OrgKey) or by its ID is also every other:
// its ID and the key of every code account linked to it. Grants and
// grant stops are found through it, so neither is missed for being kept
// under another of an organization's keys.
const grantLevelKeys = `asked AS (SELECT * FROM unnest($2::text[], $3::text[]) AS a(kind, id)),
		org_of AS (SELECT a.id AS asked, coalesce((SELECT l.org_id::text FROM workspace_sources l WHERE l.host || ':' || l.owner_id = a.id),
				(SELECT o.id::text FROM workspaces o WHERE o.id::text = lower(a.id))) AS org
			FROM asked a WHERE a.kind = 'org'),
		keys AS (SELECT kind, id AS asked, id AS key FROM asked
			UNION SELECT 'org', o.asked, l.host || ':' || l.owner_id FROM org_of o JOIN workspace_sources l ON l.org_id::text = o.org
			UNION SELECT 'org', o.asked, o.org FROM org_of o WHERE o.org IS NOT NULL)`

// workspaceKeys is every key the rows of the level kind/id may be kept under
// (grantLevelKeys), in a fixed order.
func workspaceKeys(ctx context.Context, tx pgx.Tx, level levels.Kind, id string) ([]string, error) {
	rows, err := tx.Query(ctx, `WITH `+grantLevelKeys+` SELECT key FROM keys WHERE kind = $1 ORDER BY key`,
		string(level), []string{string(level)}, []string{id})
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// lockWorkspaceKeys locks, in tx and until it ends, every key of the level
// kind/id (workspaceKeys, by lockKey), in their order so two changes never
// wait on each other in a cycle, and returns them: a change of the
// workspace's people through one of its accounts waits for one through
// another.
func lockWorkspaceKeys(ctx context.Context, tx pgx.Tx, level levels.Kind, id string, lockKey func(levels.Kind, string) int64) ([]string, error) {
	keys, err := workspaceKeys(ctx, tx, level, id)
	if err != nil {
		return nil, err
	}
	for _, key := range keys {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", lockKey(level, key)); err != nil {
			return nil, err
		}
	}
	return keys, nil
}

// grantHeld is the grantee's grant under keys, the one with the highest
// role when there are several (a role Mergepace doesn't know ranks above
// them all: grantRank); held is false when there is none.
func grantHeld(ctx context.Context, tx pgx.Tx, level levels.Kind, keys []string, granteeKind, grantee string) (g Grant, held bool, err error) {
	rows, err := tx.Query(ctx, `SELECT `+grantCols+` FROM grants
		WHERE level = $1 AND level_id = ANY($2) AND grantee_kind = $3 AND grantee = $4 ORDER BY level_id`,
		string(level), keys, granteeKind, grantee)
	if err != nil {
		return Grant{}, false, err
	}
	all, err := collectGrants(rows)
	if err != nil {
		return Grant{}, false, err
	}
	for _, x := range all {
		if !held || grantRank(x.Role) > grantRank(g.Role) {
			g, held = x, true
		}
	}
	return g, held, nil
}

// knownRank is grantRank for a role Mergepace knows, 0 for any other
// (it gives nothing, so a known role at the same level is kept over it).
func knownRank(role string) int {
	if r := grantRank(role); r <= grantRank(GrantOwner) {
		return r
	}
	return 0
}

// prefixed is cols, a comma-separated column list, each with table alias
// t in front.
func prefixed(t, cols string) string {
	parts := strings.Split(cols, ", ")
	for i, c := range parts {
		parts[i] = t + "." + c
	}
	return strings.Join(parts, ", ")
}

func collectGrants(rows pgx.Rows) ([]Grant, error) {
	defer rows.Close()
	var out []Grant
	for rows.Next() {
		g, err := scanGrant(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}
