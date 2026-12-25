package store

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

// OperatorCaseAct is the newest line of the operator's log about case
// caseID whose what is what (#866: the case's report made a Mergepace task,
// operator.TaskAct, keeps its issue's number in the line's why). found is
// false for none. A case has few log lines, so reading them by case is a
// short scan of the log's newest rows.
func (db *DB) OperatorCaseAct(ctx context.Context, caseID int64, what string) (act OperatorAct, found bool, err error) {
	acts, err := db.queryOperatorLog(ctx, `WHERE case_id = $1 AND what = $2 ORDER BY id DESC LIMIT 1`, caseID, cutText(what, operatorTextMax))
	if err != nil || len(acts) == 0 {
		if errors.Is(err, pgx.ErrNoRows) {
			err = nil
		}
		return OperatorAct{}, false, err
	}
	return acts[0], true, nil
}
