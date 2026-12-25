package store

import (
	"context"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// CIRun is one CI run as Mergepace keeps it (#3500): from a workflow run
// event, or from a backstop read of the git host. Times are UTC; Started
// is zero when it isn't known.
type CIRun struct {
	ID         int64
	Attempt    int
	Name       string
	Path       string
	Branch     string
	SHA        string
	Event      string
	Status     string
	Conclusion string
	URL        string
	Created    time.Time
	Started    time.Time
	Updated    time.Time
}

// CIJob is one job of a CI run attempt as Mergepace keeps it (#3500).
// Started and Completed are zero while they aren't known.
type CIJob struct {
	ID         int64
	RunID      int64
	Attempt    int
	Status     string
	Conclusion string
	Created    time.Time
	Started    time.Time
	Completed  time.Time
	// Labels are what the job asks of its runner.
	Labels []string
}

// CIBounds caps what is kept per repository: its newest Runs runs and
// newest Jobs jobs (by creation). Zero or less keeps 1.
type CIBounds struct {
	Runs int
	Jobs int
}

// ciKey is the key a repository's rows are kept under: the host and the
// repository in lower case.
func ciKey(host, repo string) (string, string) {
	return strings.ToLower(strings.TrimSpace(host)), strings.ToLower(strings.TrimSpace(repo))
}

// SaveCIRuns keeps runs for repo on host. A run already kept is replaced
// only by a newer copy: a later attempt, or the same attempt updated at
// the same time or later, so a delivery that arrives late never turns a
// finished run back into a running one. With event set, the repository's
// newest workflow run event is noted as at. When a new run was added, only
// the newest b.Runs runs are kept.
func (db *DB) SaveCIRuns(ctx context.Context, host, repo string, runs []CIRun, event bool, at time.Time, b CIBounds) error {
	host, repo = ciKey(host, repo)
	if repo == "" {
		return nil
	}
	at = at.UTC()
	return pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		added := false
		for _, r := range runs {
			if r.ID == 0 || r.Created.IsZero() {
				continue
			}
			var inserted bool
			err := tx.QueryRow(ctx, `INSERT INTO ci_runs (host, repo, run_id, attempt, name, path, branch, sha, event, status, conclusion, url, created_at, run_started_at, updated_at, saved_at)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16)
				ON CONFLICT (repo, host, run_id) DO UPDATE SET attempt = EXCLUDED.attempt, name = EXCLUDED.name, path = EXCLUDED.path,
					branch = EXCLUDED.branch, sha = EXCLUDED.sha, event = EXCLUDED.event, status = EXCLUDED.status,
					conclusion = EXCLUDED.conclusion, url = EXCLUDED.url, created_at = EXCLUDED.created_at,
					run_started_at = EXCLUDED.run_started_at, updated_at = EXCLUDED.updated_at, saved_at = EXCLUDED.saved_at
				WHERE EXCLUDED.attempt > ci_runs.attempt OR (EXCLUDED.attempt = ci_runs.attempt AND EXCLUDED.updated_at >= ci_runs.updated_at)
				RETURNING (xmax = 0)`,
				host, repo, r.ID, r.Attempt, r.Name, r.Path, r.Branch, r.SHA, r.Event, r.Status, r.Conclusion, r.URL,
				r.Created.UTC(), nullTime(r.Started), r.Updated.UTC(), at).Scan(&inserted)
			if err != nil && err != pgx.ErrNoRows {
				return err
			}
			added = added || inserted
		}
		if err := dropKeptCIPushes(ctx, tx, host, repo, runs); err != nil {
			return err
		}
		if added {
			if _, err := tx.Exec(ctx, `DELETE FROM ci_runs WHERE host = $1 AND repo = $2 AND run_id IN (
					SELECT run_id FROM ci_runs WHERE host = $1 AND repo = $2 ORDER BY created_at DESC, run_id DESC OFFSET $3)`,
				host, repo, max(b.Runs, 1)); err != nil {
				return err
			}
		}
		if event {
			return noteCIEvent(ctx, tx, host, repo, "runs_at", at)
		}
		return nil
	})
}

// dropKeptCIPushes drops the pushes noted for repo (SaveCIPush) whose run
// is among runs: a push event's run on the pushed branch and head, so its
// run is kept now (#3895).
func dropKeptCIPushes(ctx context.Context, tx pgx.Tx, host, repo string, runs []CIRun) error {
	var branches, shas []string
	for _, r := range runs {
		if r.ID == 0 || r.Created.IsZero() || r.Event != "push" || r.Branch == "" || r.SHA == "" {
			continue
		}
		branches = append(branches, r.Branch)
		shas = append(shas, strings.ToLower(r.SHA))
	}
	if len(branches) == 0 {
		return nil
	}
	_, err := tx.Exec(ctx, `DELETE FROM ci_pushes WHERE host = $1 AND repo = $2 AND (branch, sha) IN (
			SELECT * FROM unnest($3::text[], $4::text[]))`, host, repo, branches, shas)
	return err
}

