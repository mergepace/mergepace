package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mergepace/mergepace/internal/learn"
)

// Trials of "Mergepace tries changes and keeps what helps"
// (docs/design/learning/README.md, "Data"; #551; migration 0202_trials.sql):
// one row per trial, at most one open (trying or watching) per repository,
// and each start's trial and side on its launcher_starts row.

// The trial states (learn.Trial.State).
const (
	TrialTrying   = "trying"
	TrialWatching = "watching"
	TrialKept     = "kept"
	TrialDropped  = "dropped"
	TrialStopped  = "stopped"
	TrialUndone   = "undone"
)

// Limits of what trials keeps.
const (
	// trialsKeep is the most trials kept per repository: a new one drops
	// the oldest finished ones past it.
	trialsKeep = 200
	// trialValueMax is the most bytes of a trial's old or new value kept.
	trialValueMax = 64 << 10
	// trialTextMax is the most bytes of a trial's key, setting, role,
	// source or goal.
	trialTextMax = 200
)

var trialsStage = orgDeleteStage{table: "trials", key: "repo"}

func init() { orgDeleteStages = append(orgDeleteStages, trialsStage) }

// ErrTrialOpen: the repository already has an open trial.
var ErrTrialOpen = errors.New("this repository is already trying a change: one trial at a time")

// ErrTrialTooLong: a trial's value or text is over its limit.
var ErrTrialTooLong = errors.New("this change is too long to try")

// TrialResult is a saved trial with how it ended: the numbers it was
// decided on, when it ended (zero while open) and, for a kept change undone later, when.
type TrialResult struct {
	learn.Trial
	Why      learn.Why
	Finished time.Time
	Undone   time.Time
}

const trialCols = `id, repo, change_key, setting, role, source, goal, state, old_value, new_value, seed, started, ends, finished, undone, why`

func scanTrial(row pgx.Row) (TrialResult, error) {
	var r TrialResult
	var oldV, newV, why []byte
	var seed int64
	var finished, undone *time.Time
	if err := row.Scan(&r.ID, &r.Repo, &r.ChangeKey, &r.Setting, &r.Role, &r.Source, &r.Goal, &r.State,
		&oldV, &newV, &seed, &r.Started, &r.Ends, &finished, &undone, &why); err != nil {
		return TrialResult{}, err
	}
	r.Old, r.New, r.Seed = json.RawMessage(oldV), json.RawMessage(newV), uint64(seed)
	r.Started, r.Ends = r.Started.UTC(), r.Ends.UTC()
	if finished != nil {
		r.Finished = finished.UTC()
	}
	if undone != nil {
		r.Undone = undone.UTC()
	}
	if err := json.Unmarshal(why, &r.Why); err != nil {
		return TrialResult{}, fmt.Errorf("store: trial %d's numbers can't be read: %w", r.ID, err)
	}
	return r, nil
}

// trialValue is v as saved: JSON null when empty, refused when it isn't
// JSON or is too long.
func trialValue(v json.RawMessage) (string, error) {
	if len(v) == 0 {
		return "null", nil
	}
	if len(v) > trialValueMax {
		return "", ErrTrialTooLong
	}
	if !json.Valid(v) {
		return "", errors.New("store: a trial's value must be JSON")
	}
	return string(v), nil
}

// StartTrial saves t as a new trying trial of t.Repo (whatever t.State
// says) and returns it with its ID. It answers ErrTrialOpen when the
// repository has an open trial: the database's own index refuses the
// second, so two server copies starting one at once can't both succeed.
// In the same transaction it drops the repository's oldest finished trials
// past trialsKeep, so the table stays bounded.
func (db *DB) StartTrial(ctx context.Context, t learn.Trial) (TrialResult, error) {
	t.Repo = strings.ToLower(strings.TrimSpace(t.Repo))
	if t.Repo == "" || t.ChangeKey == "" || t.Started.IsZero() || t.Ends.Before(t.Started) {
		return TrialResult{}, errors.New("store: a trial needs its repository, what changes, a start and an end after it")
	}
	for _, s := range []string{t.ChangeKey, t.Setting, t.Role, t.Source, t.Goal} {
		if len(s) > trialTextMax {
			return TrialResult{}, ErrTrialTooLong
		}
	}
	oldV, err := trialValue(t.Old)
	if err != nil {
		return TrialResult{}, err
	}
	newV, err := trialValue(t.New)
	if err != nil {
		return TrialResult{}, err
	}
	var saved TrialResult
	err = pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		var err error
		saved, err = scanTrial(tx.QueryRow(ctx, `INSERT INTO trials (repo, change_key, setting, role, source, goal, state, old_value, new_value, seed, started, ends)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12) RETURNING `+trialCols,
			t.Repo, t.ChangeKey, t.Setting, t.Role, t.Source, t.Goal, TrialTrying, oldV, newV, int64(t.Seed), t.Started.UTC(), t.Ends.UTC()))
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `DELETE FROM trials WHERE id IN (SELECT id FROM trials
			WHERE repo = $1 AND finished IS NOT NULL ORDER BY started DESC, id DESC OFFSET $2)`, t.Repo, trialsKeep)
		return err
	})
	if pe := (*pgconn.PgError)(nil); errors.As(err, &pe) && pe.Code == "23505" && pe.ConstraintName == "trials_open" {
		return TrialResult{}, ErrTrialOpen
	}
	return saved, err
}

