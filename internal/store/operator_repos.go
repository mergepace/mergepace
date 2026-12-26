package store

import (
	"context"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/operator"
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

// operatorRunsSQL lists the owners (lower case) where person ($1) had admin
// access to a repository when they last opened its pages.
const operatorRunsSQL = `SELECT DISTINCT lower(split_part(repo, '/', 1)) FROM repo_viewers WHERE person = $1 AND access = 'admin'`

// OperatorRuns are the owners (lower case) of the workspaces person runs
// themselves, from what Mergepace saved when they opened a repository: their
// own Today page shows what is stuck there, so their list of cases leaves it
// out. None for nobody (0).
func (db *DB) OperatorRuns(ctx context.Context, person int64) ([]string, error) {
	if person == 0 {
		return nil, nil
	}
	rows, err := db.pool.Query(ctx, operatorRunsSQL+` LIMIT $2`, person, operatorReposMax)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// OperatorOpenCount is how many open cases person has to look at, for the
// bar's "Operator" link: every one but stuck work in a workspace they run
// themselves (OperatorRuns) and reports waiting for their sender (the team
// wrote last: operator.TheirsTurn), as the list's head counts them. One
// count, no places read.
func (db *DB) OperatorOpenCount(ctx context.Context, person int64) (int, error) {
	var n int
	err := db.pool.QueryRow(ctx, `SELECT count(*) FROM operator_cases c WHERE c.closed IS NULL
		AND NOT (c.source = $2 AND c.owner IN (`+operatorRunsSQL+`))
		AND NOT (c.source = $3 AND coalesce((SELECT m.from_team FROM operator_report_messages m
			WHERE m.case_id = c.id ORDER BY m.id DESC LIMIT 1), false))`,
		person, string(operator.Stuck), string(operator.Report)).Scan(&n)
	return n, err
}
