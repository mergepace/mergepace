package store

// Company sign-in (#5327, part 3 of #982; docs/design/access/README.md,
// "1. Who are you?", "Sessions" and "Data"; migration
// 0160_company_signin.sql says what each column holds): an
// organization's own sign-in provider, at most one per organization, and
// each sign-in in a web session (session_signins) with the organization
// and tenant it came through. The access check (internal/access) reads
// a session's sign-ins as access.SignIn and asks CompanyRequires whether
// an organization requires its sign-in.
//
// The client secret is kept only as the sealed bytes the caller gives
// (secret.Sealer): nothing here opens, logs or prints it.

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mergepace/mergepace/internal/access"
	"github.com/mergepace/mergepace/internal/identity/oidc"
	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/workspaces"
)

// CompanySignInKind is the one provider kind an organization's sign-in
// may be today: the OIDC adapter's.
const CompanySignInKind = oidc.Name

// ErrCompanyProviderTaken is returned by SaveCompanySignIn when another
// organization's sign-in has the provider config ID.
var ErrCompanyProviderTaken = errors.New("Another organization's sign-in already uses this provider. Set up a new one for this organization.")

// ErrNotCompanyProvider is returned by SaveSessionSignIn for a sign-in that
// names an organization whose sign-in isn't (or is no longer) the
// provider it came through: nothing is saved.
var ErrNotCompanyProvider = errors.New("This sign-in didn't come through the organization's own sign-in. Sign in with your company again.")

// CompanySignIn is an organization's own sign-in provider.
type CompanySignIn struct {
	// Org is the organization's ID (orgs.id), OrgName its name (on reads).
	Org     string
	OrgName string
	// Provider is the provider config's ID, which grants to its groups
	// and the session sign-ins through it name.
	Provider string
	// Kind is the adapter (CompanySignInKind).
	Kind string
	// Options are the adapter's options, as oidc.SettingsFrom reads them.
	Options map[string]string
	// SealedSecret is the client secret, sealed with secret.Sealer by the
	// caller: never the secret in the clear.
	SealedSecret []byte
	// Required is whether the organization requires its sign-in.
	Required bool
	// SetBy is who set it, SetAt when.
	SetBy Who
	SetAt time.Time
}

// companyLock is the advisory lock (in a transaction) of one
// organization's sign-in, so two saves never both miss a change.
const companyLock = `SELECT pg_advisory_xact_lock(hashtextextended('company_signin:' || $1, 0))`

// sessionSignInsLock is the advisory lock (in a transaction) of one
// session's sign-ins, so the cap holds when two are saved at once.
const sessionSignInsLock = `SELECT pg_advisory_xact_lock(hashtextextended('session_signins:' || $1, 0))`

// companyCols are the columns scanCompanySignIn reads, from
// company_signins c joined with orgs o.
const companyCols = `c.org_id::text, o.name, c.provider_config, c.kind, c.options, c.sealed_secret, c.required, c.set_by, c.set_by_login, c.set_at`

func scanCompanySignIn(row pgx.Row) (CompanySignIn, error) {
	var c CompanySignIn
	err := row.Scan(&c.Org, &c.OrgName, &c.Provider, &c.Kind, &c.Options, &c.SealedSecret, &c.Required, &c.SetBy.ID, &c.SetBy.Login, &c.SetAt)
	return c, err
}

// issuerAndTenants are the settings whose change ends what came through
// the old ones: the issuer and the allowed tenants (in any order).
func issuerAndTenants(options map[string]string) (string, []string, error) {
	s, err := oidc.SettingsFrom(options)
	if err != nil {
		return "", nil, err
	}
	tenants := slices.Clone(s.Tenants)
	slices.Sort(tenants)
	return s.Issuer, slices.Compact(tenants), nil
}

