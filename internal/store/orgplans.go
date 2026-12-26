package store

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/mergepace/mergepace/internal/integration/plans"
)

// One plan per workspace (#804): each code account keeps the plan its own
// subscription gives it (org_plans, keyed by its lower-case login), and
// the workspace that holds it uses one of its accounts' plans, the one
// workspace_plans keeps (plans.Keep). An account in no workspace uses its
// own, as before.

// workspaceAccountsSQL is the lower-case logins of $1's workspace's
// accounts, $1 among them (alone when it is in no workspace). It is a
// WITH entry named accounts.
const workspaceAccountsSQL = `accounts AS (
		SELECT lower(h.owner_login) AS org FROM host_owners h
			JOIN workspace_sources l ON l.host = h.host AND l.owner_id = h.owner_id
			WHERE h.owner_login <> '' AND l.org_id = org_id_of_login($1::text)
		UNION SELECT $1::text
	)`

// applyPlanSQL saves event $1 and, only when it is new and not older than
// the account's saved plan, sets the plan ($2 org, $3 name, $4 cap, $5
// hosted checks, $6 at, $7 ref, $9 paid, $10 company sign-in, $11 audit
// log). A change that ends a plan ($8)
// applies only when it ends the plan in force (same ref, or none saved).
// It returns a row when the event was new.
const applyPlanSQL = `WITH ev AS (
		INSERT INTO plan_events (id, org, at) VALUES ($1, $2, $6)
		ON CONFLICT DO NOTHING RETURNING 1
	), up AS (
		INSERT INTO org_plans (org, name, merges_per_month, hosted_checks, changed_at, ref, paid, company_sign_in, audit_log)
		SELECT $2, $3, $4, $5, $6, $7, $9, $10, $11 FROM ev
		ON CONFLICT (org) DO UPDATE SET name = EXCLUDED.name, merges_per_month = EXCLUDED.merges_per_month,
			hosted_checks = EXCLUDED.hosted_checks, changed_at = EXCLUDED.changed_at, ref = EXCLUDED.ref, paid = EXCLUDED.paid,
			company_sign_in = EXCLUDED.company_sign_in, audit_log = EXCLUDED.audit_log
		WHERE org_plans.changed_at <= EXCLUDED.changed_at
			AND (NOT $8 OR org_plans.ref = '' OR org_plans.ref = EXCLUDED.ref)
		RETURNING 1
	)
	SELECT count(*) FROM ev`

// ApplyPlanChange saves a verified plan change (#91) for its account, and
// then which account's plan the account's workspace keeps (#804). A plan
// in use with a bigger cap forgets the grace of the workspace's accounts,
// so the new cap gets its own 7 days; a renewal, a smaller cap, or a
// change to a plan the workspace doesn't use keeps it. A replayed event
// (same EventID) changes nothing and reports false; an event older than
// the saved plan is kept as seen but doesn't change the plan. One
// transaction, with the workspace locked, so two events for its accounts
// at once keep one plan.
func (db *DB) ApplyPlanChange(ctx context.Context, c plans.Change) (bool, error) {
	org := strings.ToLower(strings.TrimSpace(c.Org))
	if org == "" || c.EventID == "" {
		return false, errors.New("store: a plan change needs an event and an organization")
	}
	applied := false
	err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		if err := loginOfRef(ctx, tx, &org); err != nil {
			return err
		}
		var ws *string
		if err := tx.QueryRow(ctx, `SELECT id::text FROM workspaces WHERE id = org_id_of_login($1) FOR UPDATE`, org).Scan(&ws); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		before, err := standingOn(ctx, tx, org)
		if err != nil {
			return err
		}
		// A workspace made after its accounts' plans were saved has no row
		// yet: keep the plan it uses now, so a change to another account's
		// plan can't take it over.
		if ws != nil && before.Has {
			tag, err := tx.Exec(ctx, `INSERT INTO workspace_plans (workspace_id, org, kept_at) VALUES ($1, $2, $3)
				ON CONFLICT (workspace_id) DO NOTHING`, *ws, before.From, c.At.UTC())
			if err != nil {
				return err
			}
			if tag.RowsAffected() > 0 {
				if before, err = standingOn(ctx, tx, org); err != nil {
					return err
				}
			}
		}
		var n int
		if err := tx.QueryRow(ctx, applyPlanSQL, c.EventID, org, c.Plan.Name, max(c.Plan.MergesPerMonth, 0),
			max(c.Plan.HostedChecks, 0), c.At.UTC(), c.Ref, c.Ends, c.Plan.Paid, c.Plan.CompanySignIn, c.Plan.AuditLog).Scan(&n); err != nil {
			return err
		}
		if applied = n > 0; !applied {
			return nil
		}
		after, err := standingOn(ctx, tx, org)
		if err != nil {
			return err
		}
		if ws != nil && after.Has {
			if _, err := tx.Exec(ctx, `INSERT INTO workspace_plans (workspace_id, org, kept_at) VALUES ($1, $2, $3)
				ON CONFLICT (workspace_id) DO UPDATE SET org = EXCLUDED.org, kept_at = EXCLUDED.kept_at
				WHERE workspace_plans.org <> EXCLUDED.org`, *ws, after.From, c.At.UTC()); err != nil {
				return err
			}
		}
		if after.Has && plans.Bigger(after.Plan, before.Plan, before.Has) {
			_, err = tx.Exec(ctx, `WITH `+workspaceAccountsSQL+`
				DELETE FROM org_cap_grace WHERE org IN (SELECT org FROM accounts)`, org)
		}
		return err
	})
	return applied, err
}