// SaveCIPush notes a push to repo's branch on host whose new head is sha,
// at at (#3895): every server copy reads it (CIPush) until a run for that
// head is kept (SaveCIRuns drops it) or DropCIPush drops it. One row per
// repository branch: a later push replaces it, an earlier one never does.
func (db *DB) SaveCIPush(ctx context.Context, host, repo, branch, sha string, at time.Time) error {
	host, repo = ciKey(host, repo)
	sha = strings.ToLower(strings.TrimSpace(sha))
	if repo == "" || branch == "" || sha == "" {
		return nil
	}
	_, err := db.pool.Exec(ctx, `INSERT INTO ci_pushes (host, repo, branch, sha, pushed_at) VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (repo, host, branch) DO UPDATE SET sha = EXCLUDED.sha, pushed_at = EXCLUDED.pushed_at
		WHERE EXCLUDED.pushed_at >= ci_pushes.pushed_at`, host, repo, branch, sha, at.UTC())
	return err
}

// CIPush reads the push noted for repo's branch on host (SaveCIPush): its
// head in lower case and when it arrived, or an empty sha for none.
func (db *DB) CIPush(ctx context.Context, host, repo, branch string) (sha string, at time.Time, err error) {
	host, repo = ciKey(host, repo)
	err = db.pool.QueryRow(ctx, `SELECT sha, pushed_at FROM ci_pushes WHERE host = $1 AND repo = $2 AND branch = $3`,
		host, repo, branch).Scan(&sha, &at)
	if err == pgx.ErrNoRows {
		return "", time.Time{}, nil
	}
	if err != nil {
		return "", time.Time{}, err
	}
	return sha, at.UTC(), nil
}

// DropCIPush drops the push noted for repo's branch on host, unless a push
// of another head replaced it meanwhile.
func (db *DB) DropCIPush(ctx context.Context, host, repo, branch, sha string) error {
	host, repo = ciKey(host, repo)
	_, err := db.pool.Exec(ctx, `DELETE FROM ci_pushes WHERE host = $1 AND repo = $2 AND branch = $3 AND sha = $4`,
		host, repo, branch, strings.ToLower(strings.TrimSpace(sha)))
	return err
}

// jobRank orders a job's states: a copy of a job replaces the kept one
// only at the same rank or a later one.
const jobRank = `(CASE %s WHEN 'completed' THEN 2 WHEN 'in_progress' THEN 1 ELSE 0 END)`

// SaveCIJobs keeps jobs for repo on host. A job already kept is replaced
// only by a copy at the same state or a later one (queued or waiting, then
// in progress, then completed), so a late delivery never undoes a newer
// one. With event set, the repository's newest workflow job event is noted
// as at. When a new job was added, only the newest b.Jobs jobs are kept.
func (db *DB) SaveCIJobs(ctx context.Context, host, repo string, jobs []CIJob, event bool, at time.Time, b CIBounds) error {
	host, repo = ciKey(host, repo)
	if repo == "" {
		return nil
	}
	at = at.UTC()
	rank := func(col string) string { return strings.Replace(jobRank, "%s", col, 1) }
	return pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		added := false
		for _, j := range jobs {
			if j.ID == 0 || j.RunID == 0 || j.Created.IsZero() {
				continue
			}
			var inserted bool
			err := tx.QueryRow(ctx, `INSERT INTO ci_jobs (host, repo, job_id, run_id, attempt, status, conclusion, created_at, started_at, completed_at, saved_at, labels)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
				ON CONFLICT (repo, host, job_id) DO UPDATE SET run_id = EXCLUDED.run_id, attempt = EXCLUDED.attempt,
					status = EXCLUDED.status, conclusion = EXCLUDED.conclusion, created_at = EXCLUDED.created_at,
					started_at = COALESCE(EXCLUDED.started_at, ci_jobs.started_at),
					completed_at = COALESCE(EXCLUDED.completed_at, ci_jobs.completed_at), saved_at = EXCLUDED.saved_at,
					labels = CASE WHEN EXCLUDED.labels = '{}' THEN ci_jobs.labels ELSE EXCLUDED.labels END
				WHERE `+rank("EXCLUDED.status")+` >= `+rank("ci_jobs.status")+`
				RETURNING (xmax = 0)`,
				host, repo, j.ID, j.RunID, j.Attempt, j.Status, j.Conclusion, j.Created.UTC(), nullTime(j.Started), nullTime(j.Completed), at, jobLabels(j.Labels)).Scan(&inserted)
			if err != nil && err != pgx.ErrNoRows {
				return err
			}
			added = added || inserted
		}
		if added {
			if _, err := tx.Exec(ctx, `DELETE FROM ci_jobs WHERE host = $1 AND repo = $2 AND job_id IN (
					SELECT job_id FROM ci_jobs WHERE host = $1 AND repo = $2 ORDER BY created_at DESC, job_id DESC OFFSET $3)`,
				host, repo, max(b.Jobs, 1)); err != nil {
				return err
			}
		}
		if event {
			return noteCIEvent(ctx, tx, host, repo, "jobs_at", at)
		}
		return nil
	})
}

