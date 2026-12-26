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
