package store

import (
	"context"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/mergepace/mergepace/internal/operator"
)

// WorkspaceAct is one line of the operator log as a workspace's admins see
// it on Help from Mergepace (docs/design/operator/README.md, "What an
// operator may do"): never who did it. Report says the line is about a
// report, or about a case that is gone, so its page words it without whose
// report it is or what it says, and without its why.
type WorkspaceAct struct {
	ID     int64
	At     time.Time
	What   string
	Why    string
	Report bool
}

// WorkspaceActsMax is the most lines one read of WorkspaceActs returns.
const WorkspaceActsMax = 50

// workspaceActsSQL is WorkspaceActs' read: $1 the owner, $2 before, $3
// the limit, $4 operator.Report.
const workspaceActsSQL = `SELECT l.id, l.at, l.what, l.why, l.case_id <> 0 AND coalesce(c.source, $4) = $4
	FROM operator_log l LEFT JOIN operator_cases c ON c.id = l.case_id
	WHERE l.owner = $1 AND l.owner <> '' AND l.by_login <> '' AND ($2::bigint <= 0 OR l.id < $2)
	ORDER BY l.id DESC LIMIT $3`

// WorkspaceActs lists what operators did in workspace owner (any case),
// newest first: the lines with an ID below before (0 for the newest), at
// most limit (1 to WorkspaceActsMax). Only lines an operator wrote count:
// one Mergepace wrote by itself (no login) isn't an operator's doing. A
// blank owner, the server's own lines, lists none. The read pages through
// the operator_log_owner_id index, so a workspace's lines are never sorted.
func (db *DB) WorkspaceActs(ctx context.Context, owner string, before int64, limit int) ([]WorkspaceAct, error) {
	owner = strings.ToLower(strings.TrimSpace(owner))
	if owner == "" {
		return nil, nil
	}
	if limit <= 0 || limit > WorkspaceActsMax {
		limit = WorkspaceActsMax
	}
	rows, err := db.pool.Query(ctx, workspaceActsSQL, owner, before, limit, string(operator.Report))
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (WorkspaceAct, error) {
		var a WorkspaceAct
		err := row.Scan(&a.ID, &a.At, &a.What, &a.Why, &a.Report)
		return a, err
	})
}
