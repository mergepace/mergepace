package store

// Linking and unlinking sign-in methods (#5331, part 6 of #982;
// docs/design/access/README.md, "1. Who are you?"): an account holds at
// most MaxIdentities identities. A new one is linked only after the web
// side has proof from both sides (the person's fresh sign-in on the
// account, and the second sign-in in link mode, auth.LinkProof); here
// the rules that read the database are kept, in one transaction each:
//   - an identity already on this account, or on another account that
//     isn't a lone, empty one, is never linked (unlink it there first);
//   - a lone identity on an empty account (no grants given to it, no
//     agent keys, approvals or connections it added) is moved only when
//     the person confirmed the move, and that account is deleted;
//   - a session signed in only through an organization's own provider
//     links only the account's first code host identity, and only while
//     the account has no grants outside that organization and its
//     projects (grants are never carried by a link or a move);
//   - the last identity is never unlinked, nor the one the session acts
//     with.
// Each change adds an account_changes row (migration 0167), which the
// next sign-in shows as a notice. Nothing is ever matched by an email.

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/hostconnect"
	"github.com/mergepace/mergepace/internal/levels"
)

// MaxIdentities is the most identities (sign-in methods) one account
// holds (docs/design/access, "Data").
const MaxIdentities = 10

// MaxAccountChanges is the most account_changes rows kept per account:
// past it, the oldest go.
const MaxAccountChanges = 100

// maxNotices is the most account changes one notice lists.
const maxNotices = 10

// The kinds of account change.
const (
	ChangeLinked   = "linked"
	ChangeUnlinked = "unlinked"
	ChangeMoved    = "moved"
)

// The refusals of linking and unlinking. Each says what to do next.
var (
	ErrIdentityHere       = errors.New("This sign-in is already linked to your account.")
	ErrIdentityElsewhere  = errors.New("This sign-in belongs to another Mergepace account that has keys or grants. Sign in with it and unlink it there first.")
	ErrTooManyIdentities  = fmt.Errorf("Your account already has %d sign-in methods, the most it can have. Unlink one first.", MaxIdentities)
	ErrCompanyOnlyLink    = errors.New("With only your company's sign-in, you can link your first GitHub account and nothing else. Sign in with GitHub to link more.")
	ErrCompanyOnlyGrants  = errors.New("Your account has roles outside your company's organization. Ask an Owner there to remove them first: roles never move with a sign-in method.")
	ErrLastIdentity       = errors.New("This is your account's only sign-in method, so it can't be unlinked. Delete the account instead.")
	ErrIdentityInUse      = errors.New("You're signed in with this method in this browser, so it can't be unlinked here.")
	ErrNoSuchIdentity     = errors.New("That sign-in method isn't on your account any more. Reload the page.")
	ErrNotCompanyOnly     = errors.New("This account has a GitHub sign-in: sign in with GitHub to delete it.")
	ErrCompanyAccountMade = errors.New("This account was used with a GitHub sign-in that made agent keys, approvals or connections. Sign in with that GitHub account once, so they stay with it, then delete this account.")
	// ErrIdentityElsewhereMade is ErrIdentityElsewhere (errors.Is says
	// so) for a company sign-in alone on an account tied to a GitHub
	// sign-in's agent keys, approvals or connections (companyAccountMade):
	// it can't be unlinked there, so it says what to do instead.
	ErrIdentityElsewhereMade error = elsewhereMade{}
)

// elsewhereMade is ErrIdentityElsewhereMade's type.
type elsewhereMade struct{}

func (elsewhereMade) Error() string {
	return "This sign-in belongs to another Mergepace account that was used with a GitHub sign-in that made agent keys, approvals or connections. Sign in with that GitHub account once, so they stay with it, then link this sign-in again."
}

func (elsewhereMade) Is(target error) bool { return target == ErrIdentityElsewhere }

// ErrIdentityElsewhereConnected is ErrIdentityElsewhere (errors.Is says
// so) for a sign-in alone on an account that connected a code host's
// group (host_connections): moving it would delete that account, and the
// connection with it, so it says what to do instead.
var ErrIdentityElsewhereConnected error = elsewhereConnected{}

