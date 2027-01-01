package store

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/access"
	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/levels"
)

// MaxCompanyGroups is the most groups kept for one company sign-in: the ones
// seen last.
const MaxCompanyGroups = 500

// CompanyGroup is a group a company sign-in told of.
type CompanyGroup struct {
	Tenant string
	ID     string // as sign-ins carry it, and grants name it
	Name   string // "" when the company gave none
	SeenAt time.Time
}

// ErrUnknownGroup is GrantGroup's answer for a group the workspace's company
// sign-in never told of.
var ErrUnknownGroup = errors.New("Mergepace hasn't seen this group yet. Someone in it signs in with your company once, then it can be picked.")

// CompanyGroups is the groups provider told of, by name, then ID.
func (db *DB) CompanyGroups(ctx context.Context, provider string) ([]CompanyGroup, error) {
	rows, err := db.pool.Query(ctx, `SELECT tenant, group_id, name, seen_at FROM company_groups WHERE provider_config = $1
		ORDER BY lower(CASE WHEN name = '' THEN group_id ELSE name END), group_id LIMIT $2`, provider, MaxCompanyGroups)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (g CompanyGroup, err error) {
		return g, r.Scan(&g.Tenant, &g.ID, &g.Name, &g.SeenAt)
	})
}

// GrantGroup gives the group with this ID, one the workspace's company sign-in
// told of, role at the workspace (AddGrant): never Owner, which is for a
// person named by an Owner.
func (db *DB) GrantGroup(ctx context.Context, workspace, group, role string, by Who, at time.Time) (GrantChange, error) {
	c, ok, err := db.CompanySignInOf(ctx, workspace)
	if err != nil {
		return GrantChange{}, err
	}
	if !ok {
		return GrantChange{}, ErrUnknownGroup
	}
	var tenant string
	err = db.pool.QueryRow(ctx, `SELECT tenant FROM company_groups WHERE provider_config = $1 AND group_id = $2 ORDER BY seen_at DESC LIMIT 1`, c.Provider, group).Scan(&tenant)
	if errors.Is(err, pgx.ErrNoRows) {
		return GrantChange{}, ErrUnknownGroup
	}
	if err != nil {
		return GrantChange{}, err
	}
	return db.AddGrant(ctx, Grant{Level: levels.Org, LevelID: c.Org, GranteeKind: GranteeGroup, Grantee: group,
		ProviderConfig: c.Provider, Tenant: tenant, Role: role, By: by, At: at}, GrantOwner)
}

// RemoveGroupGrant takes a group's role at the workspace away (RemoveGrant).
func (db *DB) RemoveGroupGrant(ctx context.Context, workspace, group string, by Who, at time.Time) (bool, error) {
	_, found, err := db.RemoveGrant(ctx, levels.Org, workspace, GranteeGroup, group, by, at, GrantOwner)
	return found, err
}

