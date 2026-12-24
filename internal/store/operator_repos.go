package store

import (
	"context"
	"strings"
)

// operatorReposMax bounds one workspace's list of repositories for the
// operator's pages.
const operatorReposMax = 1000

// OperatorRepoOrder lists the repositories a workspace (owner) added, the
// first added first, so the operator's pages can call them "Repository 1",
// "Repository 2" without showing a name (docs/design/operator/README.md,
// "What an operator may see"). Freed repositories stay in the order, so a
// number never moves to another repository; dropped ones are left out.
func (db *DB) OperatorRepoOrder(ctx context.Context, owner string) ([]string, error) {
	rows, err := db.pool.Query(ctx, `SELECT repo FROM org_repos WHERE org = $1 AND NOT `+droppedRow+`
		ORDER BY taken, repo LIMIT $2`, strings.ToLower(strings.TrimSpace(owner)), operatorReposMax)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var r string
		if err := rows.Scan(&r); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// OperatorOpenCount is how many cases are open, for the bar's "Operator"
// link: one count, no places read.
func (db *DB) OperatorOpenCount(ctx context.Context) (int, error) {
	var n int
	err := db.pool.QueryRow(ctx, `SELECT count(*) FROM operator_cases WHERE closed IS NULL`).Scan(&n)
	return n, err
}
