package store

// The names a task's history gives a CI failure (#26; migration
// 0222_failed_names.sql says what each column holds): the failed jobs from
// their workflow_job deliveries, the test names Mergepace already read for
// them (SaveFailedTests), and the failed runs of each pull request from
// their workflow_run deliveries. Nothing here reads the git host. The
// names are outside text, cut by events.FailedName before they are kept.

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/mergepace/mergepace/internal/events"
)

// Limits of the failed names kept.
const (
	// failedNamesKeep is how long they are kept: the event log's own
	// length, so a failure the history shows keeps its names.
	failedNamesKeep = KeepEvents
	// failedJobsMost and failedRunsMost are the most rows kept per
	// repository: a new one drops the oldest past them.
	failedJobsMost = 5000
	failedRunsMost = 2000
	// failedRunNameMax is the longest run name kept: a longer one isn't
	// saved (its failure then reads as before).
	failedRunNameMax = 300
	// failedRunsRead is the most failed runs read for one pull request.
	failedRunsRead = 200
)

// failedNamesStages delete the failed names of an organization's
// repositories with its data ("Delete this organization's data").
var failedNamesStages = []orgDeleteStage{
	{table: "failed_name_jobs", key: "repo"},
	{table: "failed_name_runs", key: "repo"},
}

func init() { orgDeleteStages = append(orgDeleteStages, failedNamesStages...) }

// SaveFailedJob keeps job j of repo as failed, seen at at, with the tests
// already read for it (quarantine_reads), if any. Saving it again keeps
// the tests it had.
func (db *DB) SaveFailedJob(ctx context.Context, repo string, j events.FailedJob, at time.Time) error {
	repo = strings.ToLower(strings.TrimSpace(repo))
	if repo == "" || j.ID <= 0 || j.RunID <= 0 {
		return errors.New("store: a failed job needs a repository, its ID and its run's")
	}
	var kept []string
	count := 0
	if tests, named, found, err := db.FailedTests(ctx, repo, j.ID); err != nil {
		return err
	} else if found && named {
		kept, count = events.FailedNames(tests)
	}
	if kept == nil {
		kept = []string{}
	}
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `INSERT INTO failed_name_jobs (repo, job_id, run_id, run_attempt, sha, job_name, tests, test_count, saved_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		ON CONFLICT (repo, job_id) DO UPDATE SET run_id = EXCLUDED.run_id, run_attempt = EXCLUDED.run_attempt,
			sha = EXCLUDED.sha, job_name = EXCLUDED.job_name, saved_at = EXCLUDED.saved_at,
			tests = CASE WHEN EXCLUDED.test_count > 0 THEN EXCLUDED.tests ELSE failed_name_jobs.tests END,
			test_count = CASE WHEN EXCLUDED.test_count > 0 THEN EXCLUDED.test_count ELSE failed_name_jobs.test_count END`,
		repo, j.ID, j.RunID, j.Attempt, failedSHA(j.SHA), events.FailedName(j.Name), kept, count, at.UTC()); err != nil {
		return err
	}
	if err := trimFailedNames(ctx, tx, "failed_name_jobs", "saved_at", "job_id", repo, at, failedJobsMost); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// SaveFailedRun keeps run attempt runID/attempt of repo, named name on
// commit sha, as failed at at for each of the pull requests prs. The first
// save of a pull request's attempt stands.
func (db *DB) SaveFailedRun(ctx context.Context, repo string, runID int64, attempt int, sha, name string, prs []int, at time.Time) error {
	repo = strings.ToLower(strings.TrimSpace(repo))
	if repo == "" || runID <= 0 {
		return errors.New("store: a failed run needs a repository and its ID")
	}
	if len(name) > failedRunNameMax || len(prs) == 0 {
		return nil
	}
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, pr := range prs {
		if pr <= 0 {
			continue
		}
		if _, err := tx.Exec(ctx, `INSERT INTO failed_name_runs (repo, run_id, run_attempt, pr, run_name, sha, failed_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7) ON CONFLICT DO NOTHING`,
			repo, runID, attempt, pr, name, failedSHA(sha), at.UTC()); err != nil {
			return err
		}
	}
	if err := trimFailedNames(ctx, tx, "failed_name_runs", "failed_at", "run_id, run_attempt, pr", repo, at, failedRunsMost); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// trimFailedNames deletes repo's rows of table older than failedNamesKeep
// before at, and past most the oldest by its time column (ties by key).
func trimFailedNames(ctx context.Context, tx pgx.Tx, table, timeCol, key, repo string, at time.Time, most int) error {
	if _, err := tx.Exec(ctx, `DELETE FROM `+table+` WHERE repo = $1 AND `+timeCol+` <= $2`, repo, at.Add(-failedNamesKeep).UTC()); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `DELETE FROM `+table+` WHERE (repo, `+key+`) IN (
		SELECT repo, `+key+` FROM `+table+` WHERE repo = $1
		ORDER BY `+timeCol+` DESC, `+key+` OFFSET $2)`, repo, most)
	return err
}

