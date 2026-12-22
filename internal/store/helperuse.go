package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/helperuse"
)

// The other uses of the helper (docs/design/recovery/README.md, "Other
// uses of the helper"; #274; migration 0196_helper_uses.sql): the
// suggestions the helper gives, waiting for a person, and each weekly
// use's last run per repository, in one table (helper_uses).

// helperRun is the state of a weekly run's row.
const helperRun = "run"

// Limits of what helper_uses keeps.
const (
	// helperChangeMax is the most bytes of one suggestion's change kept.
	helperChangeMax = 64 << 10
	// helperCleanMax is the most old decided rows one save deletes.
	helperCleanMax = 500
)

var helperUsesStage = orgDeleteStage{table: "helper_uses", key: "repo"}

func init() { orgDeleteStages = append(orgDeleteStages, helperUsesStage) }

// ErrHelperChangeTooLong: a suggestion's change is over 64 KiB.
var ErrHelperChangeTooLong = errors.New("this suggestion is too long to keep")

const helperCols = `id, repo, use, state, made, change, decided_by, decided`

func scanHelperSuggestion(row pgx.Row) (helperuse.Suggestion, error) {
	var s helperuse.Suggestion
	var use, state string
	var change []byte
	var decided *time.Time
	if err := row.Scan(&s.ID, &s.Repo, &use, &state, &s.Made, &change, &s.DecidedBy, &decided); err != nil {
		return helperuse.Suggestion{}, err
	}
	s.Use, s.State = helperuse.Use(use), helperuse.State(state)
	if decided != nil {
		s.DecidedAt = *decided
	}
	if err := json.Unmarshal(change, &s.Change); err != nil {
		return helperuse.Suggestion{}, fmt.Errorf("store: suggestion %d can't be read: %w", s.ID, err)
	}
	return s, nil
}

// SaveHelperSuggestion keeps s as a new suggestion for s.Repo and s.Use,
// always waiting for a person whatever s.State says (Mergepace never
// applies one itself). In the same transaction it drops the oldest waiting
// suggestions of that repository and use past Use.MaxWaiting, and
// deletes up to helperCleanMax applied or skipped rows older than
// helperuse.KeepDecided, so the table stays bounded.
func (db *DB) SaveHelperSuggestion(ctx context.Context, s helperuse.Suggestion, now time.Time) (helperuse.Suggestion, error) {
	s.Repo = strings.ToLower(strings.TrimSpace(s.Repo))
	if s.Repo == "" || !helperuse.Known(s.Use) {
		return helperuse.Suggestion{}, errors.New("store: a suggestion needs its repository and a known use")
	}
	change, err := json.Marshal(s.Change)
	if err != nil {
		return helperuse.Suggestion{}, err
	}
	if len(change) > helperChangeMax {
		return helperuse.Suggestion{}, ErrHelperChangeTooLong
	}
	now = now.UTC()
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return helperuse.Suggestion{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	saved, err := scanHelperSuggestion(tx.QueryRow(ctx, `INSERT INTO helper_uses (repo, use, state, made, change)
		VALUES ($1, $2, $3, $4, $5) RETURNING `+helperCols, s.Repo, string(s.Use), string(helperuse.StateWaiting), now, string(change)))
	if err != nil {
		return helperuse.Suggestion{}, err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM helper_uses WHERE id IN (SELECT id FROM helper_uses
		WHERE repo = $1 AND use = $2 AND state = $3 ORDER BY made DESC, id DESC OFFSET $4)`,
		s.Repo, string(s.Use), string(helperuse.StateWaiting), s.Use.MaxWaiting()); err != nil {
		return helperuse.Suggestion{}, err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM helper_uses WHERE id IN (SELECT id FROM helper_uses
		WHERE decided IS NOT NULL AND decided < $1 LIMIT $2)`, now.Add(-helperuse.KeepDecided), helperCleanMax); err != nil {
		return helperuse.Suggestion{}, err
	}
	return saved, tx.Commit(ctx)
}

// HelperSuggestions lists repo's suggestions for use in state, newest
// first, at most limit (1 to helperuse.MaxWaitingEach).
func (db *DB) HelperSuggestions(ctx context.Context, repo string, use helperuse.Use, state helperuse.State, limit int) ([]helperuse.Suggestion, error) {
	limit = min(max(limit, 1), helperuse.MaxWaitingEach)
	rows, err := db.pool.Query(ctx, `SELECT `+helperCols+` FROM helper_uses
		WHERE repo = $1 AND use = $2 AND state = $3 ORDER BY made DESC, id DESC LIMIT $4`,
		strings.ToLower(strings.TrimSpace(repo)), string(use), string(state), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []helperuse.Suggestion
	for rows.Next() {
		s, err := scanHelperSuggestion(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// DecideHelperSuggestion moves repo's waiting suggestion id to applied or
// skipped, by the person by. Only a person decides (helperuse.Person:
// helperuse.ErrNotAPerson otherwise), and only once: a suggestion that
// isn't waiting, or isn't repo's, is helperuse.ErrDecided.
func (db *DB) DecideHelperSuggestion(ctx context.Context, repo string, id int64, state helperuse.State, by string, now time.Time) (helperuse.Suggestion, error) {
	if state != helperuse.StateApplied && state != helperuse.StateSkipped {
		return helperuse.Suggestion{}, errors.New("store: a suggestion can only be applied or skipped")
	}
	by = strings.TrimSpace(by)
	if !helperuse.Person(by) {
		return helperuse.Suggestion{}, helperuse.ErrNotAPerson
	}
	s, err := scanHelperSuggestion(db.pool.QueryRow(ctx, `UPDATE helper_uses SET state = $3, decided_by = $4, decided = $5
		WHERE repo = $1 AND id = $2 AND state = 'waiting' RETURNING `+helperCols,
		strings.ToLower(strings.TrimSpace(repo)), id, string(state), by, now.UTC()))
	if errors.Is(err, pgx.ErrNoRows) {
		return helperuse.Suggestion{}, helperuse.ErrDecided
	}
	return s, err
}

// LastHelperRun is when use last ran for repo (found false: never).
func (db *DB) LastHelperRun(ctx context.Context, repo string, use helperuse.Use) (at time.Time, found bool, err error) {
	err = db.pool.QueryRow(ctx, `SELECT made FROM helper_uses WHERE repo = $1 AND use = $2 AND state = $3`,
		strings.ToLower(strings.TrimSpace(repo)), string(use), helperRun).Scan(&at)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, false, nil
	}
	return at, err == nil, err
}

// MarkHelperRun saves that use ran for repo at at. A later time replaces
// an earlier one; an earlier one (a copy that ran late) changes nothing,
// so the next run is never brought sooner.
func (db *DB) MarkHelperRun(ctx context.Context, repo string, use helperuse.Use, at time.Time) error {
	repo = strings.ToLower(strings.TrimSpace(repo))
	if repo == "" || !helperuse.Known(use) {
		return errors.New("store: a run needs its repository and a known use")
	}
	_, err := db.pool.Exec(ctx, `INSERT INTO helper_uses (repo, use, state, made) VALUES ($1, $2, $3, $4)
		ON CONFLICT (repo, use) WHERE state = 'run' DO UPDATE SET made = greatest(helper_uses.made, EXCLUDED.made)`,
		repo, string(use), helperRun, at.UTC())
	return err
}
