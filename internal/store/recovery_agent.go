package store

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Recovery by the organization's own agent (#139; migration
// 0192_recovery_agent.sql): the open check names its recovery start and
// the case it was given, and keeps the start's one answer.

// recoveryCaseMax is the most of a case kept (the case aims under 4,000
// tokens).
const recoveryCaseMax = 32000

// ErrRecoveryAnswered is AnswerRecoveryCheck's error when the check isn't
// open for that start, or already has its answer.
var ErrRecoveryAnswered = errors.New("this recovery check isn't waiting for an answer from this start")

// SetRecoveryStart records on open check id the recovery start made for it
// and the case it was given. A closed check is ErrRecoveryNotOpen.
func (db *DB) SetRecoveryStart(ctx context.Context, id int64, startID, caseText string) error {
	tag, err := db.pool.Exec(ctx, `UPDATE recovery_checks SET start_id = $2, case_text = $3 WHERE id = $1 AND closed IS NULL`,
		id, strings.TrimSpace(startID), cutText(caseText, recoveryCaseMax))
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrRecoveryNotOpen
	}
	return nil
}

// RecoveryCheckForStart is repo's open check that recovery start startID
// works out; found is false when there is none (closed, another start's,
// or none open).
func (db *DB) RecoveryCheckForStart(ctx context.Context, repo, startID string) (c RecoveryCheck, found bool, err error) {
	startID = strings.TrimSpace(startID)
	if startID == "" {
		return RecoveryCheck{}, false, nil
	}
	var answered *time.Time
	err = db.pool.QueryRow(ctx, `SELECT id, repo, opened, due, stuck_key, helper, connection, start_id, case_text, answered
		FROM recovery_checks WHERE repo = $1 AND start_id = $2 AND closed IS NULL`, strings.ToLower(strings.TrimSpace(repo)), startID).
		Scan(&c.ID, &c.Repo, &c.Opened, &c.Due, &c.StuckKey, &c.Helper, &c.Connection, &c.StartID, &c.Case, &answered)
	if errors.Is(err, pgx.ErrNoRows) {
		return RecoveryCheck{}, false, nil
	}
	if err != nil {
		return RecoveryCheck{}, false, err
	}
	if answered != nil {
		c.Answered = *answered
	}
	return c, true, nil
}

// AnswerRecoveryCheck keeps raw as the answer of repo's open check that
// recovery start startID works out, once: no such open check, or one with
// its answer already, is ErrRecoveryAnswered and nothing changes. The
// answer is kept as text only; the runner checks it against the case.
func (db *DB) AnswerRecoveryCheck(ctx context.Context, repo, startID, raw string, now time.Time) error {
	startID = strings.TrimSpace(startID)
	if startID == "" {
		return ErrRecoveryAnswered
	}
	tag, err := db.pool.Exec(ctx, `UPDATE recovery_checks SET answer = $3, answered = $4
		WHERE repo = $1 AND start_id = $2 AND closed IS NULL AND answered IS NULL`,
		strings.ToLower(strings.TrimSpace(repo)), startID, cutText(raw, recoveryAnswerMax), now)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrRecoveryAnswered
	}
	return nil
}
