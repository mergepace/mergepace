package store

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// QuarantinedTest is one test on a repository's quarantine list (#3940):
// it failed on the default branch and then passed on a re-run of the same
// commit. Repo is kept in lower case; Test is the name the flaky test
// issue's title names; Issue is that issue's number, 0 until found.
// LastRed is when its job last failed on the default branch (zero: not
// since it was listed) and QuietRuns how many times the job passed there
// since (#331, NoteQuarantineJob).
type QuarantinedTest struct {
	Repo      string
	Test      string
	Job       string
	SHA       string
	Issue     int
	AddedAt   time.Time
	LastRed   time.Time
	QuietRuns int
}

// QuietSince is since when q's test has been quiet on the default branch:
// the later of when it was listed and when its job last failed there.
func (q QuarantinedTest) QuietSince() time.Time {
	if q.LastRed.After(q.AddedAt) {
		return q.LastRed
	}
	return q.AddedAt
}

// quarantineCols are the columns scanQuarantined reads, in its order.
const quarantineCols = `repo, test, job, sha, issue, added_at, last_red_at, quiet_runs`

// scanQuarantined reads one row of quarantineCols.
func scanQuarantined(row pgx.Row) (QuarantinedTest, error) {
	var q QuarantinedTest
	var red *time.Time
	if err := row.Scan(&q.Repo, &q.Test, &q.Job, &q.SHA, &q.Issue, &q.AddedAt, &red, &q.QuietRuns); err != nil {
		return q, err
	}
	if red != nil {
		q.LastRed = *red
	}
	return q, nil
}

// quarantineLock serialises one repository's adds, so two server copies
// can't both add the last test the cap allows.
const quarantineLock = `hashtextextended('quarantine:' || $1::text, 0)`

