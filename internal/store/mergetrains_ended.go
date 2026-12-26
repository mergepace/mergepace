package store

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// EndedMergeTrain is a train that ended: how long it ran, why it ended
// and how many pull requests it held. A train that ended "landed" merged
// every one of them (web.trainEnd, #5872).
type EndedMergeTrain struct {
	Number int
	Why    string
	Pulls  int
	// Numbers are its pull requests' numbers, for telling which of them
	// merged (Report's trains that merged nothing).
	Numbers []int
	Started time.Time
	Ended   time.Time
}

// MergeTrainLanded is the ended why of a train whose pull requests all
// merged.
const MergeTrainLanded = "landed"

// EndedMergeTrains is repo's trains that ended since since, newest first
// (the newest MaxEndedMergeTrains are kept), for Report's CI runs saved
// and the train's CI minutes.
func (db *DB) EndedMergeTrains(ctx context.Context, repo string, since time.Time) ([]EndedMergeTrain, error) {
	rows, err := db.pool.Query(ctx, `SELECT number, ended_why, pulls, started_at, ended_at FROM merge_trains
		WHERE repo = $1 AND ended_at IS NOT NULL AND ended_at >= $2 ORDER BY ended_at DESC, number DESC LIMIT $3`,
		strings.ToLower(repo), since.UTC(), MaxEndedMergeTrains)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []EndedMergeTrain
	for rows.Next() {
		var t EndedMergeTrain
		var pulls []byte
		if err := rows.Scan(&t.Number, &t.Why, &pulls, &t.Started, &t.Ended); err != nil {
			return nil, err
		}
		var ps []MergeTrainPull
		if err := json.Unmarshal(pulls, &ps); err != nil {
			return nil, err
		}
		t.Pulls = len(ps)
		for _, p := range ps {
			t.Numbers = append(t.Numbers, p.PR)
		}
		t.Started, t.Ended = t.Started.UTC(), t.Ended.UTC()
		out = append(out, t)
	}
	return out, rows.Err()
}

// MergeTrainMissingCheck is the ended why of a train on which required
// checks never ran (#418). While it is a repository's newest train, trains
// are paused there (MergeTrainPaused).
const MergeTrainMissingCheck = "missing_check"

// MergeTrainPause is why a repository's trains are paused: its newest
// train, Number, ended because Checks, required on BaseBranch, never ran on
// it. Base is the commit it was made from, moved along by
// MoveMergeTrainPause.
type MergeTrainPause struct {
	Number     int
	Checks     []string
	BaseBranch string
	Base       string
}

// EndMergeTrainMissing ends repo's train n at at because checks never ran
// on it, and so pauses its trains. Only while it is testing: ok is false
// otherwise (another copy lands or ended it), so one copy ends it. The
// checks are saved in blamed, as entries of no pull request: a running
// train's blamed is read back, an ended one's is read here only.
func (db *DB) EndMergeTrainMissing(ctx context.Context, repo string, n int, checks []string, at time.Time) (ok bool, err error) {
	blamed := make([]MergeTrainBlamed, 0, len(checks))
	for _, c := range checks {
		blamed = append(blamed, MergeTrainBlamed{Check: c})
	}
	saved, err := json.Marshal(blamed)
	if err != nil {
		return false, err
	}
	key := strings.ToLower(repo)
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `UPDATE merge_trains SET ended_at = $3, ended_why = $4, updated_at = $3, blamed = $5
		WHERE repo = $1 AND number = $2 AND ended_at IS NULL AND state = $6`,
		key, n, at.UTC(), MergeTrainMissingCheck, saved, MergeTrainTesting)
	if err != nil || tag.RowsAffected() != 1 {
		return false, err
	}
	if err := endTrainsAbove(ctx, tx, key, at); err != nil {
		return false, err
	}
	return true, tx.Commit(ctx)
}

// MergeTrainPaused is repo's pause; ok is false when its newest train
// didn't end for a missing check. A train that ended only because the train
// under it did (MergeTrainUnder) doesn't count: it is never newer news.
func (db *DB) MergeTrainPaused(ctx context.Context, repo string) (p MergeTrainPause, ok bool, err error) {
	var why string
	var saved []byte
	err = db.pool.QueryRow(ctx, `SELECT number, ended_why, blamed, base_branch, base FROM merge_trains
		WHERE repo = $1 AND ended_why <> $2 ORDER BY number DESC LIMIT 1`, strings.ToLower(repo), MergeTrainUnder).Scan(&p.Number, &why, &saved, &p.BaseBranch, &p.Base)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && why != MergeTrainMissingCheck) {
		return MergeTrainPause{}, false, nil
	}
	if err != nil {
		return MergeTrainPause{}, false, err
	}
	var blamed []MergeTrainBlamed
	if err := json.Unmarshal(saved, &blamed); err != nil {
		return MergeTrainPause{}, false, err
	}
	for _, b := range blamed {
		p.Checks = append(p.Checks, b.Check)
	}
	return p, true, nil
}

// MoveMergeTrainPause moves the base commit of repo's pause from before to
// after: a push that changed no CI file, so nothing new is known about
// which checks run. No pause, or one at another commit, stays as it is.
func (db *DB) MoveMergeTrainPause(ctx context.Context, repo, before, after string) error {
	_, err := db.pool.Exec(ctx, `UPDATE merge_trains SET base = $3
		WHERE repo = $1 AND base = $2 AND ended_why = $4 AND ended_at IS NOT NULL
		AND number = (SELECT MAX(number) FROM merge_trains WHERE repo = $1 AND ended_why <> $5)`,
		strings.ToLower(repo), before, after, MergeTrainMissingCheck, MergeTrainUnder)
	return err
}
