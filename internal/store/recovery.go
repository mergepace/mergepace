package store

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

// Recovery's saved state (docs/design/recovery/README.md; #137;
// migration 0191_recovery.sql): checks, the actions tried, and the caps'
// counts, so a restart or another server copy never asks the helper twice
// or acts twice.

// Limits of what recovery keeps.
const (
	// recoveryAnswerMax is the most of a helper's raw answer kept.
	recoveryAnswerMax = 8000
	// recoveryResultMax is the most of a result line kept.
	recoveryResultMax = 500
	// KeepRecoveryChecks is how long closed checks are kept.
	KeepRecoveryChecks = 30 * 24 * time.Hour
	// KeepRecoveryTries is how long a tried action is remembered: longer
	// than any condition it names lasts (a head, a claim, a day).
	KeepRecoveryTries = 7 * 24 * time.Hour
	// recoveryCleanMax is the most old rows one cleaning deletes.
	recoveryCleanMax = 500
)

// The kinds of recovery_counts.
const (
	recoveryCountActions = "actions" // per repository, per UTC day
	recoveryCountChecks  = "checks"  // per model connection, per UTC month
)

// recoveryStages delete an organization's recovery rows with its data
// ("Delete this organization's data"). Added after the stages already
// listed, so a deletion under way keeps its place in them.
var recoveryStages = []orgDeleteStage{
	{table: "recovery_checks", key: "repo"},
	{table: "recovery_tries", key: "repo"},
	{table: "recovery_counts", match: `kind = '` + recoveryCountActions + `' AND lower(split_part(owner, '/', 1)) = $1`},
	// The model connections' counts are kept under kind:organization:
	// connection (askwho.CountKey).
	{table: "recovery_counts", match: `kind = '` + recoveryCountChecks + `' AND lower(split_part(owner, ':', 2)) = $1`},
}

func init() { orgDeleteStages = append(orgDeleteStages, recoveryStages...) }

// RecoveryCheck is one saved check.
type RecoveryCheck struct {
	ID     int64
	Repo   string
	Opened time.Time
	Closed time.Time // zero while open
	// Due is the earliest the repository's next check may open (opened
	// plus Recover after, as set when this one opened).
	Due        time.Time
	StuckKey   string
	Helper     string
	Connection string
	Answer     string
	Action     string
	Target     string
	Sure       string
	Decision   string
	Result     string
	// Told is the line shown to people for this check ("" when none).
	Told string
	// StartID and Case are the agent helper's recovery start and the case
	// it was given (LinkRecoveryStart, SaveRecoveryCase); Answered is when its answer came,
	// zero until then (AnswerRecoveryCheck).
	StartID  string
	Case     string
	Answered time.Time
}

// Open reports whether c hasn't ended.
func (c RecoveryCheck) Open() bool { return c.Closed.IsZero() }

// RecoveryEnd is how a check ended.
type RecoveryEnd struct {
	Answer, Action, Target, Sure, Decision, Result string
	// Told is the line shown to people ("" when none).
	Told string
}

// ErrRecoveryDue is OpenRecoveryCheck's error for a due time that isn't
// after now: the next check would have no wait before it.
var ErrRecoveryDue = errors.New("a recovery check needs a due time after now: pass now plus Recover after")

// ErrRecoveryNotOpen is CloseRecoveryCheck's error for a check that is
// closed already (another copy closed it) or unknown.
var ErrRecoveryNotOpen = errors.New("this recovery check is closed already")

func cutText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[:n]
	for len(s) > 0 && !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}

// OpenRecoveryCheck opens a check for repo, unless one is open already
// (opened false: whichever copy opened it does the work). due is the
// earliest the repository's next check may open (now plus Recover after),
// saved with the check; one not after now is ErrRecoveryDue and opens
// nothing. It also cleans out closed checks older than KeepRecoveryChecks
// and tries older than KeepRecoveryTries, a bounded number each time.
//
// A check left open by a copy that stopped before CloseRecoveryCheck keeps
// every later open answering opened false: the caller treats an open check
// older than the helper's time limit plus a margin as abandoned and closes
// it (LastRecoveryCheck, then CloseRecoveryCheck with decision none).
func (db *DB) OpenRecoveryCheck(ctx context.Context, repo, stuckKey, helper, connection string, due, now time.Time) (id int64, opened bool, err error) {
	if !due.After(now) {
		return 0, false, ErrRecoveryDue
	}
	repo = strings.ToLower(strings.TrimSpace(repo))
	err = db.pool.QueryRow(ctx, `INSERT INTO recovery_checks (repo, opened, due, stuck_key, helper, connection)
		VALUES ($1, $2, $3, $4, $5, $6) ON CONFLICT (repo) WHERE closed IS NULL DO NOTHING RETURNING id`,
		repo, now, due, stuckKey, helper, connection).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	if _, err := db.pool.Exec(ctx, `DELETE FROM recovery_checks WHERE id IN
		(SELECT id FROM recovery_checks WHERE closed IS NOT NULL AND closed < $1 LIMIT $2)`, now.Add(-KeepRecoveryChecks), recoveryCleanMax); err != nil {
		return id, true, err
	}
	_, err = db.pool.Exec(ctx, `DELETE FROM recovery_tries WHERE ctid IN
		(SELECT ctid FROM recovery_tries WHERE at < $1 LIMIT $2)`, now.Add(-KeepRecoveryTries), recoveryCleanMax)
	return id, true, err
}