// SaveCompanySignIn saves c as its organization's sign-in, replacing the
// one it had. changed is whether it had one and the provider config, the
// issuer or the allowed tenants are different now. On a change, what came
// through the old one ends here, in the same transaction: the session
// sign-ins through it (none counts for the organization any more) and
// every group grant naming its provider config, each removal in the audit
// log. A first save reports no change. Its audit entry is added in the
// same transaction.
func (db *DB) SaveCompanySignIn(ctx context.Context, c CompanySignIn) (changed bool, err error) {
	if !isUUID(c.Org) {
		return false, workspaces.ErrNotFound
	}
	if c.Kind != CompanySignInKind {
		return false, fmt.Errorf("A company sign-in of kind %q can't be set up: only %q is supported.", c.Kind, CompanySignInKind)
	}
	if c.Provider == "" || len(c.Provider) > maxGrantField {
		return false, fmt.Errorf("The provider config's ID must be 1 to %d characters.", maxGrantField)
	}
	if err := secret.CheckSealed(c.SealedSecret); err != nil {
		return false, err
	}
	issuer, tenants, err := issuerAndTenants(c.Options)
	if err != nil {
		return false, err
	}
	if c.SetAt.IsZero() {
		return false, errors.New("A company sign-in needs the time it was set (SetAt): pass the server's clock.")
	}
	org := strings.ToLower(c.Org)
	err = pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, companyLock, org); err != nil {
			return err
		}
		o, err := scanWorkspace(tx.QueryRow(ctx, `SELECT `+workspaceCols+` FROM workspaces WHERE id = $1`, org))
		if errors.Is(err, pgx.ErrNoRows) {
			return workspaces.ErrNotFound
		}
		if err != nil {
			return err
		}
		var oldProvider string
		var oldOptions map[string]string
		err = tx.QueryRow(ctx, `SELECT provider_config, options FROM company_signins WHERE org_id = $1`, org).Scan(&oldProvider, &oldOptions)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
		case err != nil:
			return err
		default:
			oldIssuer, oldTenants, oldErr := issuerAndTenants(oldOptions)
			// Old options that can't be read count as changed: the
			// caller ends what came through them (fail closed).
			changed = oldErr != nil || oldProvider != c.Provider || oldIssuer != issuer || !slices.Equal(oldTenants, tenants)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO company_signins (org_id, provider_config, kind, options, sealed_secret, required, set_by, set_by_login, set_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
			ON CONFLICT (org_id) DO UPDATE SET provider_config = $2, kind = $3, options = $4, sealed_secret = $5, required = $6, set_by = $7, set_by_login = $8, set_at = $9`,
			org, c.Provider, c.Kind, jsonMap(c.Options), c.SealedSecret, c.Required, c.SetBy.ID, c.SetBy.Login, c.SetAt); err != nil {
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == "23505" {
				return ErrCompanyProviderTaken
			}
			return err
		}
		if changed {
			if _, err := tx.Exec(ctx, `DELETE FROM session_signins WHERE org_id = $1`, org); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `DELETE FROM company_groups WHERE provider_config = ANY($1)`, []string{oldProvider, c.Provider}); err != nil {
				return err
			}
			// The groups people's sign-ins carried were the old one's.
			if _, err := tx.Exec(ctx, `DELETE FROM account_groups WHERE org_id = $1`, org); err != nil {
				return err
			}
			// Another company, for all Mergepace knows: its people come anew.
			if _, err := tx.Exec(ctx, `DELETE FROM company_sync WHERE org_id = $1`, org); err != nil {
				return err
			}
			if err := endGroupGrants(ctx, tx, oldProvider, c.SetBy, c.SetAt); err != nil {
				return err
			}
		}
		required := "doesn't require it"
		if c.Required {
			required = "requires it"
		}
		return addAudit(ctx, tx, c.SetBy, orgLevelRef(o), "company sign-in set",
			fmt.Sprintf("Set the company sign-in of %s to %s; the organization %s.", o.Name, issuer, required))
	})
	if err != nil {
		return false, err
	}
	return changed, nil
}

// CompanySignInOf is the organization's sign-in; ok is false when it has
// none.
func (db *DB) CompanySignInOf(ctx context.Context, orgID string) (CompanySignIn, bool, error) {
	if !isUUID(orgID) {
		return CompanySignIn{}, false, nil
	}
	return db.companySignIn(ctx, `o.id = $1`, strings.ToLower(orgID))
}

// CompanySignInByName is the sign-in of the organization named name
// (whatever the letter case), for the sign-in page; ok is false when no
// organization has that name or it has no sign-in.
func (db *DB) CompanySignInByName(ctx context.Context, name string) (CompanySignIn, bool, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return CompanySignIn{}, false, nil
	}
	return db.companySignIn(ctx, `lower(o.name) = lower($1)`, name)
}

func (db *DB) companySignIn(ctx context.Context, where string, arg any) (CompanySignIn, bool, error) {
	c, err := scanCompanySignIn(db.pool.QueryRow(ctx, `SELECT `+companyCols+` FROM company_signins c JOIN workspaces o ON o.id = c.org_id WHERE `+where, arg))
	if errors.Is(err, pgx.ErrNoRows) {
		return CompanySignIn{}, false, nil
	}
	if err != nil {
		return CompanySignIn{}, false, err
	}
	return c, true, nil
}

// RemoveCompanySignIn removes the organization's sign-in, the session
// sign-ins through it and the group grants naming its provider config
// (each removal in the audit log); removed is false when it had none.
// Its audit entry is added in the same transaction; at is the server's
// clock.
func (db *DB) RemoveCompanySignIn(ctx context.Context, orgID string, by Who, at time.Time) (removed bool, err error) {
	if !isUUID(orgID) {
		return false, nil
	}
	org := strings.ToLower(orgID)
	err = pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, companyLock, org); err != nil {
			return err
		}
		var provider string
		err := tx.QueryRow(ctx, `DELETE FROM company_signins WHERE org_id = $1 RETURNING provider_config`, org).Scan(&provider)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		removed = true
		if _, err := tx.Exec(ctx, `DELETE FROM session_signins WHERE org_id = $1`, org); err != nil {
			return err
		}
		if err := endGroupGrants(ctx, tx, provider, by, at); err != nil {
			return err
		}
		o, err := scanWorkspace(tx.QueryRow(ctx, `SELECT `+workspaceCols+` FROM workspaces WHERE id = $1`, org))
		if err != nil {
			return err
		}
		return addAudit(ctx, tx, by, orgLevelRef(o), "company sign-in removed", fmt.Sprintf("Removed the company sign-in of %s.", o.Name))
	})
	if err != nil {
		return false, err
	}
	return removed, nil
}

// MaxCompanyGroupGrants is the most group grants CompanyGroupGrants lists.
const MaxCompanyGroupGrants = 200

// CompanyGroupGrants is the group grants that name provider config
// provider (an organization's sign-in): at most MaxCompanyGroupGrants,
// by level and group, and how many there are in all. They are what
// changing that sign-in's issuer or tenants, or removing it, ends.
func (db *DB) CompanyGroupGrants(ctx context.Context, provider string) ([]Grant, int, error) {
	if provider == "" {
		return nil, 0, nil
	}
	var n int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM grants WHERE grantee_kind = $1 AND provider_config = $2`, GranteeGroup, provider).Scan(&n); err != nil {
		return nil, 0, err
	}
	rows, err := db.pool.Query(ctx, `SELECT `+grantCols+` FROM grants WHERE grantee_kind = $1 AND provider_config = $2
		ORDER BY level, level_id, grantee LIMIT $3`, GranteeGroup, provider, MaxCompanyGroupGrants)
	if err != nil {
		return nil, 0, err
	}
	list, err := collectGrants(rows)
	return list, n, err
}

