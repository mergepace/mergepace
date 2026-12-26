package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Mergepace's own merge trains (#5870): one running train per repository at
// most on the base branch, saved with its pull requests' exact heads, so a
// restart or another server copy lands or ends it without building it
// again. Each running train may have one running train on top of it (#1170:
// MergeTrain.On), built on its head; such a train ends whenever the train
// under it ends without landing in full (MergeTrainUnder), and takes its
// place when it lands in full.

// The states of a running train.
const (
	// MergeTrainBuilding: a copy took the train's number and is making its
	// branch.
	MergeTrainBuilding = "building"
	// MergeTrainTesting: the branch is made; CI runs on its head.
	MergeTrainTesting = "testing"
	// MergeTrainLanding: CI passed and a copy is merging its pull
	// requests.
	MergeTrainLanding = "landing"
)

// MergeTrainUnder is the ended why of a train built on another (On) that
// ended because the train under it ended without landing in full.
const MergeTrainUnder = "under"

// MaxEndedMergeTrains is how many ended trains a repository keeps (for
// their numbers: a new train never reuses a recent one's branch name).
const MaxEndedMergeTrains = 50

// ErrMergeTrainEnded: the train isn't running any more (ended, or another
// copy ended it as stale), so it can't be saved or moved on.
var ErrMergeTrainEnded = errors.New("store: that merge train has ended")

// ErrMergeTrainMoved: the train still runs, but not in the state or with
// the halves still to test that a guarded save (MergeTrain.If) was based
// on: another copy changed it first, so read it again and decide again.
var ErrMergeTrainMoved = errors.New("store: that merge train changed since it was read")

// MergeTrainIf guards a save (SaveMergeTrain, NextMergeTrain): it applies
// only while the running train is still in State with exactly Halves still
// to test, as this copy read it. So a copy working from its own read never
// writes back halves another copy has changed since (#5981: a pull request
// that left a split would be built at its old head).
type MergeTrainIf struct {
	State  string
	Halves [][]MergeTrainPull
}

// halvesJSON is halves as saved: "[]" for none.
func halvesJSON(halves [][]MergeTrainPull) ([]byte, error) {
	if len(halves) == 0 {
		return []byte("[]"), nil
	}
	return json.Marshal(halves)
}

// MergeTrainPull is a pull request in a train: its exact head and the
// train branch's head right after it merged in.
type MergeTrainPull struct {
	PR    int    `json:"pr"`
	Head  string `json:"head"`
	After string `json:"after"`
}

// MergeTrainBlamed is a pull request that failed alone in a split, at its
// exact head, with the check that failed.
type MergeTrainBlamed struct {
	PR    int    `json:"pr"`
	Head  string `json:"head"`
	Check string `json:"check"`
}

// MergeTrain is a running train.
type MergeTrain struct {
	Number     int
	State      string
	Branch     string
	BaseBranch string
	Base, Head string
	Pulls      []MergeTrainPull
	Started    time.Time
	Updated    time.Time
	// On is the running train this one is built on (#1170): its Base is
	// that train's Head, and it lands only after that one landed in full.
	// 0 for a train built on the base branch's head. Set when the train
	// starts (StartMergeTrainOn) and when the train under it lands
	// (EndMergeTrain): never saved by SaveMergeTrain.
	On int

	// A red train's split (#5871): the halves still to test after this
	// train, in order; the check that failed when this train's one pull
	// request was tested alone before ("" when this run isn't a retry),
	// with the base head and pull request head that first run tested
	// (RetryBase, RetryHead: "" when not saved); the pull requests blamed
	// so far; and the red train the split began with (0 when this train
	// isn't a half).
	Halves               [][]MergeTrainPull
	RetryCheck           string
	RetryBase, RetryHead string
	Blamed               []MergeTrainBlamed
	SplitOf              int
	// SplitStarted is when train SplitOf started, read with the running
	// train and never saved; zero when SplitOf is 0 or that train isn't
	// kept any more.
	SplitStarted time.Time
	// RanAgain: this train's failed jobs were run again once, on the same
	// commit (#1169); a second failure goes on to the split. A train that
	// NextMergeTrain starts never has it.
	RanAgain bool

	// If, when set, guards the save: it applies only while the saved
	// train is still as If says (ErrMergeTrainMoved otherwise). Never
	// saved, and never set on a train read.
	If *MergeTrainIf
}