// AddQuarantined puts q.Test on q.Repo's quarantine list, unless the list
// already holds most tests (added false: the list is full). A test on the
// list already stays as it is (added true), so a later flaky fact never
// moves or loses its issue.
func (db *DB) AddQuarantined(ctx context.Context, q QuarantinedTest, most int) (bool, error) {
	if q.Repo == "" || q.Test == "" || most <= 0 {
		return false, errors.New("store: a quarantined test needs a repository, a name and a cap")
	}
	repo := strings.ToLower(q.Repo)
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(`+quarantineLock+`)`, repo); err != nil {
		return false, err
	}
	var listed bool
	var n int
	if err := tx.QueryRow(ctx, `SELECT COALESCE(bool_or(test = $2), false), count(*) FROM quarantine WHERE repo = $1`, repo, q.Test).Scan(&listed, &n); err != nil {
		return false, err
	}
	if listed {
		return true, nil
	}
	if n >= most {
		return false, nil
	}
	if _, err := tx.Exec(ctx, `INSERT INTO quarantine (repo, test, job, sha, issue, added_at) VALUES ($1, $2, $3, $4, $5, $6)`,
		repo, q.Test, q.Job, q.SHA, max(q.Issue, 0), q.AddedAt.UTC()); err != nil {
		return false, err
	}
	return true, tx.Commit(ctx)
}

// Quarantined is repo's quarantine list, at most most tests, the oldest
// first.
func (db *DB) Quarantined(ctx context.Context, repo string, most int) ([]QuarantinedTest, error) {
	rows, err := db.pool.Query(ctx, `SELECT `+quarantineCols+` FROM quarantine
		WHERE repo = $1 ORDER BY added_at, test LIMIT $2`, strings.ToLower(repo), max(most, 0))
	if err != nil {
		return nil, err
	}
	return collectQuarantined(rows)
}

// collectQuarantined reads every row of quarantineCols in rows.
func collectQuarantined(rows pgx.Rows) ([]QuarantinedTest, error) {
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (QuarantinedTest, error) { return scanQuarantined(r) })
}

// NoteQuarantineJob records one finished run of job on repo's default
// branch for each of its quarantined tests of that job (#331), and returns
// those tests as saved now. A run that passed adds one to their QuietRuns,
// once per run: a run with an ID no newer than the newest counted (a
// delivery that came twice, or late) adds nothing. A run that failed
// starts their count again and saves at as their LastRed (never moving it
// back), whatever its ID: a failure is never lost.
func (db *DB) NoteQuarantineJob(ctx context.Context, repo, job string, run int64, passed bool, at time.Time) ([]QuarantinedTest, error) {
	if repo == "" || job == "" || run <= 0 {
		return nil, errors.New("store: a job's run needs a repository, the job's name and the run's ID")
	}
	repo = strings.ToLower(repo)
	var rows pgx.Rows
	var err error
	if passed {
		rows, err = db.pool.Query(ctx, `UPDATE quarantine SET quiet_runs = quiet_runs + 1, quiet_last_run = $3
			WHERE repo = $1 AND job = $2 AND quiet_last_run < $3 RETURNING `+quarantineCols, repo, job, run)
	} else {
		rows, err = db.pool.Query(ctx, `UPDATE quarantine SET quiet_runs = 0, quiet_last_run = GREATEST(quiet_last_run, $3),
			last_red_at = GREATEST(COALESCE(last_red_at, $4), $4)
			WHERE repo = $1 AND job = $2 RETURNING `+quarantineCols, repo, job, run, at.UTC())
	}
	if err != nil {
		return nil, err
	}
	return collectQuarantined(rows)
}

// SetQuarantineIssue records the flaky test issue of repo's quarantined
// test. A test no longer on the list is left off it.
func (db *DB) SetQuarantineIssue(ctx context.Context, repo, test string, issue int) error {
	if issue <= 0 {
		return errors.New("store: a quarantined test's issue needs a number")
	}
	_, err := db.pool.Exec(ctx, `UPDATE quarantine SET issue = $3 WHERE repo = $1 AND test = $2`,
		strings.ToLower(repo), test, issue)
	return err
}

// Unquarantine takes test off repo's quarantine list.
func (db *DB) Unquarantine(ctx context.Context, repo, test string) error {
	_, err := db.pool.Exec(ctx, `DELETE FROM quarantine WHERE repo = $1 AND test = $2`, strings.ToLower(repo), test)
	return err
}

// Quarantine reads are kept a week, and at most quarantineReadsMost per
// repository.
const (
	quarantineReadsKeep = 7 * 24 * time.Hour
	quarantineReadsMost = 200
)

// SaveFailedTests keeps the tests a finished, failed CI job attempt of
// repo named (named false: it named none), as read at at, and copies the
// named ones to the failed job kept for it (SaveFailedJob). Saving the same
// attempt again replaces it. In the same write it deletes repo's reads
// older than a week and, past the cap, the oldest.
func (db *DB) SaveFailedTests(ctx context.Context, repo string, attempt int64, tests []string, named bool, at time.Time) error {
	if repo == "" || attempt <= 0 {
		return errors.New("store: a failed job's tests need a repository and the attempt's ID")
	}
	repo = strings.ToLower(repo)
	if tests == nil {
		tests = []string{}
	}
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `INSERT INTO quarantine_reads (repo, attempt_id, tests, named, saved_at) VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (repo, attempt_id) DO UPDATE SET tests = EXCLUDED.tests, named = EXCLUDED.named, saved_at = EXCLUDED.saved_at`,
		repo, attempt, tests, named, at.UTC()); err != nil {
		return err
	}
	// The failed job's history line names these tests from now on (#26).
	if err := saveFailedTestNames(ctx, tx, repo, attempt, tests, named); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM quarantine_reads WHERE repo = $1 AND saved_at <= $2`, repo, at.Add(-quarantineReadsKeep).UTC()); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM quarantine_reads WHERE (repo, attempt_id) IN (
			SELECT repo, attempt_id FROM quarantine_reads WHERE repo = $1
			ORDER BY saved_at DESC, attempt_id DESC OFFSET $2)`, repo, quarantineReadsMost); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// FailedTests is what SaveFailedTests kept for repo's job attempt; found
// is false when nothing was.
func (db *DB) FailedTests(ctx context.Context, repo string, attempt int64) (tests []string, named, found bool, err error) {
	err = db.pool.QueryRow(ctx, `SELECT tests, named FROM quarantine_reads WHERE repo = $1 AND attempt_id = $2`,
		strings.ToLower(repo), attempt).Scan(&tests, &named)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, false, nil
	}
	if err != nil {
		return nil, false, false, err
	}
	return tests, named, true, nil
}

// QuarantineFailures is how often each of repo's quarantined tests
// (listed, the oldest first) was named by a failed CI job attempt read in
// [from, to). Tests that never failed in it count 0. The reads are kept a
// week (quarantineReadsKeep), so a longer period counts only that week.
func (db *DB) QuarantineFailures(ctx context.Context, repo string, from, to time.Time) (map[string]int, []QuarantinedTest, error) {
	list, err := db.Quarantined(ctx, repo, 1000)
	if err != nil {
		return nil, nil, err
	}
	counts := make(map[string]int, len(list))
	for _, q := range list {
		counts[q.Test] = 0
	}
	if len(list) == 0 {
		return counts, nil, nil
	}
	rows, err := db.pool.Query(ctx, `SELECT t.test, count(*) FROM quarantine_reads r
		CROSS JOIN LATERAL (SELECT DISTINCT unnest(r.tests) AS test) t
		WHERE r.repo = $1 AND r.saved_at >= $2 AND r.saved_at < $3
		GROUP BY t.test`, strings.ToLower(repo), from.UTC(), to.UTC())
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var test string
		var n int
		if err := rows.Scan(&test, &n); err != nil {
			return nil, nil, err
		}
		if _, ok := counts[test]; ok {
			counts[test] = n
		}
	}
	return counts, list, rows.Err()
}