// elsewhereConnected is ErrIdentityElsewhereConnected's type.
type elsewhereConnected struct{}

func (elsewhereConnected) Error() string {
	return "This sign-in belongs to another Mergepace account that connected a group of repositories, and moving it here would remove that connection. Sign in with it to keep using that account, then press Disconnect on its Connect a group page and link this sign-in again."
}

func (elsewhereConnected) Is(target error) bool { return target == ErrIdentityElsewhere }

// connectedGroup reports whether account connected a code host's group
// (host_connections): the connection goes with the account.
func connectedGroup(ctx context.Context, tx pgx.Tx, account int64) (bool, error) {
	var yes bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM host_connections WHERE account_id = $1)`, account).Scan(&yes)
	return yes, err
}

// LinkedIdentity is one identity of an account, as the account page lists
// it.
type LinkedIdentity struct {
	ID       int64
	Identity auth.Identity
	// Method names its sign-in method: GitHub for a code host identity,
	// "<organization>'s company sign-in" for an organization's own
	// provider (its provider config when the organization is gone), the
	// host's address for another code host.
	Method   string
	LinkedAt time.Time
}

// methodSQL is the SQL for an identity's Method, with i the identities
// row (or any row with its provider_config). Only a code host's config ID has
// a dot: it is a host name, and an organization's provider has a random one.
const methodSQL = `CASE WHEN i.provider_config = '` + auth.ProviderGitHub + `' THEN 'GitHub'
	ELSE COALESCE((SELECT o.name || '''s company sign-in' FROM company_signins c JOIN workspaces o ON o.id = c.org_id
		WHERE c.provider_config = i.provider_config), CASE WHEN i.provider_config LIKE '%.%' THEN i.provider_config END, 'Company sign-in') END`

// AccountIdentities lists account's identities, oldest first (at most
// MaxIdentities, more never being kept).
func (db *DB) AccountIdentities(ctx context.Context, account int64) ([]LinkedIdentity, error) {
	return listIdentities(ctx, db.pool, account)
}

type queryer interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

func listIdentities(ctx context.Context, q queryer, account int64) ([]LinkedIdentity, error) {
	rows, err := q.Query(ctx, `SELECT i.id, i.provider_config, i.issuer, i.subject, i.display, `+methodSQL+`, i.linked_at
		FROM identities i WHERE i.account_id = $1 ORDER BY i.linked_at, i.id LIMIT $2`, account, MaxIdentities+1)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (LinkedIdentity, error) {
		var l LinkedIdentity
		return l, row.Scan(&l.ID, &l.Identity.Provider, &l.Identity.Issuer, &l.Identity.Subject, &l.Identity.Display, &l.Method, &l.LinkedAt)
	})
}

// LinkRequest is one link to check or make.
type LinkRequest struct {
	// Account is the account signed in (it gets the identity).
	Account int64
	// Identity is the one the second sign-in proved (auth.LinkProof).
	Identity auth.Identity
	// CompanyOrg is the organization (orgs.id) whose own provider alone
	// signed this session in: "" when the session signed in through the
	// code host. With it, only the account's first code host identity
	// links, and only with no grants outside that organization.
	CompanyOrg string
	// Move: the person confirmed moving the identity from its lone, empty
	// account (that account is then deleted).
	Move bool
	Now  time.Time
}

// LinkPlan is what linking would do: link a new identity, or move a lone
// one from another account (made MovesFrom) that is then deleted.
type LinkPlan struct {
	Move      bool
	MovesFrom time.Time
	// From is the account a move deletes.
	From int64
	// Method names the identity's sign-in method, as LinkedIdentity.
	Method string
}

// CheckLink says what LinkIdentity would do for req now, changing
// nothing (it only reads, under the same row locks), or its refusal.
func (db *DB) CheckLink(ctx context.Context, req LinkRequest) (LinkPlan, error) {
	var plan LinkPlan
	err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		p, _, err := linkPlan(ctx, tx, req)
		plan = p
		return err
	})
	return plan, err
}

// LinkIdentity links req.Identity to req.Account, or moves it there from
// its lone, empty account when req.Move (that account and its sessions
// are deleted), and records the change for the next sign-in's notice.
// A plan that would move without req.Move is refused with
// ErrIdentityElsewhere's sibling *MoveNeeded, so nothing moves unasked.
func (db *DB) LinkIdentity(ctx context.Context, req LinkRequest) (LinkPlan, error) {
	var plan LinkPlan
	err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		if err := lockIdentity(ctx, tx, req.Identity); err != nil {
			return err
		}
		p, from, err := linkPlan(ctx, tx, req)
		if err != nil {
			return err
		}
		plan = p
		if p.Move && !req.Move {
			return &MoveNeeded{Made: p.MovesFrom}
		}
		kind := ChangeLinked
		if p.Move {
			kind = ChangeMoved
			// The other account goes: its browser and connector sign-ins
			// first (they'd belong to no account), then the account; its
			// one identity is moved before, so the delete leaves it.
			if _, err := tx.Exec(ctx, `UPDATE identities SET account_id = $1, display = $3, linked_at = $4 WHERE account_id = $2`,
				req.Account, from, req.Identity.Display, req.Now); err != nil {
				return err
			}
			if err := deleteAccountRows(ctx, tx, from); err != nil {
				return err
			}
			if u := gitHubUser(req.Identity); u != 0 {
				// Sessions saved before accounts, found by the user ID.
				if _, err := tx.Exec(ctx, `DELETE FROM sign_in_sessions WHERE account_id IS NULL AND user_id = $1`, u); err != nil {
					return err
				}
			}
		} else if _, err := tx.Exec(ctx, `INSERT INTO identities (account_id, provider_config, issuer, subject, display, linked_at) VALUES ($1, $2, $3, $4, $5, $6)`,
			req.Account, req.Identity.Provider, req.Identity.Issuer, req.Identity.Subject, req.Identity.Display, req.Now); err != nil {
			return err
		}
		return addAccountChange(ctx, tx, req.Account, kind, p.Method, req.Identity.Display, req.Now)
	})
	return plan, err
}

// MoveNeeded is LinkIdentity's refusal when the identity is the lone one
// of another, empty account and the person didn't confirm moving it.
type MoveNeeded struct{ Made time.Time }

func (m *MoveNeeded) Error() string {
	return "This sign-in has its own Mergepace account. Confirm moving it here, which deletes that account."
}

// lockIdentity takes, in tx, the locks a first sign-in with id takes
// (SaveSignIn, identityAccount), in the same order, so a sign-in making
// its account now either commits first (and is seen) or waits.
func lockIdentity(ctx context.Context, tx pgx.Tx, id auth.Identity) error {
	if id.Provider == auth.ProviderGitHub {
		u := gitHubUser(id)
		if u == 0 {
			return errors.New("store: a GitHub identity's subject is its user ID")
		}
		if err := lockGitHubUser(ctx, tx, oauthCodeLock, u); err != nil {
			return err
		}
	}
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1, hashtext($2 || '|' || $3 || '|' || $4))`,
		accountLock, id.Provider, id.Issuer, id.Subject)
	return err
}

// linkPlan checks req in tx (the account's row locked) and says what
// linking does; from is the account a move takes the identity from.
func linkPlan(ctx context.Context, tx pgx.Tx, req LinkRequest) (plan LinkPlan, from int64, err error) {
	id := req.Identity
	if req.Account <= 0 || id.Provider == "" || id.Issuer == "" || id.Subject == "" {
		return LinkPlan{}, 0, errors.New("store: a link needs the account and the identity's provider, issuer and subject")
	}
	if _, err := tx.Exec(ctx, `SELECT 1 FROM accounts WHERE id = $1 FOR UPDATE`, req.Account); err != nil {
		return LinkPlan{}, 0, err
	}
	have, err := listIdentities(ctx, tx, req.Account)
	if err != nil {
		return LinkPlan{}, 0, err
	}
	if len(have) == 0 {
		return LinkPlan{}, 0, ErrNoSuchIdentity // the account is gone
	}
	for _, h := range have {
		if sameIdentity(h.Identity, id) {
			return LinkPlan{}, 0, ErrIdentityHere
		}
	}
	if len(have) >= MaxIdentities {
		return LinkPlan{}, 0, ErrTooManyIdentities
	}
	if req.CompanyOrg != "" {
		// A session signed in only through an organization's provider:
		// the first code host identity, with grants in that organization
		// alone (fail closed on anything else).
		if id.Provider != auth.ProviderGitHub {
			return LinkPlan{}, 0, ErrCompanyOnlyLink
		}
		for _, h := range have {
			if h.Identity.Provider == auth.ProviderGitHub {
				return LinkPlan{}, 0, ErrCompanyOnlyLink
			}
		}
		n, err := grantsOutside(ctx, tx, req.Account, req.CompanyOrg)
		if err != nil {
			return LinkPlan{}, 0, err
		}
		if n > 0 {
			return LinkPlan{}, 0, ErrCompanyOnlyGrants
		}
	}
	err = tx.QueryRow(ctx, `SELECT `+methodSQL+` FROM (SELECT $1::text AS provider_config) i`, id.Provider).Scan(&plan.Method)
	if err != nil {
		return LinkPlan{}, 0, err
	}
	var made time.Time
	err = tx.QueryRow(ctx, `SELECT a.id, a.created FROM identities i JOIN accounts a ON a.id = i.account_id
		WHERE i.provider_config = $1 AND i.issuer = $2 AND i.subject = $3`, id.Provider, id.Issuer, id.Subject).Scan(&from, &made)
	if errors.Is(err, pgx.ErrNoRows) {
		return plan, 0, nil
	}
	if err != nil {
		return LinkPlan{}, 0, err
	}
	if err := loneAndEmpty(ctx, tx, from, id); err != nil {
		return LinkPlan{}, 0, err
	}
	plan.Move, plan.MovesFrom, plan.From = true, made, from
	return plan, from, nil
}

// loneAndEmpty checks that account holds id as its only identity and
// nothing anyone would lose with it: no grants given to it, and no agent
// keys, approvals, launchers or connections tied to it (for a GitHub
// identity, those its user ID made; for any other, those of a GitHub
// sign-in the account once had, companyAccountMade), and no code host
// group it connected (connectedGroup). It answers nil when so,
// ErrIdentityElsewhere (or ErrIdentityElsewhereMade, or
// ErrIdentityElsewhereConnected) when not, or the
// database's error (the link is refused either way: fail closed). Its
// row is locked.
func loneAndEmpty(ctx context.Context, tx pgx.Tx, account int64, id auth.Identity) error {
	if _, err := tx.Exec(ctx, `SELECT 1 FROM accounts WHERE id = $1 FOR UPDATE`, account); err != nil {
		return err
	}
	var identities, grants int
	err := tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM identities WHERE account_id = $1),
		(SELECT count(*) FROM grants WHERE grantee_kind = $2 AND grantee = $1::bigint::text)`, account, GranteeAccount).Scan(&identities, &grants)
	if err != nil {
		return err
	}
	if identities != 1 || grants != 0 {
		return ErrIdentityElsewhere
	}
	connected, err := connectedGroup(ctx, tx, account)
	if err != nil {
		return err
	}
	if connected {
		return ErrIdentityElsewhereConnected
	}
	if id.Provider != auth.ProviderGitHub {
		made, err := companyAccountMade(ctx, tx, account)
		if err != nil {
			return err
		}
		if made {
			return ErrIdentityElsewhereMade
		}
		return nil
	}
	user := gitHubUser(id)
	if user == 0 {
		return ErrIdentityElsewhere // fail closed
	}
	var used bool
	if err := tx.QueryRow(ctx, `SELECT `+madeBySQL("$1::bigint", "$2::text"), user, id.Display).Scan(&used); err != nil {
		return err
	}
	if used {
		return ErrIdentityElsewhere
	}
	return nil
}

// madeBySQL is the SQL condition that the GitHub user (user, an SQL
// bigint, and login, an SQL text that may be ”) made agent keys or
// approvals, or added launchers or connections: what an account with
// that user's identity would lose.
func madeBySQL(user, login string) string {
	return `(EXISTS (SELECT 1 FROM agent_tokens WHERE maker_id = ` + user + `)
		OR EXISTS (SELECT 1 FROM approvals WHERE maker_id = ` + user + ` OR (` + login + ` <> '' AND lower(split_part(agent, '/', 1)) = lower(` + login + `)))
		OR EXISTS (SELECT 1 FROM launchers WHERE created_by_id = ` + user + `)
		OR EXISTS (SELECT 1 FROM connections WHERE added_by_id = ` + user + ` OR (` + login + ` <> '' AND lower(added_by) = lower(` + login + `))))`
}

// companyAccountMade reports whether account (one with no GitHub
// identity now) is tied to agent keys, approvals, launchers or
// connections: those of a GitHub user its browser or connector sign-ins
// were made with (a GitHub identity it once had), unless that user's
// identity is on another account now, which keeps them.
func companyAccountMade(ctx context.Context, tx pgx.Tx, account int64) (bool, error) {
	var made bool
	err := tx.QueryRow(ctx, `WITH users AS (
			SELECT user_id AS id, coalesce(login, '') AS login FROM sign_in_sessions WHERE account_id = $1 AND user_id > 0
			UNION SELECT user_id, '' FROM oauth_grants WHERE account_id = $1 AND user_id > 0
		)
		SELECT EXISTS (SELECT 1 FROM users u WHERE NOT EXISTS (SELECT 1 FROM identities i
			WHERE i.provider_config = $2 AND i.subject = u.id::text AND i.account_id <> $1)
			AND `+madeBySQL("u.id", "u.login")+`)`, account, auth.ProviderGitHub).Scan(&made)
	return made, err
}

// grantsOutside counts the grants given to account at levels outside the
// organization org (orgs.id): its own level and the code accounts linked
// to it count as inside. Grants are only ever made at a workspace (the
// grants table's check, checkGrantLevel; a project's were moved, #808):
// a role on one repository comes from the code host and is never a grant,
// so none counts against a link. A grant whose level is anything else
// counts as outside (fail closed).
func grantsOutside(ctx context.Context, tx pgx.Tx, account int64, org string) (int, error) {
	var n int
	err := tx.QueryRow(ctx, `WITH linked AS (SELECT host || ':' || owner_id AS k FROM workspace_sources WHERE org_id::text = lower($3))
		SELECT count(*) FROM grants g WHERE g.grantee_kind = $1 AND g.grantee = $2::bigint::text AND NOT (
			g.level = 'org' AND (lower(g.level_id) = lower($3) OR g.level_id IN (SELECT k FROM linked)))`,
		GranteeAccount, account, org).Scan(&n)
	return n, err
}

// deleteAccountRows deletes account and its sign-ins (browsers' and
// connectors'), in tx. Its identities and account changes go with it.
func deleteAccountRows(ctx context.Context, tx pgx.Tx, account int64) error {
	for _, q := range []string{
		`DELETE FROM sign_in_sessions WHERE account_id = $1`,
		`DELETE FROM oauth_grants WHERE account_id = $1`,
		`DELETE FROM accounts WHERE id = $1`,
	} {
		if _, err := tx.Exec(ctx, q, account); err != nil {
			return err
		}
	}
	return nil
}

// UnlinkIdentity takes identity (its ID) off account, unless it's the
// account's last one or inUse (the identity the session asking acts
// with). The sign-ins made through it end: browser sessions signed in
// with it (a GitHub one's by its user ID), and agent apps approved with
// it; a GitHub session only loses it. The change is recorded for the next
// sign-in's notice. It returns
// the identity unlinked.
func (db *DB) UnlinkIdentity(ctx context.Context, account, identity int64, inUse auth.Identity, now time.Time) (LinkedIdentity, error) {
	var gone LinkedIdentity
	err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT 1 FROM accounts WHERE id = $1 FOR UPDATE`, account); err != nil {
			return err
		}
		have, err := listIdentities(ctx, tx, account)
		if err != nil {
			return err
		}
		found := false
		for _, h := range have {
			if h.ID == identity {
				gone, found = h, true
			}
		}
		switch {
		case !found:
			return ErrNoSuchIdentity
		case len(have) <= 1:
			return ErrLastIdentity
		case sameIdentity(gone.Identity, inUse):
			return ErrIdentityInUse
		}
		// Sessions signed in through it, then agent apps approved with it. A
		// GitHub session that had another code host's sign-in beside it goes
		// on without that one (AddHostSignIn).
		provider := gone.Identity.Provider
		if _, err := tx.Exec(ctx, `DELETE FROM sign_in_sessions WHERE account_id = $1 AND (user_id IS NULL OR $3) AND id IN
			(SELECT session_hash FROM session_signins WHERE identity_id = $2)`, account, identity, provider == auth.ProviderGitHub); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM host_tokens t USING session_signins s
			WHERE s.identity_id = $1 AND t.session_hash = s.session_hash AND t.id = s.session_hash || ':' || $2::text`, identity, provider); err != nil {
			return err
		}
		user := gitHubUser(gone.Identity)
		if user != 0 {
			if _, err := tx.Exec(ctx, `DELETE FROM sign_in_sessions WHERE user_id = $2 AND (account_id = $1 OR account_id IS NULL)`, account, user); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE oauth_grants SET ended = true, last = NULL, last_at = NULL
			WHERE NOT ended AND (identity_id = $1 OR ($2 <> 0 AND user_id = $2 AND (account_id = $3 OR account_id IS NULL)))`, identity, user, account); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM identities WHERE id = $1 AND account_id = $2`, identity, account); err != nil {
			return err
		}
		return addAccountChange(ctx, tx, account, ChangeUnlinked, gone.Method, gone.Identity.Display, now)
	})
	return gone, err
}

// DeleteCompanyAccount deletes account, one with no GitHub identity (only
// organizations' own sign-ins: ErrNotCompanyOnly otherwise), with its
// sign-ins; the roles given to it are removed first, each with its audit
// line (docs/design/access, "Company-only accounts"). Only while it has
// no agent keys, approvals or connections it added (ErrCompanyAccountMade
// otherwise, changing nothing): those need a GitHub sign-in, which such
// an account may still have had once (companyAccountMade). A code host
// group it connected goes with it (host_connections cascades). Running it
// again for an account that's gone does nothing.
func (db *DB) DeleteCompanyAccount(ctx context.Context, account int64, now time.Time) error {
	return pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT 1 FROM accounts WHERE id = $1 FOR UPDATE`, account); err != nil {
			return err
		}
		have, err := listIdentities(ctx, tx, account)
		if err != nil {
			return err
		}
		for _, h := range have {
			if h.Identity.Provider == auth.ProviderGitHub {
				return ErrNotCompanyOnly
			}
		}
		made, err := companyAccountMade(ctx, tx, account)
		if err != nil {
			return err
		}
		if made {
			return ErrCompanyAccountMade
		}
		rows, err := tx.Query(ctx, `DELETE FROM grants WHERE grantee_kind = $1 AND grantee = $2::bigint::text RETURNING level, level_id, role`, GranteeAccount, account)
		if err != nil {
			return err
		}
		type removed struct{ level, id, role string }
		list, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (removed, error) {
			var g removed
			return g, row.Scan(&g.level, &g.id, &g.role)
		})
		if err != nil {
			return err
		}
		if err := renameHostPerson(ctx, tx, have); err != nil {
			return err
		}
		// The account goes before the audit lines are written, so they
		// name it by its number only, never its name.
		if err := deleteAccountRows(ctx, tx, account); err != nil {
			return err
		}
		for _, g := range list {
			if err := auditGrant(ctx, tx, GrantChange{Level: levels.Kind(g.level), LevelID: g.id, GranteeKind: GranteeAccount,
				Grantee: strconv.FormatInt(account, 10), OldRole: g.role, By: Who{Login: DeletedAccount}, At: now}); err != nil {
				return err
			}
		}
		return nil
	})
}

// renameHostPerson puts DeletedAccount in place of the names of have, an
// account's sign-ins, where a code host's person is recorded as
// hostconnect.PersonID has it: what they made, linked and changed.
func renameHostPerson(ctx context.Context, tx pgx.Tx, have []LinkedIdentity) error {
	var ids []string
	for _, h := range have {
		ids = append(ids, hostconnect.PersonID(h.Identity.Provider, h.Identity.Subject))
	}
	for _, q := range []string{
		`UPDATE workspaces SET made_by_login = $2 WHERE made_by_id = ANY($1)`,
		`UPDATE workspace_sources SET linked_by_login = $2 WHERE linked_by_id = ANY($1)`,
		`UPDATE audit SET by_login = $2 WHERE by_id = ANY($1)`,
	} {
		if _, err := tx.Exec(ctx, q, ids, DeletedAccount); err != nil {
			return err
		}
	}
	return nil
}

// addAccountChange records a change of account's sign-in methods, keeping
// only the MaxAccountChanges newest.
func addAccountChange(ctx context.Context, tx pgx.Tx, account int64, kind, method, display string, at time.Time) error {
	if _, err := tx.Exec(ctx, `INSERT INTO account_changes (account_id, kind, method, display, at) VALUES ($1, $2, $3, $4, $5)`,
		account, kind, method, display, at); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `DELETE FROM account_changes WHERE id IN (SELECT id FROM account_changes WHERE account_id = $1
		ORDER BY at DESC, id DESC OFFSET $2)`, account, MaxAccountChanges)
	return err
}

// AccountChange is one change of an account's sign-in methods, for the
// notice on the next sign-in.
type AccountChange struct {
	Kind    string // ChangeLinked, ChangeUnlinked or ChangeMoved
	Method  string
	Display string
	At      time.Time
}

// UnnoticedAccountChanges lists account's changes made before before (the
// sign-in asking began then) whose notice wasn't shown yet, newest first,
// at most maxNotices.
func (db *DB) UnnoticedAccountChanges(ctx context.Context, account int64, before time.Time) ([]AccountChange, error) {
	rows, err := db.pool.Query(ctx, `SELECT kind, method, display, at FROM account_changes
		WHERE account_id = $1 AND noticed_at IS NULL AND at < $2 ORDER BY at DESC, id DESC LIMIT $3`, account, before, maxNotices)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (AccountChange, error) {
		var c AccountChange
		return c, row.Scan(&c.Kind, &c.Method, &c.Display, &c.At)
	})
}

// HasAccountChanges reports whether account has a change made before
// before whose notice wasn't shown yet (auth asks after a sign-in).
func (db *DB) HasAccountChanges(ctx context.Context, account int64, before time.Time) (bool, error) {
	var has bool
	err := db.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM account_changes WHERE account_id = $1 AND noticed_at IS NULL AND at < $2)`,
		account, before).Scan(&has)
	return has, err
}

// NoticeAccountChanges marks account's changes made before before as
// shown, at now.
func (db *DB) NoticeAccountChanges(ctx context.Context, account int64, before, now time.Time) error {
	_, err := db.pool.Exec(ctx, `UPDATE account_changes SET noticed_at = $3 WHERE account_id = $1 AND noticed_at IS NULL AND at < $2`,
		account, before, now)
	return err
}

// DeleteOldAccountChanges deletes account changes older than AuditKeep
// before now: they are kept as long as the audit.
func (db *DB) DeleteOldAccountChanges(ctx context.Context, now time.Time) (int64, error) {
	tag, err := db.pool.Exec(ctx, `DELETE FROM account_changes WHERE at < $1`, now.Add(-AuditKeep))
	return tag.RowsAffected(), err
}

// sameIdentity reports whether a and b are one identity: the same
// provider config, issuer and subject (never the name shown).
func sameIdentity(a, b auth.Identity) bool {
	return a.Provider == b.Provider && a.Issuer == b.Issuer && a.Subject == b.Subject
}

// gitHubUser is the GitHub user ID of id, 0 for any other identity or a
// subject that isn't one.
func gitHubUser(id auth.Identity) int64 {
	if id.Provider != auth.ProviderGitHub {
		return 0
	}
	u, err := strconv.ParseInt(id.Subject, 10, 64)
	if err != nil || u <= 0 {
		return 0
	}
	return u
}