// endGroupGrants removes, in tx, every group grant naming provider config
// provider, by who at at, each with its audit entry (as RemoveGrant
// writes it), under each level's grants lock.
func endGroupGrants(ctx context.Context, tx pgx.Tx, provider string, by Who, at time.Time) error {
	if provider == "" {
		return nil
	}
	rows, err := tx.Query(ctx, `SELECT DISTINCT level, level_id FROM grants WHERE grantee_kind = $1 AND provider_config = $2 ORDER BY level, level_id`, GranteeGroup, provider)
	if err != nil {
		return err
	}
	type spot struct{ level, id string }
	var spots []spot
	for rows.Next() {
		var sp spot
		if err := rows.Scan(&sp.level, &sp.id); err != nil {
			rows.Close()
			return err
		}
		spots = append(spots, sp)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, sp := range spots {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", grantsLockKey(levels.Kind(sp.level), sp.id)); err != nil {
			return err
		}
	}
	rows, err = tx.Query(ctx, `DELETE FROM grants WHERE grantee_kind = $1 AND provider_config = $2 RETURNING `+grantCols, GranteeGroup, provider)
	if err != nil {
		return err
	}
	ended, err := collectGrants(rows)
	if err != nil {
		return err
	}
	for _, g := range ended {
		if err := auditGrant(ctx, tx, GrantChange{By: by, Level: g.Level, LevelID: g.LevelID, GranteeKind: g.GranteeKind, Grantee: g.Grantee,
			ProviderConfig: g.ProviderConfig, Tenant: g.Tenant, OldRole: g.Role, At: at}); err != nil {
			return err
		}
	}
	return nil
}

