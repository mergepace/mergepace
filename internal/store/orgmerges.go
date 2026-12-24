package store

import (
	"context"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/orglimits"
)

// The monthly merge cap's saved count (#90): each merged agent pull request
// adds to its organization's month once, whoever saves it.

// addOrgMergeSQL saves one merge ($1 org, $2 month, $3 repo, $4 pull
// request) and adds it to the month's count only when it is new; then
// forgets the organization's months before the last one ($5), so the rows
// stay bounded.
const addOrgMergeSQL = `WITH ins AS (
		INSERT INTO org_month_merges (org, month, repo, pr) VALUES ($1, $2, $3, $4)
		ON CONFLICT DO NOTHING RETURNING 1
	), counted AS (
		INSERT INTO org_month_merge_counts (org, month, n) SELECT $1, $2, 1 FROM ins
		ON CONFLICT (org, month) DO UPDATE SET n = org_month_merge_counts.n + 1
		RETURNING 1
	), old AS (
		DELETE FROM org_month_merges WHERE org = $1 AND month < $5 RETURNING 1
	)
	DELETE FROM org_month_merge_counts WHERE org = $1 AND month < $5`

// AddOrgMerge counts the merge of agent pull request pr in repo
// ("owner/name", any case), merged at at, in its organization's month. The
// same merge saved again counts once. A repo with no owner adds nothing.
func (db *DB) AddOrgMerge(ctx context.Context, repo string, pr int, at time.Time) error {
	org := strings.ToLower(orglimits.OrgOf(repo))
	if org == "" || pr <= 0 {
		return nil
	}
	month := orglimits.MonthOf(at)
	_, err := db.pool.Exec(ctx, addOrgMergeSQL, org, month, strings.ToLower(strings.TrimSpace(repo)), pr, month.AddDate(0, -1, 0))
	return err
}

// OrgMonthMerges is how many agent pull requests org (any case) merged in
// the month that starts at month (orglimits.MonthOf), as saved, added
// together with the other accounts of org's workspace (#804: one plan per
// workspace, so its merges count together). Each account keeps its own
// rows, so a source that moves to another workspace takes them along.
func (db *DB) OrgMonthMerges(ctx context.Context, org string, month time.Time) (int, error) {
	var n int
	err := db.pool.QueryRow(ctx, `WITH `+workspaceAccountsSQL+`
		SELECT COALESCE(sum(n), 0)::int FROM org_month_merge_counts WHERE month = $2 AND org IN (SELECT org FROM accounts)`,
		strings.ToLower(strings.TrimSpace(org)), orglimits.MonthOf(month)).Scan(&n)
	return n, err
}

// graceSQL reads the earliest grace start for month $2 among the
// accounts of $1's workspace (#804), and starts $1's at $3 when none of
// them has one: the no-op update makes a run that loses a race read the
// winner's row rather than nothing. It forgets the org's graces before the
// last month ($4).
const graceSQL = `WITH old AS (
		DELETE FROM org_cap_grace WHERE org = $1 AND month < $4 RETURNING 1
	), ` + workspaceAccountsSQL + `, have AS (
		SELECT min(started_at) AS at FROM org_cap_grace WHERE month = $2 AND org IN (SELECT org FROM accounts)
	), ins AS (
		INSERT INTO org_cap_grace (org, month, started_at) SELECT $1, $2, $3 WHERE (SELECT at FROM have) IS NULL
		ON CONFLICT (org, month) DO UPDATE SET started_at = org_cap_grace.started_at
		RETURNING started_at
	)
	SELECT COALESCE((SELECT at FROM have), (SELECT started_at FROM ins))`

// GraceStart is when the grace of org's workspace in month
// (orglimits.MonthOf) began: the earliest of its accounts', starting
// org's at now when none of them has one (orglimits.GraceStart).
func (db *DB) GraceStart(ctx context.Context, org string, month, now time.Time) (time.Time, error) {
	m := orglimits.MonthOf(month)
	var at time.Time
	err := db.pool.QueryRow(ctx, graceSQL, strings.ToLower(strings.TrimSpace(org)), m, now.UTC(), m.AddDate(0, -1, 0)).Scan(&at)
	return at.UTC(), err
}