// syncedSignIn is whether the company keeps workspace's people in sync, so
// their groups come from it. Someone it turned off or removed is refused
// (auth.ErrLeftCompany); someone it never sent signs in, with no group.
func syncedSignIn(ctx context.Context, tx pgx.Tx, workspace string, identityID int64) (bool, error) {
	var synced, off bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM company_sync WHERE org_id = $1),
		EXISTS (SELECT 1 FROM company_people p JOIN identities i ON i.subject = p.external_id WHERE p.org_id = $1 AND i.id = $2 AND NOT p.active)`,
		workspace, identityID).Scan(&synced, &off)
	if err == nil && off {
		return true, auth.ErrLeftCompany
	}
	return synced, err
}

// seenGroups keeps, in tx, the groups sign-in s of a company carried, for the
// picker (at most MaxCompanyGroups), and gives those the session keeps: the
// ones with a role from this provider first, so someone in more than
// access.MaxGroups groups never loses a role by the order the company sends
// them in.
func seenGroups(ctx context.Context, tx pgx.Tx, s access.SignIn) ([]string, error) {
	groups := slices.DeleteFunc(slices.Clone(s.Groups), func(g string) bool { return g == "" || len(g) > maxGrantField })
	if len(groups) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `SELECT DISTINCT grantee FROM grants WHERE grantee_kind = $1 AND provider_config = $2 AND tenant = $3 AND grantee = ANY($4)`,
		GranteeGroup, s.Provider, s.Tenant, groups)
	if err != nil {
		return nil, err
	}
	granted, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	kept := cleanGroups(slices.Concat(granted, groups))
	if _, err := tx.Exec(ctx, `INSERT INTO company_groups (provider_config, tenant, group_id, seen_at) SELECT $1, $2, g, $4 FROM unnest($3::text[]) g GROUP BY g
		ON CONFLICT (provider_config, tenant, group_id) DO UPDATE SET seen_at = greatest(company_groups.seen_at, EXCLUDED.seen_at)`,
		s.Provider, s.Tenant, groups, s.At); err != nil {
		return nil, err
	}
	_, err = tx.Exec(ctx, `DELETE FROM company_groups c USING (SELECT tenant, group_id FROM company_groups WHERE provider_config = $1
			ORDER BY seen_at DESC, group_id OFFSET $2) old
		WHERE c.provider_config = $1 AND c.tenant = old.tenant AND c.group_id = old.group_id
		AND NOT EXISTS (SELECT 1 FROM grants g WHERE g.grantee_kind = $3 AND g.provider_config = $1 AND g.grantee = c.group_id)`,
		s.Provider, MaxCompanyGroups, GranteeGroup)
	return kept, err
}

// saveAccountGroups keeps, in tx, groups (as the session keeps them: at most
// access.MaxGroups, those with a role first) as the groups the newest
// company sign-in s of identity identityID carried for workspace, with that
// person's account, beyond the session (#1639): GroupRoleOf reads them. An
// older sign-in never replaces a newer one. While the company keeps its
// people in sync (synced) a sign-in's own groups count for nothing, so any
// kept before go.
func saveAccountGroups(ctx context.Context, tx pgx.Tx, identityID int64, workspace string, s access.SignIn, groups []string, synced bool) error {
	if synced {
		_, err := tx.Exec(ctx, `DELETE FROM account_groups WHERE org_id = $2 AND account_id = (SELECT account_id FROM identities WHERE id = $1)`,
			identityID, workspace)
		return err
	}
	_, err := tx.Exec(ctx, `INSERT INTO account_groups (account_id, org_id, provider_config, tenant, groups, signed_in_at)
		SELECT account_id, $2, $3, $4, $5, $6 FROM identities WHERE id = $1
		ON CONFLICT (account_id, org_id) DO UPDATE SET provider_config = $3, tenant = $4, groups = $5, signed_in_at = $6
		WHERE account_groups.signed_in_at <= EXCLUDED.signed_in_at`,
		identityID, workspace, s.Provider, s.Tenant, cleanGroups(groups), s.At)
	return err
}

// GroupRole is what the roles a workspace gives company groups say of one
// person (#1639).
type GroupRole int

const (
	// NoGroupRoles: the workspace gives no group a role.
	NoGroupRoles GroupRole = iota
	// InRoleGroup: a group with a role there is among the person's groups.
	InRoleGroup
	// NotInRoleGroup: their groups are known, and none has a role there:
	// their newest company sign-in carried none of them, or the company,
	// keeping its people in sync, turned them off or has them in none.
	NotInRoleGroup
	// GroupsUnknown: groups have roles there, and nothing kept says
	// whether the person is in one (they never signed in with the company,
	// or not since their groups were kept).
	GroupsUnknown
)

// groupRoleSQL answers, after WITH and grantLevelKeys ($2 and $3 its
// level kinds and keys), for the code host account whose sign-in
// identity (provider config $5) has the subject $4: whether the
// workspace gives a group a role, whether it has a company sign-in,
// whether that keeps its people in sync, whether the person's account is
// known, and from each source of their groups whether one with a role is
// among them.
const groupRoleSQL = `,
	rg AS (SELECT g.provider_config, g.tenant, g.grantee FROM grants g JOIN keys k ON g.level = k.kind AND g.level_id = k.key
		WHERE g.grantee_kind = 'group'),
	c AS (SELECT c.org_id, c.provider_config, y.org_id IS NOT NULL AS synced, coalesce(y.tenant, '') AS sync_tenant
		FROM company_signins c LEFT JOIN company_sync y ON y.org_id = c.org_id
		WHERE c.org_id::text IN (SELECT org FROM org_of WHERE org IS NOT NULL) LIMIT 1),
	acct AS (SELECT DISTINCT account_id FROM identities WHERE provider_config = $5 AND subject = $4),
	person AS (SELECT p.id, p.active FROM company_people p JOIN c ON p.org_id = c.org_id AND c.synced
		JOIN identities i ON i.subject = p.external_id AND i.provider_config = c.provider_config
		WHERE i.account_id IN (SELECT account_id FROM acct)),
	saved AS (SELECT a.tenant, a.groups FROM account_groups a JOIN c ON a.org_id = c.org_id AND a.provider_config = c.provider_config
		WHERE a.account_id IN (SELECT account_id FROM acct) ORDER BY a.signed_in_at DESC LIMIT 1)
	SELECT EXISTS (SELECT 1 FROM rg), EXISTS (SELECT 1 FROM c), coalesce((SELECT synced FROM c), false), EXISTS (SELECT 1 FROM acct),
		EXISTS (SELECT 1 FROM identities i JOIN c ON i.provider_config = c.provider_config WHERE i.account_id IN (SELECT account_id FROM acct)),
		EXISTS (SELECT 1 FROM person p JOIN company_sync_members m ON m.person_id = p.id JOIN company_sync_groups g ON g.id = m.group_id
			JOIN c ON true JOIN rg ON rg.provider_config = c.provider_config AND rg.tenant = c.sync_tenant AND rg.grantee = g.group_key
			WHERE p.active),
		EXISTS (SELECT 1 FROM saved),
		EXISTS (SELECT 1 FROM saved s JOIN c ON true JOIN rg ON rg.provider_config = c.provider_config AND rg.tenant = s.tenant AND rg.grantee = ANY (s.groups))`

// groupRoleOf is the GroupRole groupRoleSQL's answers give.
func groupRoleOf(anyGroup, signIn, synced, account, companyIdentity, syncIn, saved, savedIn bool) GroupRole {
	switch {
	case !anyGroup:
		return NoGroupRoles
	case !signIn || !account:
		return GroupsUnknown
	case synced && !companyIdentity:
		return GroupsUnknown
	case synced && syncIn, !synced && savedIn:
		return InRoleGroup
	case !synced && !saved:
		return GroupsUnknown
	}
	return NotInRoleGroup
}

// codeHostIdentity is the provider config of a sign-in with the code host,
// whose subject is the code host account's ID.
const codeHostIdentity = auth.ProviderGitHub