// maxJobLabels and maxJobLabel bound what is kept of a job's labels, which
// come from outside.
const (
	maxJobLabels = 20
	maxJobLabel  = 100
)

// jobLabels is labels as they are kept: never nil, bounded.
func jobLabels(labels []string) []string {
	out := []string{}
	for _, l := range labels[:min(len(labels), maxJobLabels)] {
		if r := []rune(strings.ToValidUTF8(strings.ReplaceAll(l, "\x00", ""), "")); len(r) > maxJobLabel {
			l = string(r[:maxJobLabel])
		} else {
			l = string(r)
		}
		out = append(out, l)
	}
	return out
}

// noteCIEvent notes at as the newest event of a kind (col: runs_at or
// jobs_at) for repo on host; an earlier time never replaces a later one.
func noteCIEvent(ctx context.Context, tx pgx.Tx, host, repo, col string, at time.Time) error {
	_, err := tx.Exec(ctx, `INSERT INTO ci_events (host, repo, `+col+`) VALUES ($1, $2, $3)
		ON CONFLICT (repo, host) DO UPDATE SET `+col+` = GREATEST(ci_events.`+col+`, EXCLUDED.`+col+`)`, host, repo, at)
	return err
}

// CIRuns reads repo's newest n runs on host, newest first (by creation).
func (db *DB) CIRuns(ctx context.Context, host, repo string, n int) ([]CIRun, error) {
	host, repo = ciKey(host, repo)
	rows, err := db.pool.Query(ctx, `SELECT run_id, attempt, name, path, branch, sha, event, status, conclusion, url, created_at, run_started_at, updated_at
		FROM ci_runs WHERE host = $1 AND repo = $2 ORDER BY created_at DESC, run_id DESC LIMIT $3`, host, repo, max(n, 0))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CIRun
	for rows.Next() {
		var r CIRun
		var started *time.Time
		if err := rows.Scan(&r.ID, &r.Attempt, &r.Name, &r.Path, &r.Branch, &r.SHA, &r.Event, &r.Status, &r.Conclusion, &r.URL, &r.Created, &started, &r.Updated); err != nil {
			return nil, err
		}
		r.Created, r.Updated = r.Created.UTC(), r.Updated.UTC()
		if started != nil {
			r.Started = started.UTC()
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// CIPullPaths is the workflow files (path) of repo's kept runs on host that
// ran for a pull request (event pull_request or pull_request_target) or on a
// merge train branch (mergepace/train/...), each once, sorted. A run without
// a file isn't counted (#304).
func (db *DB) CIPullPaths(ctx context.Context, host, repo string) ([]string, error) {
	host, repo = ciKey(host, repo)
	rows, err := db.pool.Query(ctx, `SELECT DISTINCT path FROM ci_runs
		WHERE host = $1 AND repo = $2 AND path <> ''
		AND (event IN ('pull_request', 'pull_request_target') OR left(branch, 16) = 'mergepace/train/')
		ORDER BY path`, host, repo)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// CIJobs reads repo's kept jobs on host of the runs runIDs (any attempt),
// oldest first.
func (db *DB) CIJobs(ctx context.Context, host, repo string, runIDs []int64) ([]CIJob, error) {
	host, repo = ciKey(host, repo)
	if len(runIDs) == 0 {
		return nil, nil
	}
	rows, err := db.pool.Query(ctx, `SELECT job_id, run_id, attempt, status, conclusion, created_at, started_at, completed_at, labels
		FROM ci_jobs WHERE host = $1 AND repo = $2 AND run_id = ANY($3::bigint[]) ORDER BY created_at, job_id`, host, repo, runIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CIJob
	for rows.Next() {
		var j CIJob
		var started, completed *time.Time
		if err := rows.Scan(&j.ID, &j.RunID, &j.Attempt, &j.Status, &j.Conclusion, &j.Created, &started, &completed, &j.Labels); err != nil {
			return nil, err
		}
		j.Created = j.Created.UTC()
		if started != nil {
			j.Started = started.UTC()
		}
		if completed != nil {
			j.Completed = completed.UTC()
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// CIEvents reads when repo's newest workflow run and workflow job events
// on host arrived; zero for a kind none arrived of.
func (db *DB) CIEvents(ctx context.Context, host, repo string) (runs, jobs time.Time, err error) {
	host, repo = ciKey(host, repo)
	var r, j *time.Time
	err = db.pool.QueryRow(ctx, `SELECT runs_at, jobs_at FROM ci_events WHERE host = $1 AND repo = $2`, host, repo).Scan(&r, &j)
	if err == pgx.ErrNoRows {
		return time.Time{}, time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	if r != nil {
		runs = r.UTC()
	}
	if j != nil {
		jobs = j.UTC()
	}
	return runs, jobs, nil
}