// companyOrgID is the organization (orgs.id) of an organization level:
// its ID when it is one, else the organization its code account (OrgKey)
// is linked to, "" when it is linked to none.
func companyOrgID(ctx context.Context, q queryRower, org access.Level) (string, error) {
	if org.Kind != access.Organization || org.ID == "" {
		return "", fmt.Errorf("store: %q isn't an organization level", org.Name)
	}
	if isUUID(org.ID) {
		return strings.ToLower(org.ID), nil
	}
	var id string
	err := q.QueryRow(ctx, `SELECT org_id::text FROM workspace_sources WHERE host || ':' || owner_id = $1`, org.ID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return id, err
}

// cleanGroups is groups as kept: no empty or repeated ones, none longer
// than a grant's group can be (it could match no grant), at most
// access.MaxGroups, the first ones kept.
func cleanGroups(groups []string) []string {
	out := make([]string, 0, min(len(groups), access.MaxGroups))
	for _, g := range groups {
		if len(out) == access.MaxGroups {
			break
		}
		if g == "" || len(g) > maxGrantField || slices.Contains(out, g) {
			continue
		}
		out = append(out, g)
	}
	return out
}

// SaveSessionSignIn records sign-in s of identity identityID in the web
// session whose ID hashes to sessionHash, replacing that identity's
// earlier one there. A sign-in through an organization's own provider
// (s.Org) is saved only when that is the organization's sign-in now
// (ErrNotCompanyProvider otherwise); one with no organization (a code
// host or a server-level method) names none. At most access.MaxGroups
// groups are kept, and the session keeps only its access.MaxSignIns
// newest sign-ins: more are dropped, never an error. The rows go with the
// session. The groups a sign-in through an organization carried are also
// kept with the person's account, beyond the session (saveAccountGroups).
func (db *DB) SaveSessionSignIn(ctx context.Context, sessionHash string, identityID int64, s access.SignIn) error {
	if s.Provider == "" {
		return errors.New("store: a sign-in names its provider config")
	}
	return pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, sessionSignInsLock, sessionHash); err != nil {
			return err
		}
		var org *string
		groups := cleanGroups(s.Groups)
		if s.Org.Kind != 0 || s.Org.ID != "" || s.Org.Name != "" || len(s.Org.Within) != 0 {
			id, err := companyOrgID(ctx, tx, s.Org)
			if err != nil {
				return err
			}
			if id == "" {
				return ErrNotCompanyProvider
			}
			// The organization's sign-in is read under its lock, so a save
			// or removal that ends sign-ins through the old one can't miss
			// this one.
			if _, err := tx.Exec(ctx, companyLock, id); err != nil {
				return err
			}
			var ok bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM company_signins WHERE org_id = $1 AND provider_config = $2)`, id, s.Provider).Scan(&ok); err != nil {
				return err
			}
			if !ok {
				return ErrNotCompanyProvider
			}
			org = &id
			synced, err := syncedSignIn(ctx, tx, id, identityID)
			if err != nil {
				return err
			}
			if groups = nil; !synced {
				if groups, err = seenGroups(ctx, tx, s); err != nil {
					return err
				}
			}
			if err := saveAccountGroups(ctx, tx, identityID, id, s, groups, synced); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `INSERT INTO session_signins (session_hash, identity_id, provider_config, signed_in_at, groups, org_id, tenant)
			VALUES ($1, $2, $3, $4, $5, $6, $7)
			ON CONFLICT (session_hash, identity_id) DO UPDATE SET provider_config = $3, signed_in_at = $4, groups = $5, org_id = $6, tenant = $7`,
			sessionHash, identityID, s.Provider, s.At, cleanGroups(groups), org, s.Tenant); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `DELETE FROM session_signins WHERE session_hash = $1 AND identity_id IN (
			SELECT identity_id FROM session_signins WHERE session_hash = $1 ORDER BY signed_in_at DESC, identity_id DESC OFFSET $2)`,
			sessionHash, access.MaxSignIns)
		return err
	})
}

// SessionSignIns is the sign-ins of the web session whose ID hashes to
// sessionHash, newest first, at most access.MaxSignIns with at most
// access.MaxGroups groups each. A sign-in through an organization's
// provider comes with its organization (access.Org of its ID and name);
// while the company keeps its people in sync, its groups are the ones the
// company sent, as they are now, never those the sign-in carried. One
// through a provider that is no longer that organization's sign-in is
// left out. One with no organization (a code host or a server-level
// method) has the zero Org: whether it is the code host's is the
// caller's to say (access.Session.CodeHost).
func (db *DB) SessionSignIns(ctx context.Context, sessionHash string) ([]access.SignIn, error) {
	rows, err := db.pool.Query(ctx, `SELECT s.provider_config, coalesce(s.org_id::text, ''), coalesce(o.name, ''), s.tenant, s.signed_in_at,
			CASE WHEN y.org_id IS NULL THEN s.groups ELSE ARRAY(
				SELECT g.group_key FROM identities i JOIN company_people p ON p.org_id = y.org_id AND p.external_id = i.subject AND p.active
					JOIN company_sync_members m ON m.person_id = p.id JOIN company_sync_groups g ON g.id = m.group_id
				WHERE i.id = s.identity_id AND s.tenant = y.tenant AND EXISTS (SELECT 1 FROM grants r
					WHERE r.grantee_kind = 'group' AND r.provider_config = s.provider_config AND r.grantee = g.group_key)
				ORDER BY 1) END
		FROM session_signins s
		LEFT JOIN workspaces o ON o.id = s.org_id
		LEFT JOIN company_signins c ON c.org_id = s.org_id AND c.provider_config = s.provider_config
		LEFT JOIN company_sync y ON y.org_id = c.org_id
		WHERE s.session_hash = $1 AND (s.org_id IS NULL OR c.org_id IS NOT NULL)
		ORDER BY s.signed_in_at DESC, s.identity_id DESC LIMIT $2`, sessionHash, access.MaxSignIns)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []access.SignIn
	for rows.Next() {
		var s access.SignIn
		var orgID, orgName string
		if err := rows.Scan(&s.Provider, &orgID, &orgName, &s.Tenant, &s.At, &s.Groups); err != nil {
			return nil, err
		}
		if orgID != "" {
			s.Org = access.Org(orgID, orgName)
		}
		if len(s.Groups) > access.MaxGroups {
			s.Groups = s.Groups[:access.MaxGroups]
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// CompanyRequires is the access check's Requires source: whether an
// organization requires its own sign-in, from its saved sign-in. An
// organization with no sign-in (or no organization yet) doesn't; one
// whose answer can't be read does (fail closed, with the error).
func (db *DB) CompanyRequires() access.Requires { return companyRequires{db} }

type companyRequires struct{ db *DB }

var _ access.Requires = companyRequires{}

func (r companyRequires) Required(ctx context.Context, org access.Level) (bool, error) {
	if r.db == nil {
		return true, errors.New("store: no database to read whether the organization requires its sign-in")
	}
	id, err := companyOrgID(ctx, r.db.pool, org)
	if err != nil {
		return true, err
	}
	if id == "" {
		return false, nil
	}
	var required bool
	err = r.db.pool.QueryRow(ctx, `SELECT required FROM company_signins WHERE org_id = $1`, id).Scan(&required)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return true, err
	}
	return required, nil
}