// failedSHA is sha as kept: lower case, at most a full commit ID's length.
func failedSHA(sha string) string {
	sha = strings.ToLower(strings.TrimSpace(sha))
	if len(sha) > 64 {
		sha = sha[:64]
	}
	return sha
}

// saveFailedTestNames copies tests, a failed job attempt's named tests
// (SaveFailedTests), to the failed job kept for it, if one is, cut as
// events.FailedNames cuts them. Nothing is copied when none are named.
func saveFailedTestNames(ctx context.Context, tx pgx.Tx, repo string, attempt int64, tests []string, named bool) error {
	if !named {
		return nil
	}
	kept, count := events.FailedNames(tests)
	if count == 0 {
		return nil
	}
	_, err := tx.Exec(ctx, `UPDATE failed_name_jobs SET tests = $3, test_count = $4 WHERE repo = $1 AND job_id = $2`,
		repo, attempt, kept, count)
	return err
}

// FailedRuns is what was kept about pull request pr's failed runs in repo,
// the newest failedRunsRead, newest first: each run attempt once, with
// its first FailedNamesKept test names (in the order of its jobs) or, when
// none of its jobs had tests read, its failed jobs' names. A run whose
// jobs were never kept is left out.
func (db *DB) FailedRuns(ctx context.Context, repo string, pr int) ([]events.FailedRun, error) {
	repo = strings.ToLower(strings.TrimSpace(repo))
	if repo == "" || pr <= 0 {
		return nil, nil
	}
	rows, err := db.pool.Query(ctx, `SELECT r.run_id, r.run_attempt, r.run_name, r.sha, r.failed_at, j.job_name, j.tests, j.test_count
		FROM (SELECT * FROM failed_name_runs WHERE repo = $1 AND pr = $2 ORDER BY failed_at DESC LIMIT $3) r
		JOIN failed_name_jobs j ON j.repo = r.repo AND j.run_id = r.run_id AND j.run_attempt = r.run_attempt
		ORDER BY r.failed_at DESC, r.run_id, r.run_attempt, j.job_id`, repo, pr, failedRunsRead)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type key struct {
		run     int64
		attempt int
	}
	type acc struct {
		run         events.FailedRun
		tests, jobs []string
		testN       int
	}
	var order []key
	runs := map[key]*acc{}
	for rows.Next() {
		var k key
		var r events.FailedRun
		var job string
		var tests []string
		var count int
		if err := rows.Scan(&k.run, &k.attempt, &r.Run, &r.SHA, &r.At, &job, &tests, &count); err != nil {
			return nil, err
		}
		a := runs[k]
		if a == nil {
			r.PR = pr
			a = &acc{run: r}
			runs[k] = a
			order = append(order, k)
		}
		if job != "" {
			a.jobs = append(a.jobs, job)
		}
		a.tests = append(a.tests, tests...)
		a.testN += max(count, len(tests))
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]events.FailedRun, 0, len(order))
	for _, k := range order {
		a := runs[k]
		r := a.run
		r.At = r.At.UTC()
		if names, _ := events.FailedNames(a.tests); len(names) > 0 {
			r.Names, r.Count = names, a.testN
		} else {
			r.Names, r.Count = events.FailedNames(a.jobs)
			r.Jobs = true
		}
		if len(r.Names) > 0 {
			out = append(out, r)
		}
	}
	return out, nil
}
