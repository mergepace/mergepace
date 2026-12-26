package store

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Merge train marks (#6452): what Mergepace knows of each pull request for
// its merge trains (internal/web/mergetrain_marks.go), saved so every
// server copy builds trains from the same ready pull requests, and a
// restart keeps them.

// trainMarksLock serializes edits of one repository's train marks, so two
// copies editing one mark never lose each other's change.
const trainMarksLock int32 = 0x746d726b // "tmrk"

const (
	// MaxTrainMarks is how many marks a repository keeps (the newest).
	MaxTrainMarks = 500
	// TrainMarkKeepFor is how long a mark nobody touched is kept.
	TrainMarkKeepFor = 30 * 24 * time.Hour
)

// TrainMark is one pull request's mark, on one head.
type TrainMark struct {
	PR   int
	Head string
	// Held is the fresh-base hold's title on Head; "" when none.
	Held string
	// Ready is when it joined on Head; zero when it hasn't. It says the
	// last check is fresh, so a train takes it only for 30 minutes.
	Ready time.Time
	// First is when it was first ready, its waiting time in the merge
	// line: kept across heads, a train that ends and a restart; zero when
	// it hasn't been ready, or its waiting time started again (changes
	// asked, its own tests failed).
	First time.Time
	// Left: a train left it out, or failed with it, on Head.
	Left bool
	// Updated is when the mark was last saved.
	Updated time.Time
}

// TrainMarkEdit is what an edit of a mark does.
type TrainMarkEdit int

const (
	// TrainMarkSame changes nothing.
	TrainMarkSame TrainMarkEdit = iota
	// TrainMarkSave saves the mark the edit returned.
	TrainMarkSave
	// TrainMarkDrop drops the mark.
	TrainMarkDrop
)

// EditTrainMark reads pull request pr's mark in repo (found false when it
// has none), hands it to edit and does what edit answers, at at, in one
// transaction under the repository's lock. It returns the mark as it is
// afterwards (zero and false when there is none).
func (db *DB) EditTrainMark(ctx context.Context, repo string, pr int, at time.Time, edit func(cur TrainMark, found bool) (TrainMark, TrainMarkEdit)) (TrainMark, bool, error) {
	if repo == "" || pr <= 0 {
		return TrainMark{}, false, errors.New("store: a train mark needs a repository and a pull request")
	}
	key := strings.ToLower(repo)
	var out TrainMark
	kept := false
	err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1, $2)`, trainMarksLock, repoLockKey(key)); err != nil {
			return err
		}
		cur, found, err := trainMarkRow(tx.QueryRow(ctx, `SELECT pr, head, held, ready_at, first_at, left_out, updated_at FROM train_marks
			WHERE repo = $1 AND pr = $2`, key, pr))
		if err != nil {
			return err
		}
		next, what := edit(cur, found)
		switch what {
		case TrainMarkDrop:
			out, kept = TrainMark{}, false
			if !found {
				return nil
			}
			_, err := tx.Exec(ctx, `DELETE FROM train_marks WHERE repo = $1 AND pr = $2`, key, pr)
			return err
		case TrainMarkSave:
		default:
			out, kept = cur, found
			return nil
		}
		if next.Head == "" {
			return errors.New("store: a train mark needs a head")
		}
		next.PR, next.Updated = pr, at.UTC()
		ready, first := utcOrNull(&next.Ready), utcOrNull(&next.First)
		if _, err := tx.Exec(ctx, `INSERT INTO train_marks (repo, pr, head, held, ready_at, first_at, left_out, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
			ON CONFLICT (repo, pr) DO UPDATE SET head = EXCLUDED.head, held = EXCLUDED.held,
				ready_at = EXCLUDED.ready_at, first_at = EXCLUDED.first_at, left_out = EXCLUDED.left_out, updated_at = EXCLUDED.updated_at`,
			key, pr, next.Head, next.Held, ready, first, next.Left, next.Updated); err != nil {
			return err
		}
		// Bounded: marks nobody touched for TrainMarkKeepFor go, and only
		// the newest MaxTrainMarks stay.
		if _, err := tx.Exec(ctx, `DELETE FROM train_marks WHERE repo = $1 AND (updated_at < $2 OR pr IN (
			SELECT pr FROM train_marks WHERE repo = $1 ORDER BY updated_at DESC, pr DESC OFFSET $3))`,
			key, at.Add(-TrainMarkKeepFor).UTC(), MaxTrainMarks); err != nil {
			return err
		}
		out, kept = next, true
		return nil
	})
	if err != nil {
		return TrainMark{}, false, err
	}
	return out, kept, nil
}

// TrainMarkOf is pull request pr's mark in repo; found is false when it
// has none.
func (db *DB) TrainMarkOf(ctx context.Context, repo string, pr int) (TrainMark, bool, error) {
	return trainMarkRow(db.pool.QueryRow(ctx, `SELECT pr, head, held, ready_at, first_at, left_out, updated_at FROM train_marks
		WHERE repo = $1 AND pr = $2`, strings.ToLower(repo), pr))
}

// ReadyTrainMarks is repo's marks that joined at readySince or later and
// weren't left out, oldest first (at most MaxTrainMarks).
func (db *DB) ReadyTrainMarks(ctx context.Context, repo string, readySince time.Time) ([]TrainMark, error) {
	rows, err := db.pool.Query(ctx, `SELECT pr, head, held, ready_at, first_at, left_out, updated_at FROM train_marks
		WHERE repo = $1 AND ready_at >= $2 AND NOT left_out ORDER BY ready_at, pr LIMIT $3`,
		strings.ToLower(repo), readySince.UTC(), MaxTrainMarks)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TrainMark
	for rows.Next() {
		m, _, err := trainMarkRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// DropTrainMarks forgets the marks of repo's pull requests prs (merged).
func (db *DB) DropTrainMarks(ctx context.Context, repo string, prs []int) error {
	return db.dropRepoPRs(ctx, "train_marks", repo, prs)
}

// dropRepoPRs deletes table's rows of repo's pull requests prs. table is
// always a constant of this package, never outside text.
func (db *DB) dropRepoPRs(ctx context.Context, table, repo string, prs []int) error {
	if len(prs) == 0 {
		return nil
	}
	ids := make([]int32, len(prs))
	for i, pr := range prs {
		ids[i] = int32(pr)
	}
	_, err := db.pool.Exec(ctx, "DELETE FROM "+table+" WHERE repo = $1 AND pr = ANY($2)", strings.ToLower(repo), ids)
	return err
}

// utcOrNull is *t in UTC (t becomes it too) for a column that may be null:
// nil when t is zero.
func utcOrNull(t *time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	u := t.UTC()
	*t = u
	return &u
}

// trainMarkRow scans one mark; found is false for no row.
func trainMarkRow(row pgx.Row) (TrainMark, bool, error) {
	var m TrainMark
	var ready, first *time.Time
	err := row.Scan(&m.PR, &m.Head, &m.Held, &ready, &first, &m.Left, &m.Updated)
	if errors.Is(err, pgx.ErrNoRows) {
		return TrainMark{}, false, nil
	}
	if err != nil {
		return TrainMark{}, false, err
	}
	if ready != nil {
		m.Ready = ready.UTC()
	}
	if first != nil {
		m.First = first.UTC()
	}
	m.Updated = m.Updated.UTC()
	return m, true, nil
}
