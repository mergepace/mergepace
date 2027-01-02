package store

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/workerstate"
)

// Worker computers (#1860): each computer whose worker waited for work, by
// its access key and repository, so the Agents page lists one that left
// for a day (ComputersLeft) with the command that starts it again, also
// after a restart and on every server copy.

// ComputerKept is how long a computer that left is kept and listed.
const ComputerKept = workerstate.LeftListed

// computersListed bounds the computers one ComputersLeft answers,
// computersSwept the old rows one batch deletes, and computersSweeps the
// batches one DeleteOldComputers runs.
const (
	computersListed = 50
	computersSwept  = 500
	computersSweeps = 20
)

// oldComputersSQL deletes at most $3 rows last here before $1, or whose
// key ended at $2.
const oldComputersSQL = `DELETE FROM worker_computers WHERE ctid IN (
	SELECT c.ctid FROM worker_computers c WHERE c.at < $1
		OR NOT EXISTS (SELECT 1 FROM agent_tokens t WHERE t.nonce = c.key_id AND t.cancelled IS NULL AND t.expires > $2)
	LIMIT $3 FOR UPDATE SKIP LOCKED)`

// WorkerComputer is one computer a worker waited from (workerstate's).
type WorkerComputer = workerstate.Computer

// SaveComputer saves that c's computer was here at c.At, for each of
// c.Repos; a later At than the saved one wins, so two server copies can
// save the same computer in any order. It also deletes rows (at most
// computersSwept) last here more than ComputerKept before c.At, or whose
// key ended, so rows go by themselves while any worker waits.
func (db *DB) SaveComputer(ctx context.Context, c WorkerComputer) error {
	if c.KeyID == "" || c.At.IsZero() {
		return errors.New("saving a worker's computer needs its key's ID and a time")
	}
	repos := orgRepoKeys(c.Repos)
	if len(repos) == 0 {
		return nil
	}
	return pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO worker_computers (key_id, repo, role, machine, agent, start, at)
				SELECT $1, r, $3, $4, $5, $6, $7 FROM unnest($2::text[]) r ORDER BY r
			ON CONFLICT (key_id, repo) DO UPDATE SET role = EXCLUDED.role, machine = EXCLUDED.machine,
				agent = EXCLUDED.agent, start = EXCLUDED.start, at = EXCLUDED.at
			WHERE EXCLUDED.at > worker_computers.at`,
			c.KeyID, repos, c.Role, c.Machine, c.Agent, c.Start, c.At); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, oldComputersSQL, c.At.Add(-ComputerKept), c.At, computersSwept)
		return err
	})
}

// DeleteOldComputers deletes the computers last here more than
// ComputerKept before now, and those whose key ended, so they go also when
// no worker waits again (the daily prune runs it). It deletes a batch of
// computersSwept at a time, at most computersSweeps batches; what is left
// goes at the next prune. It answers how many rows it deleted.
func (db *DB) DeleteOldComputers(ctx context.Context, now time.Time) (int64, error) {
	var n int64
	for range computersSweeps {
		tag, err := db.pool.Exec(ctx, oldComputersSQL, now.Add(-ComputerKept), now, computersSwept)
		if err != nil {
			return n, err
		}
		n += tag.RowsAffected()
		if tag.RowsAffected() < computersSwept {
			break
		}
	}
	return n, nil
}

// ComputersLeft lists repo's computers that left: last here less than
// ComputerKept before now, with a key that still works, and waiting on no
// server copy (no wait row of their key that counts at now). Newest first,
// at most computersListed.
func (db *DB) ComputersLeft(ctx context.Context, repo string, now time.Time) ([]WorkerComputer, error) {
	rows, err := db.pool.Query(ctx, `SELECT c.key_id, c.repo, c.role, c.machine, c.agent, c.start, c.at FROM worker_computers c
		WHERE c.repo = $1 AND c.at > $2
			AND EXISTS (SELECT 1 FROM agent_tokens t WHERE t.nonce = c.key_id AND t.cancelled IS NULL AND t.expires > $3)
			AND NOT EXISTS (SELECT 1 FROM worker_waits w WHERE w.nonce = c.key_id AND w.until > $3)
		ORDER BY c.at DESC, c.key_id LIMIT $4`, strings.ToLower(repo), now.Add(-ComputerKept), now, computersListed)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (WorkerComputer, error) {
		var c WorkerComputer
		err := row.Scan(&c.KeyID, &c.Repo, &c.Role, &c.Machine, &c.Agent, &c.Start, &c.At)
		return c, err
	})
}

// DropComputers deletes the computers of repos (the app removed from
// them).
func (db *DB) DropComputers(ctx context.Context, repos []string) error {
	keys := orgRepoKeys(repos)
	if len(keys) == 0 {
		return nil
	}
	_, err := db.pool.Exec(ctx, `DELETE FROM worker_computers WHERE repo = ANY($1::text[])`, keys)
	return err
}