// CloseRecoveryCheck ends open check id with how it ended. A check that is
// closed already is ErrRecoveryNotOpen, and nothing changes.
func (db *DB) CloseRecoveryCheck(ctx context.Context, id int64, end RecoveryEnd, now time.Time) error {
	tag, err := db.pool.Exec(ctx, `UPDATE recovery_checks SET closed = $2, answer = $3, action = $4, target = $5,
		sure = $6, decision = $7, result = $8, told = $9 WHERE id = $1 AND closed IS NULL`,
		id, now, cutText(end.Answer, recoveryAnswerMax), end.Action, end.Target, end.Sure, end.Decision, cutText(end.Result, recoveryResultMax),
		cutText(end.Told, recoveryAnswerMax))
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrRecoveryNotOpen
	}
	return nil
}

// LastRecoveryCheck is repo's newest check, open or not; found is false
// when it has none.
func (db *DB) LastRecoveryCheck(ctx context.Context, repo string) (c RecoveryCheck, found bool, err error) {
	var closed, answered *time.Time
	err = db.pool.QueryRow(ctx, `SELECT id, repo, opened, closed, due, stuck_key, helper, connection, answer, action, target, sure, decision, result, told,
		start_id, case_text, answered
		FROM recovery_checks WHERE repo = $1 ORDER BY opened DESC, id DESC LIMIT 1`, strings.ToLower(strings.TrimSpace(repo))).
		Scan(&c.ID, &c.Repo, &c.Opened, &closed, &c.Due, &c.StuckKey, &c.Helper, &c.Connection, &c.Answer, &c.Action, &c.Target, &c.Sure, &c.Decision, &c.Result, &c.Told,
			&c.StartID, &c.Case, &answered)
	if errors.Is(err, pgx.ErrNoRows) {
		return RecoveryCheck{}, false, nil
	}
	if err != nil {
		return RecoveryCheck{}, false, err
	}
	if closed != nil {
		c.Closed = *closed
	}
	if answered != nil {
		c.Answered = *answered
	}
	return c, true, nil
}

// RecoveryTried are the keys (recovery.TryKey) of the actions tried on
// repo within KeepRecoveryTries of now.
func (db *DB) RecoveryTried(ctx context.Context, repo string, now time.Time) (map[string]bool, error) {
	rows, err := db.pool.Query(ctx, `SELECT key FROM recovery_tries WHERE repo = $1 AND at >= $2`,
		strings.ToLower(strings.TrimSpace(repo)), now.Add(-KeepRecoveryTries))
	if err != nil {
		return nil, err
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(keys))
	for _, k := range keys {
		out[k] = true
	}
	return out, nil
}

// RecoveryActionsToday is how many actions ran on repo on now's UTC day.
func (db *DB) RecoveryActionsToday(ctx context.Context, repo string, now time.Time) (int, error) {
	return db.recoveryCount(ctx, recoveryCountActions, strings.ToLower(strings.TrimSpace(repo)), dayOf(now))
}

// TryRecoveryAction saves that the action with key is tried on repo, and
// counts it in the day's actions, in one transaction, before it runs. ok
// is false, and nothing is saved, when the key was tried already or the
// day already has perDay actions: then the action must not run.
func (db *DB) TryRecoveryAction(ctx context.Context, repo, key string, perDay int, now time.Time) (ok bool, err error) {
	repo = strings.ToLower(strings.TrimSpace(repo))
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx) // a no-op after Commit
	tag, err := tx.Exec(ctx, `INSERT INTO recovery_tries (repo, key, at) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`, repo, key, now)
	if err != nil || tag.RowsAffected() == 0 {
		return false, err // tried already: nothing saved
	}
	if ok, err := countUnder(ctx, tx, recoveryCountActions, repo, dayOf(now), perDay); err != nil || !ok {
		return false, err // the day is full: the try is rolled back too
	}
	return true, tx.Commit(ctx)
}

// CountModelCheck counts one check on model connection conn in now's UTC
// month, when the month has fewer than perMonth: ok false otherwise, and
// nothing is counted (recovery then uses the rules' words alone).
func (db *DB) CountModelCheck(ctx context.Context, conn string, perMonth int, now time.Time) (ok bool, err error) {
	err = pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		ok, err = countUnder(ctx, tx, recoveryCountChecks, conn, monthOf(now), perMonth)
		return err
	})
	return ok, err
}

// ModelChecksThisMonth is how many checks model connection conn made in
// now's UTC month.
func (db *DB) ModelChecksThisMonth(ctx context.Context, conn string, now time.Time) (int, error) {
	return db.recoveryCount(ctx, recoveryCountChecks, conn, monthOf(now))
}

// countUnder adds one to (kind, owner, period) when it is below limit, in
// tx, and reports whether it did. The row is locked for the read, so two
// copies never both pass the last place.
func countUnder(ctx context.Context, tx pgx.Tx, kind, owner string, period time.Time, limit int) (bool, error) {
	if limit <= 0 {
		return false, nil
	}
	if _, err := tx.Exec(ctx, `INSERT INTO recovery_counts (kind, owner, period, n) VALUES ($1, $2, $3, 0)
		ON CONFLICT DO NOTHING`, kind, owner, period); err != nil {
		return false, err
	}
	var n int
	if err := tx.QueryRow(ctx, `SELECT n FROM recovery_counts WHERE kind = $1 AND owner = $2 AND period = $3 FOR UPDATE`,
		kind, owner, period).Scan(&n); err != nil {
		return false, err
	}
	if n >= limit {
		return false, nil
	}
	_, err := tx.Exec(ctx, `UPDATE recovery_counts SET n = n + 1 WHERE kind = $1 AND owner = $2 AND period = $3`, kind, owner, period)
	return err == nil, err
}

func (db *DB) recoveryCount(ctx context.Context, kind, owner string, period time.Time) (int, error) {
	return db.queryInt(ctx, `SELECT COALESCE((SELECT n FROM recovery_counts WHERE kind = $1 AND owner = $2 AND period = $3), 0)`,
		kind, owner, period)
}

func dayOf(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

func monthOf(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
}