// splitJSON is t's halves and blamed pull requests as saved: "[]" for none.
func (t MergeTrain) splitJSON() (pulls, halves, blamed []byte, err error) {
	enc := func(v any, empty bool) ([]byte, error) {
		if empty {
			return []byte("[]"), nil
		}
		return json.Marshal(v)
	}
	if pulls, err = enc(t.Pulls, len(t.Pulls) == 0); err != nil {
		return nil, nil, nil, err
	}
	if halves, err = halvesJSON(t.Halves); err != nil {
		return nil, nil, nil, err
	}
	if blamed, err = enc(t.Blamed, len(t.Blamed) == 0); err != nil {
		return nil, nil, nil, err
	}
	return pulls, halves, blamed, nil
}

// StartMergeTrain takes the next train number for repo, at at, when no
// train is running there: ok is false when one is. A running train not
// saved since staleBefore (a copy that stopped while building or landing,
// or CI that never reported) is ended first, as "stale". Ended trains past
// the newest MaxEndedMergeTrains are dropped.
func (db *DB) StartMergeTrain(ctx context.Context, repo string, at, staleBefore time.Time) (n int, ok bool, err error) {
	if repo == "" {
		return 0, false, errors.New("store: a merge train needs its repository")
	}
	key := strings.ToLower(repo)
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return 0, false, err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `UPDATE merge_trains SET ended_at = $2, ended_why = 'stale'
		WHERE repo = $1 AND ended_at IS NULL AND updated_at < $3`, key, at.UTC(), staleBefore.UTC()); err != nil {
		return 0, false, err
	}
	if err := endTrainsAbove(ctx, tx, key, at); err != nil {
		return 0, false, err
	}
	err = tx.QueryRow(ctx, `INSERT INTO merge_trains (repo, number, state, started_at, updated_at)
		SELECT $1, COALESCE(MAX(number), 0) + 1, $2, $3, $3 FROM merge_trains WHERE repo = $1
		ON CONFLICT DO NOTHING RETURNING number`, key, MergeTrainBuilding, at.UTC()).Scan(&n)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, tx.Commit(ctx) // one is running: the stale ends stay
	}
	if err != nil {
		return 0, false, err
	}
	if err := dropOldTrains(ctx, tx, key); err != nil {
		return 0, false, err
	}
	return n, true, tx.Commit(ctx)
}

// dropOldTrains drops repo's (repo's key) ended trains past the newest
// MaxEndedMergeTrains.
func dropOldTrains(ctx context.Context, q pgx.Tx, key string) error {
	_, err := q.Exec(ctx, `DELETE FROM merge_trains WHERE repo = $1 AND ended_at IS NOT NULL AND number IN (
		SELECT number FROM merge_trains WHERE repo = $1 AND ended_at IS NOT NULL ORDER BY number DESC OFFSET $2)`,
		key, MaxEndedMergeTrains)
	return err
}

// endTrainsAbove ends, at at, every running train of repo (repo's key)
// built on a train that isn't running any more, and those built on them,
// with why MergeTrainUnder (#1170): what they test can't merge now. Every
// end calls it in its own transaction, so no train is left on top of one
// that ended.
func endTrainsAbove(ctx context.Context, q pgx.Tx, key string, at time.Time) error {
	_, err := q.Exec(ctx, `WITH RECURSIVE above(number) AS (
			SELECT t.number FROM merge_trains t WHERE t.repo = $1 AND t.ended_at IS NULL AND t.on_train > 0
				AND NOT EXISTS (SELECT 1 FROM merge_trains u WHERE u.repo = $1 AND u.number = t.on_train AND u.ended_at IS NULL)
			UNION
			SELECT t.number FROM merge_trains t JOIN above a ON t.on_train = a.number WHERE t.repo = $1 AND t.ended_at IS NULL)
		UPDATE merge_trains SET ended_at = $2, ended_why = $3, updated_at = $2
		WHERE repo = $1 AND ended_at IS NULL AND number IN (SELECT number FROM above)`, key, at.UTC(), MergeTrainUnder)
	return err
}