// loginOfRef turns *org, when it is a plans.AccountRef, into the
// account's lower-case login, its row held so a rename waits for tx. An
// account whose login isn't known, or is another account's now, keeps its
// reference: its rows are kept under it meanwhile (migration 0228).
func loginOfRef(ctx context.Context, tx pgx.Tx, org *string) error {
	if !plans.IsAccountRef(*org) {
		return nil
	}
	err := tx.QueryRow(ctx, `SELECT lower(owner_login) FROM host_owners
		WHERE account_ref(host, owner_id) = $1 AND owner_login <> '' AND NOT rows_aside FOR SHARE`, *org).Scan(org)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	return err
}

// standingSQL reads $1's workspace's accounts' plans, each with whether
// the workspace kept it.
const standingSQL = `WITH ` + workspaceAccountsSQL + `
	SELECT p.org, p.name, p.merges_per_month, p.hosted_checks, p.paid, p.company_sign_in, p.audit_log,
		EXISTS (SELECT 1 FROM workspace_plans w WHERE w.workspace_id = org_id_of_login($1::text) AND w.org = p.org)
	FROM org_plans p WHERE p.org IN (SELECT org FROM accounts)`

// standingOn is org's plans.Standing, read on q.
func standingOn(ctx context.Context, q interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}, org string) (plans.Standing, error) {
	rows, err := q.Query(ctx, standingSQL, org)
	if err != nil {
		return plans.Standing{}, err
	}
	var accounts []plans.Account
	kept := ""
	for rows.Next() {
		var a plans.Account
		var isKept bool
		if err := rows.Scan(&a.Org, &a.Plan.Name, &a.Plan.MergesPerMonth, &a.Plan.HostedChecks, &a.Plan.Paid,
			&a.Plan.CompanySignIn, &a.Plan.AuditLog, &isKept); err != nil {
			rows.Close()
			return plans.Standing{}, err
		}
		if isKept {
			kept = a.Org
		}
		accounts = append(accounts, a)
	}
	if err := rows.Err(); err != nil {
		return plans.Standing{}, err
	}
	return plans.StandingOf(org, accounts, kept), nil
}

// PlanStanding is where org (any case) stands in its workspace's plan:
// the plan in use and whose it is, its own plan, and the workspace's other
// accounts that pay too.
func (db *DB) PlanStanding(ctx context.Context, org string) (plans.Standing, error) {
	return standingOn(ctx, db.pool, strings.ToLower(strings.TrimSpace(org)))
}

// PlanOf is the plan org's workspace uses (org any case; its own when it
// is in no workspace); false when none of its accounts has one.
func (db *DB) PlanOf(ctx context.Context, org string) (plans.Plan, bool, error) {
	s, err := db.PlanStanding(ctx, org)
	if err != nil {
		return plans.Plan{}, false, err
	}
	return s.Plan, s.Has, nil
}
