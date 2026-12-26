package store

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/alreadydone"
)

// SaveDoneClaim keeps c, a builder's claim that its task is already done
// (#64; Repo, Task, At and State are needed). A later claim on the same
// task replaces the earlier one, its verdict included. In the same write
// it deletes repo's claims made more than alreadydone.Keep before c.At
// and, past alreadydone.MostKept, the oldest.
func (db *DB) SaveDoneClaim(ctx context.Context, c alreadydone.Claim) error {
	if c.Repo == "" || c.Task == "" || c.At.IsZero() || c.State == "" {
		return errors.New("store: an already-done claim needs a repository, a task, a time and a state")
	}
	repo, task := strings.ToLower(c.Repo), strings.ToLower(c.Task)
	proof := c.Proof
	if proof == nil {
		proof = []string{}
	}
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `INSERT INTO already_done (repo, task, agent, start_id, why, proof, claimed_at, state)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		ON CONFLICT (repo, task) DO UPDATE SET agent = EXCLUDED.agent, start_id = EXCLUDED.start_id,
			why = EXCLUDED.why, proof = EXCLUDED.proof, claimed_at = EXCLUDED.claimed_at, state = EXCLUDED.state,
			reviewer = '', reviewer_start = '', verdict = '', decided_at = NULL`,
		repo, task, c.Agent, c.StartID, c.Why, proof, c.At.UTC(), string(c.State)); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM already_done WHERE repo = $1 AND claimed_at <= $2`, repo, c.At.Add(-alreadydone.Keep).UTC()); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM already_done WHERE (repo, task) IN (
			SELECT repo, task FROM already_done WHERE repo = $1
			ORDER BY claimed_at DESC, task OFFSET $2)`, repo, alreadydone.MostKept); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// DoneClaims returns repo's already-done claims, at most most of them, the
// newest first.
func (db *DB) DoneClaims(ctx context.Context, repo string, most int) ([]alreadydone.Claim, error) {
	rows, err := db.pool.Query(ctx, `SELECT repo, task, agent, start_id, why, proof, claimed_at, state,
		reviewer, reviewer_start, verdict, decided_at FROM already_done
		WHERE repo = $1 ORDER BY claimed_at DESC, task LIMIT $2`, strings.ToLower(repo), max(most, 0))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []alreadydone.Claim
	for rows.Next() {
		var c alreadydone.Claim
		var state string
		var decided *time.Time
		if err := rows.Scan(&c.Repo, &c.Task, &c.Agent, &c.StartID, &c.Why, &c.Proof, &c.At, &state,
			&c.Reviewer, &c.ReviewerStart, &c.Verdict, &decided); err != nil {
			return nil, err
		}
		c.State = alreadydone.State(state)
		if decided != nil {
			c.DecidedAt = *decided
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// DecideDoneClaim saves c's verdict (State, Reviewer, ReviewerStart,
// Verdict, DecidedAt) only while the claim saved for c's task is still
// the pending one made at c.At: one statement, so two reviewers or two
// server copies never both decide it.
func (db *DB) DecideDoneClaim(ctx context.Context, c alreadydone.Claim) (bool, error) {
	if c.DecidedAt.IsZero() || (c.State != alreadydone.Done && c.State != alreadydone.NotDone) {
		return false, errors.New("store: a verdict needs done or not_done and a time")
	}
	tag, err := db.pool.Exec(ctx, `UPDATE already_done SET state = $4, reviewer = $5, reviewer_start = $6, verdict = $7, decided_at = $8
		WHERE repo = $1 AND task = $2 AND claimed_at = $3 AND state = $9`,
		strings.ToLower(c.Repo), strings.ToLower(c.Task), c.At.UTC(), string(c.State), c.Reviewer, c.ReviewerStart, c.Verdict,
		c.DecidedAt.UTC(), string(alreadydone.Pending))
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// EndDoneClaim deletes repo's claim on task made at or before through: its
// task was ended. A newer claim (made after through) is kept.
func (db *DB) EndDoneClaim(ctx context.Context, repo, task string, through time.Time) error {
	key := []any{strings.ToLower(repo), strings.ToLower(task), through.UTC()}
	_, err := db.pool.Exec(ctx, `DELETE FROM already_done WHERE (repo, task) = ($1, $2) AND claimed_at <= $3`, key...)
	return err
}