// StartMergeTrainOn takes the next train number for repo, at at, for a
// train built on running train on (#1170): ok is false when on isn't
// running, or a train runs on it already. Ended trains past the newest
// MaxEndedMergeTrains are dropped.
func (db *DB) StartMergeTrainOn(ctx context.Context, repo string, on int, at time.Time) (n int, ok bool, err error) {
	if repo == "" || on <= 0 {
		return 0, false, errors.New("store: a merge train on another needs its repository and that train's number")
	}
	key := strings.ToLower(repo)
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return 0, false, err
	}
	defer tx.Rollback(ctx)
	// HAVING, not WHERE: the maximum of no rows is still a row.
	err = tx.QueryRow(ctx, `INSERT INTO merge_trains (repo, number, state, started_at, updated_at, on_train)
		SELECT $1, COALESCE(MAX(number), 0) + 1, $3, $4, $4, $2 FROM merge_trains WHERE repo = $1
		HAVING EXISTS (SELECT 1 FROM merge_trains WHERE repo = $1 AND number = $2 AND ended_at IS NULL)
		ON CONFLICT DO NOTHING RETURNING number`, key, on, MergeTrainBuilding, at.UTC()).Scan(&n)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	if err := dropOldTrains(ctx, tx, key); err != nil {
		return 0, false, err
	}
	return n, true, tx.Commit(ctx)
}

// SaveMergeTrain saves running train t of repo (its number taken with
// StartMergeTrain) at at, with its state, branch, commits and pull
// requests: ErrMergeTrainEnded when it isn't running any more, and, when
// t.If guards the save, ErrMergeTrainMoved when it runs but isn't as
// t.If says.
func (db *DB) SaveMergeTrain(ctx context.Context, repo string, t MergeTrain, at time.Time) error {
	pulls, halves, blamed, err := t.splitJSON()
	if err != nil {
		return err
	}
	key := strings.ToLower(repo)
	q, args, err := guardTrain(`UPDATE merge_trains SET state = $3, branch = $4, base_branch = $5, base = $6, head = $7, pulls = $8, updated_at = $9,
		halves = $10, retry_check = $11, blamed = $12, split_of = $13, retry_base = $14, retry_head = $15,
		ran_again = $16
		WHERE repo = $1 AND number = $2 AND ended_at IS NULL`, t.If,
		key, t.Number, t.State, t.Branch, t.BaseBranch, t.Base, t.Head, pulls, at.UTC(),
		halves, t.RetryCheck, blamed, t.SplitOf, t.RetryBase, t.RetryHead, t.RanAgain)
	if err != nil {
		return err
	}
	tag, err := db.pool.Exec(ctx, q, args...)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return trainNotSaved(ctx, db.pool, key, t.Number, t.If)
	}
	return nil
}

// guardTrain is update q with args, guarded by g when it is set: q's WHERE
// then also asks for g's state and halves (the next two arguments).
func guardTrain(q string, g *MergeTrainIf, args ...any) (string, []any, error) {
	if g == nil {
		return q, args, nil
	}
	halves, err := halvesJSON(g.Halves)
	if err != nil {
		return "", nil, err
	}
	n := len(args)
	q += fmt.Sprintf(" AND state = $%d AND halves = $%d::jsonb", n+1, n+2)
	return q, append(args, g.State, halves), nil
}

