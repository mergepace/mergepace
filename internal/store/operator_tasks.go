package store

import (
	"context"
	"errors"
	"fmt"
	"time"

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

// SaveOperatorCaseTask keeps issue as the Mergepace task case caseID made
// (#1099), in a row of its own so the case links to it even when its log
// line couldn't be saved. The first one kept stays: saving again changes
// nothing.
func (db *DB) SaveOperatorCaseTask(ctx context.Context, caseID int64, issue int, at time.Time) error {
	if issue <= 0 {
		return fmt.Errorf("store: a case's task needs an issue number, got %d", issue)
	}
	_, err := db.pool.Exec(ctx, `INSERT INTO operator_case_tasks (case_id, issue, at) VALUES ($1, $2, $3)
		ON CONFLICT (case_id) DO NOTHING`, caseID, issue, at)
	return err
}

// OperatorCaseTask is the issue case caseID made a Mergepace task of, 0
// for none kept.
func (db *DB) OperatorCaseTask(ctx context.Context, caseID int64) (int, error) {
	var n int
	err := db.pool.QueryRow(ctx, `SELECT issue FROM operator_case_tasks WHERE case_id = $1`, caseID).Scan(&n)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	return n, err
}