// OpenTrial is repo's open (trying or watching) trial, if it has one.
func (db *DB) OpenTrial(ctx context.Context, repo string) (TrialResult, bool, error) {
	r, err := scanTrial(db.pool.QueryRow(ctx, `SELECT `+trialCols+` FROM trials
		WHERE repo = lower($1) AND state IN ('trying', 'watching')`, repo))
	if errors.Is(err, pgx.ErrNoRows) {
		return TrialResult{}, false, nil
	}
	return r, err == nil, err
}

// FinishTrial saves how trial id ended: state and the numbers it was
// decided on. A trial moves only forward, so finishing twice keeps the
// first result: trying may become watching or any end; watching may end
// (kept, dropped, stopped or undone); a kept change may later be undone,
// which keeps the numbers it was kept on and notes when. Anything else
// (a second end, a state that isn't one) changes nothing and is no error,
// so two server copies deciding at once leave the first decision.
func (db *DB) FinishTrial(ctx context.Context, id int64, state string, why learn.Why, now time.Time) error {
	switch state {
	case TrialWatching, TrialKept, TrialDropped, TrialStopped, TrialUndone:
	default:
		return fmt.Errorf("store: %q isn't a state a trial can end in", state)
	}
	w, err := json.Marshal(why)
	if err != nil {
		return err
	}
	now = now.UTC()
	_, err = db.pool.Exec(ctx, `UPDATE trials SET
			state = $2,
			why = CASE WHEN state = 'kept' THEN why ELSE $3::jsonb END,
			finished = CASE WHEN state = 'kept' THEN finished WHEN $2 = 'watching' THEN NULL ELSE $4 END,
			undone = CASE WHEN state = 'kept' THEN $4 ELSE undone END
		WHERE id = $1 AND (
			state = 'trying'
			OR (state = 'watching' AND $2 <> 'watching')
			OR (state = 'kept' AND $2 = 'undone'))`, id, state, string(w), now)
	return err
}

// TrialResults lists repo's trials, newest first, at most limit (and at
// most trialsKeep).
func (db *DB) TrialResults(ctx context.Context, repo string, limit int) ([]TrialResult, error) {
	if limit <= 0 {
		return nil, nil
	}
	limit = min(limit, trialsKeep)
	rows, err := db.pool.Query(ctx, `SELECT `+trialCols+` FROM trials
		WHERE repo = lower($1) ORDER BY started DESC, id DESC LIMIT $2`, repo, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TrialResult
	for rows.Next() {
		r, err := scanTrial(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// TriedSince says whether repo tried changeKey and it was dropped, stopped
// or undone at since or later (a change isn't tried again for 90 days).
func (db *DB) TriedSince(ctx context.Context, repo, changeKey string, since time.Time) (bool, error) {
	var tried bool
	err := db.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM trials
		WHERE repo = lower($1) AND change_key = $2 AND state IN ('dropped', 'stopped', 'undone')
			AND COALESCE(undone, finished) >= $3)`, repo, changeKey, since.UTC()).Scan(&tried)
	return tried, err
}

// SaveStartTrial saves which trial repo's start startID is part of and on
// which side, unless the start already has one: the first saved is kept,
// so the side a run worked on never changes under it. A side that isn't
// new or old, or a start that doesn't exist, saves nothing and is no error.
func (db *DB) SaveStartTrial(ctx context.Context, repo, startID string, trialID int64, side learn.Side) error {
	if trialID <= 0 || (side != learn.SideNew && side != learn.SideOld) {
		return nil
	}
	_, err := db.pool.Exec(ctx, `UPDATE launcher_starts SET trial_id = $3, trial_side = $4
		WHERE lower(repo) = lower($1) AND id = $2 AND trial_id IS NULL`, repo, startID, trialID, string(side))
	return err
}

// StartTrialSide is the trial and side saved for repo's start startID (0
// and "" when it was part of none), and whether there is such a start.
func (db *DB) StartTrialSide(ctx context.Context, repo, startID string) (int64, learn.Side, bool, error) {
	var id *int64
	var side string
	err := db.pool.QueryRow(ctx, `SELECT trial_id, trial_side FROM launcher_starts
		WHERE lower(repo) = lower($1) AND id = $2`, repo, startID).Scan(&id, &side)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, "", false, nil
	}
	if err != nil || id == nil {
		return 0, "", err == nil, err
	}
	return *id, learn.Side(side), true, nil
}

// TrialStart is one start saved with a trial: its ID, its side, and when
// it was made.
type TrialStart struct {
	ID   string
	Side learn.Side
	At   time.Time
}

// MaxTrialStarts bounds TrialStarts: an instruction trial is decided at
// 230 tasks on each side, so a few thousand starts is far more than it
// reads.
const MaxTrialStarts = 5000

// TrialStarts are repo's starts saved with trial trialID (SaveStartTrial),
// oldest first, at most MaxTrialStarts, with their side. Only starts
// Mergepace made have a row, so runs it didn't start are never in it.
func (db *DB) TrialStarts(ctx context.Context, repo string, trialID int64) ([]TrialStart, error) {
	rows, err := db.pool.Query(ctx, `SELECT id, trial_side, at FROM launcher_starts
		WHERE lower(repo) = lower($1) AND trial_id = $2 AND trial_side IN ('new', 'old')
		ORDER BY at, id LIMIT $3`, repo, trialID, MaxTrialStarts)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TrialStart
	for rows.Next() {
		var s TrialStart
		var side string
		if err := rows.Scan(&s.ID, &side, &s.At); err != nil {
			return nil, err
		}
		s.Side = learn.Side(side)
		out = append(out, s)
	}
	return out, rows.Err()
}