// trainNotSaved is why a save of train n of repo (repo's key) changed
// nothing: ErrMergeTrainMoved when g guarded it and the train still runs,
// else ErrMergeTrainEnded.
func trainNotSaved(ctx context.Context, q querier, key string, n int, g *MergeTrainIf) error {
	if g == nil {
		return ErrMergeTrainEnded
	}
	var runs bool
	if err := q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM merge_trains WHERE repo = $1 AND number = $2 AND ended_at IS NULL)`,
		key, n).Scan(&runs); err != nil {
		return err
	}
	if runs {
		return ErrMergeTrainMoved
	}
	return ErrMergeTrainEnded
}

// mergeTrainColumns are the columns scanTrain reads, of merge_trains t.
const mergeTrainColumns = `number, state, branch, base_branch, base, head, pulls, started_at, updated_at,
		halves, retry_check, blamed, split_of, retry_base, retry_head, ran_again, on_train,
		(SELECT f.started_at FROM merge_trains f WHERE f.repo = t.repo AND f.number = t.split_of)`

// scanTrain reads a running train's mergeTrainColumns from row.
func scanTrain(row pgx.Row) (MergeTrain, error) {
	var t MergeTrain
	var pulls, halves, blamed []byte
	var splitStarted *time.Time
	if err := row.Scan(&t.Number, &t.State, &t.Branch, &t.BaseBranch, &t.Base, &t.Head, &pulls, &t.Started, &t.Updated,
		&halves, &t.RetryCheck, &blamed, &t.SplitOf, &t.RetryBase, &t.RetryHead, &t.RanAgain, &t.On, &splitStarted); err != nil {
		return MergeTrain{}, err
	}
	if err := json.Unmarshal(pulls, &t.Pulls); err != nil {
		return MergeTrain{}, err
	}
	if err := json.Unmarshal(halves, &t.Halves); err != nil {
		return MergeTrain{}, err
	}
	if err := json.Unmarshal(blamed, &t.Blamed); err != nil {
		return MergeTrain{}, err
	}
	t.Started, t.Updated = t.Started.UTC(), t.Updated.UTC()
	if splitStarted != nil {
		t.SplitStarted = splitStarted.UTC()
	}
	return t, nil
}

// MergeTrainRunning is repo's running train on the base branch (On 0), if
// one is, with when the first train of its split started (SplitStarted)
// when it is a part of one. The trains on top of it: MergeTrainsOn.
func (db *DB) MergeTrainRunning(ctx context.Context, repo string) (MergeTrain, bool, error) {
	t, err := scanTrain(db.pool.QueryRow(ctx, `SELECT `+mergeTrainColumns+`
		FROM merge_trains t WHERE repo = $1 AND ended_at IS NULL AND on_train = 0`, strings.ToLower(repo)))
	if errors.Is(err, pgx.ErrNoRows) {
		return MergeTrain{}, false, nil
	}
	if err != nil {
		return MergeTrain{}, false, err
	}
	return t, true, nil
}

// MergeTrainsOn is repo's running trains built on train n (#1170), the one
// on n first, then the one on that, and so on: none when nothing runs on n.
func (db *DB) MergeTrainsOn(ctx context.Context, repo string, n int) ([]MergeTrain, error) {
	rows, err := db.pool.Query(ctx, `SELECT `+mergeTrainColumns+`
		FROM merge_trains t WHERE repo = $1 AND ended_at IS NULL AND on_train > 0`, strings.ToLower(repo))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	on := map[int]MergeTrain{}
	for rows.Next() {
		t, err := scanTrain(rows)
		if err != nil {
			return nil, err
		}
		on[t.On] = t
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var out []MergeTrain
	for t, ok := on[n]; ok && len(out) < len(on); t, ok = on[t.Number] {
		out = append(out, t)
	}
	return out, nil
}

// MergeTrainsEndedOn is repo's trains built on train n that ended with it
// (MergeTrainUnder), and those on them, the one on n first: for stopping
// their CI once train n ended.
func (db *DB) MergeTrainsEndedOn(ctx context.Context, repo string, n int) ([]MergeTrain, error) {
	rows, err := db.pool.Query(ctx, `WITH RECURSIVE above(n, depth) AS (
			SELECT number, 1 FROM merge_trains WHERE repo = $1 AND on_train = $2 AND ended_why = $3
			UNION
			SELECT u.number, a.depth + 1 FROM merge_trains u JOIN above a ON u.on_train = a.n
				WHERE u.repo = $1 AND u.ended_why = $3 AND a.depth < $4)
		SELECT `+mergeTrainColumns+` FROM merge_trains t JOIN above a ON t.number = a.n
		WHERE t.repo = $1 ORDER BY a.depth`, strings.ToLower(repo), n, MergeTrainUnder, MaxEndedMergeTrains)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MergeTrain
	for rows.Next() {
		t, err := scanTrain(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// NextMergeTrain ends repo's running train n at at, with why, and in the
// same transaction starts the next train of its split, numbered after the
// newest: in state building, on next's base branch, with next's halves
// still to test (the first is built next), retry check (with the commits
// the first run tested: RetryBase, RetryHead), blamed pull
// requests and first train. So a restart or another server copy never
// loses the halves between two trains: it finds them saved with the next
// one. ErrMergeTrainEnded when train n isn't running any more (another copy
// ended or moved it on first); with next.If set, train n ends only while it
// is as next.If says (ErrMergeTrainMoved otherwise: nothing changes).
func (db *DB) NextMergeTrain(ctx context.Context, repo string, n int, why string, next MergeTrain, at time.Time) (int, error) {
	if repo == "" {
		return 0, errors.New("store: a merge train needs its repository")
	}
	next.Pulls = nil
	_, halves, blamed, err := next.splitJSON()
	if err != nil {
		return 0, err
	}
	key := strings.ToLower(repo)
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	q, args, err := guardTrain(`UPDATE merge_trains SET ended_at = $3, ended_why = $4, updated_at = $3
		WHERE repo = $1 AND number = $2 AND ended_at IS NULL`, next.If, key, n, at.UTC(), why)
	if err != nil {
		return 0, err
	}
	tag, err := tx.Exec(ctx, q, args...)
	if err != nil {
		return 0, err
	}
	if tag.RowsAffected() == 0 {
		return 0, trainNotSaved(ctx, tx, key, n, next.If)
	}
	if err := endTrainsAbove(ctx, tx, key, at); err != nil {
		return 0, err
	}
	var m int
	if err := tx.QueryRow(ctx, `INSERT INTO merge_trains (repo, number, state, base_branch, started_at, updated_at, halves, retry_check, blamed, split_of, retry_base, retry_head)
		SELECT $1, COALESCE(MAX(number), 0) + 1, $2, $3, $4, $4, $5, $6, $7, $8, $9, $10 FROM merge_trains WHERE repo = $1
		RETURNING number`, key, MergeTrainBuilding, next.BaseBranch, at.UTC(), halves, next.RetryCheck, blamed, next.SplitOf,
		next.RetryBase, next.RetryHead).Scan(&m); err != nil {
		return 0, err
	}
	if err := dropOldTrains(ctx, tx, key); err != nil {
		return 0, err
	}
	return m, tx.Commit(ctx)
}

// MoveMergeTrain moves repo's running train n from state from to state to,
// at at, only if it is still in from: ok is false otherwise (another copy
// moved it first), so only one copy lands a train.
func (db *DB) MoveMergeTrain(ctx context.Context, repo string, n int, from, to string, at time.Time) (ok bool, err error) {
	tag, err := db.pool.Exec(ctx, `UPDATE merge_trains SET state = $4, updated_at = $5
		WHERE repo = $1 AND number = $2 AND state = $3 AND ended_at IS NULL`,
		strings.ToLower(repo), n, from, to, at.UTC())
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// EndMergeTrain ends repo's train n at at, with why (a short word, e.g.
// "landed"); a train already ended stays as it was. In the same
// transaction (#1170), a train that landed in full (MergeTrainLanded) hands
// its place to the train built on it, which now waits on what n was built
// on (the base branch for the first), and any other end ends the trains
// built on n (MergeTrainUnder).
func (db *DB) EndMergeTrain(ctx context.Context, repo string, n int, why string, at time.Time) error {
	key := strings.ToLower(repo)
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var on int
	err = tx.QueryRow(ctx, `UPDATE merge_trains SET ended_at = $3, ended_why = $4, updated_at = $3
		WHERE repo = $1 AND number = $2 AND ended_at IS NULL RETURNING on_train`, key, n, at.UTC(), why).Scan(&on)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil // ended already: as it was
	}
	if err != nil {
		return err
	}
	if why == MergeTrainLanded {
		if _, err := tx.Exec(ctx, `UPDATE merge_trains SET on_train = $3, updated_at = $4
			WHERE repo = $1 AND on_train = $2 AND ended_at IS NULL`, key, n, on, at.UTC()); err != nil {
			return err
		}
	}
	if err := endTrainsAbove(ctx, tx, key, at); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// MergeTrainFailed says whether one of repo's recent trains (the ones kept:
// MaxEndedMergeTrains) ended red while holding pull request pr at exactly
// head: such a pull request merges on its own, and doesn't join another
// train on that head.
func (db *DB) MergeTrainFailed(ctx context.Context, repo string, pr int, head string) (bool, error) {
	// Only pr and head must match: the train's head after it doesn't count.
	want, err := json.Marshal([]map[string]any{{"pr": pr, "head": head}})
	if err != nil {
		return false, err
	}
	var found bool
	err = db.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM merge_trains WHERE repo = $1 AND ended_why = 'red' AND pulls @> $2::jsonb)`,
		strings.ToLower(repo), want).Scan(&found)
	return found, err
}

