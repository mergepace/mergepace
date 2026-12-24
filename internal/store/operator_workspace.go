package store

import (
	"context"
	"strings"

	"github.com/jackc/pgx/v5"
)

// OperatorWorkspaceOf is the workspace owner (any case) for the operator's
// page about one workspace: found is false for a name no repository
// holds a place for, the same as one that never existed, so the page
// answers "not found" for both. Saved data only.
func (db *DB) OperatorWorkspaceOf(ctx context.Context, owner string) (o OrgRow, found bool, err error) {
	rows, err := db.pool.Query(ctx, `SELECT org, count(*) FILTER (WHERE freed IS NULL), min(taken) FROM org_repos
		WHERE org = $1 AND NOT `+droppedRow+` GROUP BY org`, strings.ToLower(strings.TrimSpace(owner)))
	if err != nil {
		return o, false, err
	}
	got, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (OrgRow, error) {
		var o OrgRow
		err := row.Scan(&o.Org, &o.Repos, &o.Added)
		return o, err
	})
	if err != nil || len(got) == 0 {
		return o, false, err
	}
	return got[0], true, nil
}

// OrgsSearch lists up to limit (at most MaxOrgsPage) organizations whose
// name holds q (any case), by name: the search on the server admin's list
// of workspaces. A blank q lists none.
func (db *DB) OrgsSearch(ctx context.Context, q string, limit int) ([]OrgRow, error) {
	q = strings.ToLower(strings.TrimSpace(q))
	if q == "" {
		return nil, nil
	}
	limit = min(max(limit, 1), MaxOrgsPage)
	rows, err := db.pool.Query(ctx, `SELECT org, count(*) FILTER (WHERE freed IS NULL), min(taken) FROM org_repos
		WHERE org LIKE $1 ESCAPE '\' AND NOT `+droppedRow+` GROUP BY org
		ORDER BY org LIMIT $2`, "%"+likeEscaper.Replace(q)+"%", limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (OrgRow, error) {
		var o OrgRow
		err := row.Scan(&o.Org, &o.Repos, &o.Added)
		return o, err
	})
}

// OperatorWorkspaceCases lists the open cases of one workspace (open
// true) or its closed ones, newest first, with their places: at most
// limit (1 to 100).
func (db *DB) OperatorWorkspaceCases(ctx context.Context, owner string, open bool, limit int) ([]OperatorCase, error) {
	if limit <= 0 || limit > operatorListMax {
		limit = operatorListMax
	}
	where := `closed IS NOT NULL`
	if open {
		where = `closed IS NULL`
	}
	rows, err := db.pool.Query(ctx, `SELECT `+operatorCaseColumns+` FROM operator_cases WHERE owner = $1 AND `+where+`
		ORDER BY id DESC LIMIT $2`, strings.ToLower(strings.TrimSpace(owner)), limit)
	if err != nil {
		return nil, err
	}
	cases, err := pgx.CollectRows(rows, scanOperatorCase)
	if err != nil {
		return nil, err
	}
	return cases, db.operatorPlaces(ctx, cases)
}

// OperatorWorkspaceLog lists what operators did in one workspace, newest
// first: at most limit (1 to 100).
func (db *DB) OperatorWorkspaceLog(ctx context.Context, owner string, limit int) ([]OperatorAct, error) {
	if limit <= 0 || limit > operatorListMax {
		limit = operatorListMax
	}
	rows, err := db.pool.Query(ctx, `SELECT id, at, by_login, owner, what, why, case_id, owner_gone IS NOT NULL FROM operator_log
		WHERE owner = $1 ORDER BY id DESC LIMIT $2`, strings.ToLower(strings.TrimSpace(owner)), limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (OperatorAct, error) {
		var a OperatorAct
		err := row.Scan(&a.ID, &a.At, &a.By, &a.Owner, &a.What, &a.Why, &a.Case, &a.OwnerGone)
		return a, err
	})
}
