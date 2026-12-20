package store

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/mergepace/mergepace/internal/integration/plans"
)

// applyPlanSQL saves event $1 and, only when it is new and not older than
// the organization's saved plan, sets the plan ($2 org, $3 name, $4 cap,
// $5 hosted checks, $6 at, $7 ref, $9 paid). A change that ends a plan ($8)
// applies only when it ends the plan in force (same ref, or none saved). A
// plan with a bigger cap (0 is no cap, the biggest; no saved plan counts
// as smaller) forgets the organization's grace, so the new cap gets its
// own 7 days; a renewal or a smaller cap keeps it (owner, 19 Dec: no fresh
// grace on a downgrade or a cancellation). The statement reads org_plans
// as it was before. It returns a row when the event was new.
const applyPlanSQL = `WITH ev AS (
		INSERT INTO plan_events (id, org, at) VALUES ($1, $2, $6)
		ON CONFLICT DO NOTHING RETURNING 1
	), up AS (
		INSERT INTO org_plans (org, name, merges_per_month, hosted_checks, changed_at, ref, paid)
		SELECT $2, $3, $4, $5, $6, $7, $9 FROM ev
		ON CONFLICT (org) DO UPDATE SET name = EXCLUDED.name, merges_per_month = EXCLUDED.merges_per_month,
			hosted_checks = EXCLUDED.hosted_checks, changed_at = EXCLUDED.changed_at, ref = EXCLUDED.ref, paid = EXCLUDED.paid
		WHERE org_plans.changed_at <= EXCLUDED.changed_at
			AND (NOT $8 OR org_plans.ref = '' OR org_plans.ref = EXCLUDED.ref)
		RETURNING 1
	), grace AS (
		DELETE FROM org_cap_grace WHERE org = $2 AND EXISTS (SELECT 1 FROM up)
			AND NOT EXISTS (SELECT 1 FROM org_plans WHERE org = $2
				AND (merges_per_month = 0 OR ($4 <> 0 AND $4 <= merges_per_month)))
	)
	SELECT count(*) FROM ev`

// ApplyPlanChange saves a verified plan change (#91). A replayed event
// (same EventID) changes nothing and reports false; an event older than
// the saved plan is kept as seen but doesn't change the plan.
func (db *DB) ApplyPlanChange(ctx context.Context, c plans.Change) (bool, error) {
	org := strings.ToLower(strings.TrimSpace(c.Org))
	if org == "" || c.EventID == "" {
		return false, errors.New("store: a plan change needs an event and an organization")
	}
	var n int
	err := db.pool.QueryRow(ctx, applyPlanSQL, c.EventID, org, c.Plan.Name,
		max(c.Plan.MergesPerMonth, 0), max(c.Plan.HostedChecks, 0), c.At.UTC(), c.Ref, c.Ends, c.Plan.Paid).Scan(&n)
	return n > 0, err
}

// PlanOf is org's saved plan (any case); false when none is saved.
func (db *DB) PlanOf(ctx context.Context, org string) (plans.Plan, bool, error) {
	var p plans.Plan
	err := db.pool.QueryRow(ctx, `SELECT name, merges_per_month, hosted_checks, paid FROM org_plans WHERE org = $1`,
		strings.ToLower(strings.TrimSpace(org))).Scan(&p.Name, &p.MergesPerMonth, &p.HostedChecks, &p.Paid)
	if errors.Is(err, pgx.ErrNoRows) {
		return plans.Plan{}, false, nil
	}
	return p, err == nil, err
}