// MaxMergeTrainLeft is how many left-out pull requests a repository keeps
// (MergeTrainLeft): the newest.
const MaxMergeTrainLeft = 200

// MergeTrainLeft is a pull request a train left out (#5975) at its exact
// head: it failed alone (Check names the failing check) or conflicts with
// the train (Check is ""). Why is Mergepace's own words for the reason, as
// the builder's start text says it.
type MergeTrainLeft struct {
	PR    int
	Head  string
	Check string
	Why   string
	At    time.Time
}

// SaveMergeTrainLeft saves that a train left out l.PR of repo at l.Head
// (replacing an older leaving of the same pull request), drops repo's
// leavings from before staleBefore, and keeps its newest
// MaxMergeTrainLeft.
func (db *DB) SaveMergeTrainLeft(ctx context.Context, repo string, l MergeTrainLeft, staleBefore time.Time) error {
	if repo == "" || l.PR <= 0 || l.Head == "" {
		return errors.New("store: a pull request left out of a merge train needs its repository, number and head")
	}
	key := strings.ToLower(repo)
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `DELETE FROM merge_train_left WHERE repo = $1 AND left_at < $2`, key, staleBefore.UTC()); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO merge_train_left (repo, pr, head, check_name, why, left_at) VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (repo, pr) DO UPDATE SET head = EXCLUDED.head, check_name = EXCLUDED.check_name, why = EXCLUDED.why, left_at = EXCLUDED.left_at`,
		key, l.PR, l.Head, l.Check, l.Why, l.At.UTC()); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM merge_train_left WHERE repo = $1 AND pr IN (
		SELECT pr FROM merge_train_left WHERE repo = $1 ORDER BY left_at DESC, pr DESC OFFSET $2)`, key, MaxMergeTrainLeft); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// MergeTrainLeftOut is repo's pull requests trains left out since since,
// newest first (at most MaxMergeTrainLeft).
func (db *DB) MergeTrainLeftOut(ctx context.Context, repo string, since time.Time) ([]MergeTrainLeft, error) {
	rows, err := db.pool.Query(ctx, `SELECT pr, head, check_name, why, left_at FROM merge_train_left
		WHERE repo = $1 AND left_at >= $2 ORDER BY left_at DESC, pr DESC LIMIT $3`, strings.ToLower(repo), since.UTC(), MaxMergeTrainLeft)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MergeTrainLeft
	for rows.Next() {
		var l MergeTrainLeft
		if err := rows.Scan(&l.PR, &l.Head, &l.Check, &l.Why, &l.At); err != nil {
			return nil, err
		}
		l.At = l.At.UTC()
		out = append(out, l)
	}
	return out, rows.Err()
}
