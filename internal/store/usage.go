package store

// The usage rollups' storage (docs/design/usage/README.md, "Data ›
// Tables", build step U8): replacing one repository's runs, task rounds
// and days for a period, its estimates, and its pull requests' usage
// columns, reading them back, and deleting old ones. The tables are in
// migrations/0074_usage_rollups.sql; the stats worker computes the rows
// (internal/stats) and holds the repository's stats lock (TryStatsLock)
// while it writes them.
//
// A usage or token count left nil is not known, which is never the same
// as 0: it is stored as NULL and read back as nil.

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/usage"
)

// KeepUsageDaily is how long usage_daily rows are kept: 400 days, as long as
// the other raw rows are unless retention.raw_days says otherwise. They name
// agents, so they don't outlive the reports they come from. Runs and tasks
// follow retention.raw_days.
const KeepUsageDaily = 400 * 24 * time.Hour

// A run's status (usage_runs.status): every report arrived, some did, or
// none did.
const (
	RunReported = "reported"
	RunPartial  = "partial"
	RunNotKnown = "not_known"
)

// UsageRun is a usage_runs row: one agent run. A zero Ended is NULL.
type UsageRun struct {
	Repo     string
	Run      string // a start ID, or an agent and when its visit started
	Agent    string
	Login    string
	Role     string
	Tier     string
	Launcher string
	Started  time.Time
	Ended    time.Time // zero while it runs
	// Seconds by part of the run: setup (start to first call), working,
	// and waiting for tests.
	SetupSeconds, WorkingSeconds, TestsSeconds int64
	Tokens                                     usage.Tokens
	Usage                                      *float64 // nil when not known
	Cost                                       usage.Cost
	Status                                     string // RunReported, RunPartial or RunNotKnown
	Assumed                                    float64
	EndReason                                  string
	Steps                                      *int64
	Tasks                                      []string
	PRs                                        []int
	ComputedAt                                 time.Time
}

// UsageTask is a usage_tasks row: one round of a task from when an agent
// took it. Zero times are NULL.
type UsageTask struct {
	Repo  string
	Task  string
	Round int
	Taken time.Time
	Ended time.Time // zero while open
	// The estimate shown when it was handed out; nil Median when none was.
	EstimateMedian, EstimateLow, EstimateHigh *float64
	EstimateConfidence                        string
	EstimateGroup                             int      // 1 (most similar) to 6 (fixed default); 0: none shown
	Usage                                     *float64 // actual; nil when not known
	Seconds                                   *int64   // taken to merged; nil until merged
	ReviewRounds                              int
	FilesOutsidePaths                         int
	SetAside                                  bool
	Reverted                                  bool
	Bugs                                      int // bugs that point back
	// Tier is the task's tier ("" not known); Area and Size those of its
	// claim's paths (usage.Area, usage.TaskSize). A Size of "" means area
	// and size aren't known (rows written before they were kept): the
	// estimates leave such a row out of the groups that need them.
	Tier, Area, Size string
	ComputedAt       time.Time
}

// UsageDay is a usage_daily row: a repository's usage on one UTC day, per
// agent, role, tier and model. Usage and Tokens sum the runs that
// reported; nil when none reported that count.
type UsageDay struct {
	Repo         string
	Day          time.Time // the UTC date; any time in it
	Agent        string
	Role         string
	Tier         string
	Model        string
	Usage        *float64
	Tokens       usage.Tokens
	RunsReported int
	RunsNotKnown int
	Assumed      float64
	ThrownAway   map[string]float64 // kind → usage
	Holds        map[string][24]int // code → counts by UTC hour
	ComputedAt   time.Time
}

// UsageEstimate is a usage_estimates row: the estimate of one group.
// Group says which (EstimateGroupSize to EstimateGroupOrg); a group that
// doesn't use the area or the size has them "".
type UsageEstimate struct {
	Repo          string
	Role          string
	Tier          string
	Group         int
	Area          string
	Size          string
	Samples       int
	P20, P50, P80 float64
	Confidence    string // usage.ConfidenceGood or usage.ConfidenceFair
	Updated       time.Time
}

// The groups of a repository's estimates (docs/design/usage/README.md,
// "4. Estimate", groups 1 to 5): the same tier, area and size; the same
// tier and area; the same tier; the same project and tier; the same
// organization and tier. The last two are the repository's own rows too,
// made from the rounds of its project's or organization's repositories.
const (
	EstimateGroupSize    = 1
	EstimateGroupArea    = 2
	EstimateGroupTier    = 3
	EstimateGroupProject = 4
	EstimateGroupOrg     = 5
)

// MaxUsageSamples is the most task rounds UsageTaskSamples (and each of
// UsageProjectTaskSamples and UsageOrgTaskSamples) reads at once.
const MaxUsageSamples = 20000

// MaxSampleProjectRepos is the most repositories of a project whose rounds
// UsageProjectTaskSamples reads: the repository's own first, then the rest
// by name.
const MaxSampleProjectRepos = 200

// UsagePull is a pull request's usage columns in stats_pulls: nil when not
// known.
type UsagePull struct {
	PR           int
	Usage        *float64
	ReviewUsage  *float64
	ReviewRounds int
}

// UsageRollups is what one refresh of a repository writes for a period.
type UsageRollups struct {
	Runs  []UsageRun
	Tasks []UsageTask
	Days  []UsageDay
	// Pulls set the usage columns of these stats_pulls rows; a pull
	// request without a row is left out (SaveStats writes the row).
	Pulls []UsagePull
}

func (r UsageRollups) count() int { return len(r.Runs) + len(r.Tasks) + len(r.Days) + len(r.Pulls) }

// The columns of each table, in the order rows are written and read.
var (
	usageTokenCols = []string{"tokens_read", "tokens_written", "tokens_cache_read", "tokens_cache_write", "tokens_reasoning"}
	usageRunCols   = slices.Concat([]string{"repo", "run", "agent", "login", "role", "tier", "launcher", "started", "ended",
		"setup_seconds", "working_seconds", "tests_seconds"}, usageTokenCols,
		[]string{"usage", "cost_micros", "cost_currency", "cost_estimate", "status", "assumed", "end_reason", "steps",
			"tasks", "prs", "computed_at"})
	usageTaskCols = []string{"repo", "task", "round", "taken", "ended", "estimate_median", "estimate_low", "estimate_high",
		"estimate_confidence", "estimate_group", "usage", "seconds", "review_rounds", "files_outside_paths", "set_aside",
		"reverted", "bugs", "tier", "area", "size", "computed_at"}
	usageDayCols = slices.Concat([]string{"repo", "day", "agent", "role", "tier", "model", "usage"}, usageTokenCols,
		[]string{"runs_reported", "runs_not_known", "assumed", "thrown_away", "holds", "computed_at"})
	usageEstimateCols = []string{"repo", "role", "tier", "grp", "area", "size", "samples", "p20", "p50", "p80", "confidence", "updated"}

	insertUsageRun      = insertSQL("usage_runs", usageRunCols)
	insertUsageTask     = insertSQL("usage_tasks", usageTaskCols)
	insertUsageDay      = insertSQL("usage_daily", usageDayCols)
	insertUsageEstimate = insertSQL("usage_estimates", usageEstimateCols)
)

// insertSQL is a plain INSERT of cols into table: a row repeated in one
// call breaks the table's unique key, and the whole call is undone.
func insertSQL(table string, cols []string) string {
	marks := make([]string, len(cols))
	for i := range cols {
		marks[i] = fmt.Sprintf("$%d", i+1)
	}
	return fmt.Sprintf("INSERT INTO %s (%s) VALUES (%s)", table, strings.Join(cols, ", "), strings.Join(marks, ", "))
}

// ---- Saving --------------------------------------------------------------

// ReplaceUsageRollups replaces repo's usage rows for the period from to to
// (UTC dates, both included), in one transaction: its runs that started,
// task rounds taken and days in the period are deleted, and rows are
// written instead, so computing the same period again, after a restart or
// in a second server copy, gives the same rows. Rows outside the period
// are left alone, and every run and day given must be in it (a run by
// Started, a day by Day). A task round may have been taken before it (it
// ended in the period): it is replaced by its task and round wherever it is. Pulls set the usage columns of
// repo's stats_pulls rows. Every row's Repo must be repo (any case) or
// empty; rows are written under repo's spelling. If anything is wrong or
// fails, nothing is written.
func (db *DB) ReplaceUsageRollups(ctx context.Context, repo string, from, to time.Time, rows UsageRollups) error {
	repo = strings.TrimSpace(repo)
	if repo == "" {
		return errors.New("ReplaceUsageRollups needs the repository the rows belong to")
	}
	f, t := period(from, to)
	if t.Before(f) {
		return fmt.Errorf("ReplaceUsageRollups was given a period ending (%s) before it starts (%s)", t.Format(time.DateOnly), f.Format(time.DateOnly))
	}
	end := t.AddDate(0, 0, 1)
	if rows.count() > MaxStatsRows {
		return ErrTooManyStats
	}
	in := func(at time.Time, what string) error {
		if at.Before(f) || !at.Before(end) {
			return fmt.Errorf("usage rollups for %s to %s were given the %s, at %s: outside the period", f.Format(time.DateOnly), t.Format(time.DateOnly), what, at.UTC().Format(time.RFC3339))
		}
		return nil
	}
	for _, r := range rows.Runs {
		if strings.TrimSpace(r.Run) == "" {
			return errors.New("a usage run needs its run: a start ID, or the agent and when its visit started")
		}
	}
	for _, k := range rows.Tasks {
		if strings.TrimSpace(k.Task) == "" || k.Round < 1 {
			return fmt.Errorf("a usage task row needs its task and a round of 1 or more: it was given task %q, round %d", k.Task, k.Round)
		}
	}
	b := &pgx.Batch{}
	for _, sql := range []string{
		`DELETE FROM usage_runs WHERE lower(repo) = lower($1) AND started >= $2 AND started < $3`,
		`DELETE FROM usage_tasks WHERE lower(repo) = lower($1) AND taken >= $2 AND taken < $3`,
		`DELETE FROM usage_daily WHERE lower(repo) = lower($1) AND day >= $2 AND day < $3`,
	} {
		b.Queue(sql, repo, f, end)
	}
	// A recompute may move a row to another period: delete the given keys
	// wherever they are, so the unique key doesn't refuse the insert.
	runKeys := make([]string, 0, len(rows.Runs))
	for _, r := range rows.Runs {
		runKeys = append(runKeys, r.Run)
	}
	b.Queue(`DELETE FROM usage_runs WHERE lower(repo) = lower($1) AND run = ANY($2)`, repo, runKeys)
	taskKeys, taskRounds := make([]string, 0, len(rows.Tasks)), make([]int, 0, len(rows.Tasks))
	for _, k := range rows.Tasks {
		taskKeys, taskRounds = append(taskKeys, k.Task), append(taskRounds, k.Round)
	}
	b.Queue(`DELETE FROM usage_tasks WHERE lower(repo) = lower($1) AND (task, round) IN (SELECT * FROM unnest($2::text[], $3::int[]))`, repo, taskKeys, taskRounds)
	for _, r := range rows.Runs {
		what := "run " + r.Run
		if err := usageRepo(repo, r.Repo, what); err != nil {
			return err
		}
		if err := in(r.Started, what); err != nil {
			return err
		}
		if strings.TrimSpace(r.Run) == "" {
			return errors.New("a usage run needs its run: a start ID, or the agent and when its visit started")
		}
		if !slices.Contains([]string{RunReported, RunPartial, RunNotKnown}, r.Status) {
			return fmt.Errorf("usage run %s has the status %q: give reported, partial or not_known", r.Run, r.Status)
		}
		cost := r.Cost
		b.Queue(insertUsageRun, slices.Concat([]any{repo, r.Run, r.Agent, r.Login, r.Role, r.Tier, r.Launcher, r.Started.UTC(), nullTime(r.Ended),
			r.SetupSeconds, r.WorkingSeconds, r.TestsSeconds}, tokenArgs(r.Tokens),
			[]any{r.Usage, cost.Micros, cost.Currency, cost.Estimate, r.Status, r.Assumed, r.EndReason, r.Steps,
				notNil(r.Tasks), notNilInts(r.PRs), r.ComputedAt.UTC()})...)
	}
	for _, k := range rows.Tasks {
		what := fmt.Sprintf("task %s round %d", k.Task, k.Round)
		if err := usageRepo(repo, k.Repo, what); err != nil {
			return err
		}
		// A round taken before the period may end in it: it is replaced by
		// its key (deleted above), so one long task never blocks the save.
		b.Queue(insertUsageTask, repo, k.Task, k.Round, k.Taken.UTC(), nullTime(k.Ended), k.EstimateMedian, k.EstimateLow, k.EstimateHigh,
			k.EstimateConfidence, k.EstimateGroup, k.Usage, k.Seconds, k.ReviewRounds, k.FilesOutsidePaths, k.SetAside,
			k.Reverted, k.Bugs, k.Tier, k.Area, k.Size, k.ComputedAt.UTC())
	}
	for _, d := range rows.Days {
		what := "day " + d.Day.UTC().Format(time.DateOnly)
		if err := usageRepo(repo, d.Repo, what); err != nil {
			return err
		}
		if err := in(d.Day, what); err != nil {
			return err
		}
		b.Queue(insertUsageDay, slices.Concat([]any{repo, dateOf(d.Day), d.Agent, d.Role, d.Tier, d.Model, d.Usage}, tokenArgs(d.Tokens),
			[]any{d.RunsReported, d.RunsNotKnown, d.Assumed, notNilMap(d.ThrownAway), notNilMap(d.Holds), d.ComputedAt.UTC()})...)
	}
	for _, p := range rows.Pulls {
		b.Queue(`UPDATE stats_pulls SET usage = $3, review_usage = $4, review_rounds = $5 WHERE lower(repo) = lower($1) AND pr = $2`,
			repo, p.PR, p.Usage, p.ReviewUsage, p.ReviewRounds)
	}
	return pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		return tx.SendBatch(ctx, b).Close()
	})
}

// ReplaceUsageEstimates replaces all of repo's estimates with list, in one
// transaction (none left when list is empty). The same rules as
// ReplaceUsageRollups apply to each row's Repo.
func (db *DB) ReplaceUsageEstimates(ctx context.Context, repo string, list []UsageEstimate) error {
	repo = strings.TrimSpace(repo)
	if repo == "" {
		return errors.New("ReplaceUsageEstimates needs the repository the rows belong to")
	}
	if len(list) > MaxStatsRows {
		return ErrTooManyStats
	}
	b := &pgx.Batch{}
	b.Queue(`DELETE FROM usage_estimates WHERE lower(repo) = lower($1)`, repo)
	for _, e := range list {
		if err := usageRepo(repo, e.Repo, fmt.Sprintf("estimate for %s %s %s %s", e.Role, e.Tier, e.Area, e.Size)); err != nil {
			return err
		}
		if e.Group < EstimateGroupSize || e.Group > EstimateGroupOrg {
			return fmt.Errorf("estimate for %s %s %s %s has the group %d: give 1 (tier, area and size), 2 (tier and area), 3 (tier), 4 (project and tier) or 5 (organization and tier)", e.Role, e.Tier, e.Area, e.Size, e.Group)
		}
		b.Queue(insertUsageEstimate, repo, e.Role, e.Tier, e.Group, e.Area, e.Size, e.Samples, e.P20, e.P50, e.P80, e.Confidence, e.Updated.UTC())
	}
	return pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		return tx.SendBatch(ctx, b).Close()
	})
}

// usageRepo refuses a row of another repository than the one being saved.
func usageRepo(repo, rowRepo, what string) error {
	if rowRepo != "" && !strings.EqualFold(strings.TrimSpace(rowRepo), repo) {
		return fmt.Errorf("usage rows for %s were given the %s of %s; save each repository on its own", repo, what, rowRepo)
	}
	return nil
}

// tokenArgs are t's counts in usageTokenCols' order, nil for NULL.
func tokenArgs(t usage.Tokens) []any {
	return []any{t.Read, t.Written, t.CacheRead, t.CacheWrite, t.Reasoning}
}

// notNilInts keeps a nil list from becoming NULL in a NOT NULL column.
func notNilInts(s []int) []int {
	if s == nil {
		return []int{}
	}
	return s
}

// notNilMap keeps a nil map from becoming JSON null.
func notNilMap[V any](m map[string]V) map[string]V {
	if m == nil {
		return map[string]V{}
	}
	return m
}

// ---- Reading -------------------------------------------------------------

// UsageRuns reads repos' runs that started from from to to (UTC dates,
// both included), ordered by repository (lower case), started and run.
func (db *DB) UsageRuns(ctx context.Context, repos []string, from, to time.Time) ([]UsageRun, error) {
	lr, err := lowerRepos(repos)
	if err != nil || len(lr) == 0 {
		return nil, err
	}
	f, t := period(from, to)
	return readStats(ctx, db, "SELECT "+strings.Join(usageRunCols, ", ")+` FROM usage_runs
		WHERE lower(repo) = ANY($1) AND started >= $2 AND started < $3 ORDER BY lower(repo), started, run`,
		[]any{lr, f, t.AddDate(0, 0, 1)}, func(row pgx.CollectableRow) (UsageRun, error) {
			var r UsageRun
			var ended *time.Time
			err := row.Scan(&r.Repo, &r.Run, &r.Agent, &r.Login, &r.Role, &r.Tier, &r.Launcher, &r.Started, &ended,
				&r.SetupSeconds, &r.WorkingSeconds, &r.TestsSeconds,
				&r.Tokens.Read, &r.Tokens.Written, &r.Tokens.CacheRead, &r.Tokens.CacheWrite, &r.Tokens.Reasoning,
				&r.Usage, &r.Cost.Micros, &r.Cost.Currency, &r.Cost.Estimate, &r.Status, &r.Assumed, &r.EndReason, &r.Steps,
				&r.Tasks, &r.PRs, &r.ComputedAt)
			r.Started, r.Ended, r.ComputedAt = r.Started.UTC(), timeOf(ended), r.ComputedAt.UTC()
			return r, err
		})
}

// UsageTasks reads repos' task rounds taken from from to to (UTC dates,
// both included), ordered by repository (lower case), taken, task and
// round.
func (db *DB) UsageTasks(ctx context.Context, repos []string, from, to time.Time) ([]UsageTask, error) {
	lr, err := lowerRepos(repos)
	if err != nil || len(lr) == 0 {
		return nil, err
	}
	f, t := period(from, to)
	return readStats(ctx, db, "SELECT "+strings.Join(usageTaskCols, ", ")+` FROM usage_tasks
		WHERE lower(repo) = ANY($1) AND taken >= $2 AND taken < $3 ORDER BY lower(repo), taken, task, round`,
		[]any{lr, f, t.AddDate(0, 0, 1)}, scanUsageTask)
}

// scanUsageTask reads a usage_tasks row in usageTaskCols' order.
func scanUsageTask(row pgx.CollectableRow) (UsageTask, error) {
	var k UsageTask
	var ended *time.Time
	err := row.Scan(&k.Repo, &k.Task, &k.Round, &k.Taken, &ended, &k.EstimateMedian, &k.EstimateLow, &k.EstimateHigh,
		&k.EstimateConfidence, &k.EstimateGroup, &k.Usage, &k.Seconds, &k.ReviewRounds, &k.FilesOutsidePaths, &k.SetAside,
		&k.Reverted, &k.Bugs, &k.Tier, &k.Area, &k.Size, &k.ComputedAt)
	k.Taken, k.Ended, k.ComputedAt = k.Taken.UTC(), timeOf(ended), k.ComputedAt.UTC()
	return k, err
}

// UsageTaskSamples reads repo's task rounds taken from since on, newest
// first, at most limit of them (MaxUsageSamples when limit is 0 or more
// than that): what its estimates are computed from. Rounds of the same task
// come together only when they all fall within the limit; the caller
// leaves out a task it can't see whole.
func (db *DB) UsageTaskSamples(ctx context.Context, repo string, since time.Time, limit int) ([]UsageTask, error) {
	repo = strings.TrimSpace(repo)
	if repo == "" {
		return nil, errors.New("UsageTaskSamples needs a repository")
	}
	if limit <= 0 || limit > MaxUsageSamples {
		limit = MaxUsageSamples
	}
	cols := strings.Join(usageTaskCols, ", ")
	return readStats(ctx, db, "SELECT "+cols+" FROM (SELECT "+cols+` FROM usage_tasks
		WHERE lower(repo) = lower($1) AND taken >= $2 ORDER BY taken DESC, task, round LIMIT $3) newest
		ORDER BY taken DESC, task, round`,
		[]any{repo, since.UTC(), limit}, scanUsageTask)
}

// sampleLimit is limit as the sample reads take it: MaxUsageSamples when 0
// or less or more than that.
func sampleLimit(limit int) int {
	if limit <= 0 || limit > MaxUsageSamples {
		return MaxUsageSamples
	}
	return limit
}

// UsageProjectTaskSamples reads the task rounds taken from since on of the
// repositories in repo's project (repo's own included; at most
// MaxSampleProjectRepos of them), newest first, at most limit of them
// (MaxUsageSamples when limit is 0 or more than that): what its project's
// estimate is computed from. A repository in no project has none. The
// project is found by the repository's name, as project_repos keeps it.
func (db *DB) UsageProjectTaskSamples(ctx context.Context, repo string, since time.Time, limit int) ([]UsageTask, error) {
	repo = strings.TrimSpace(repo)
	if repo == "" {
		return nil, errors.New("UsageProjectTaskSamples needs a repository")
	}
	cols := strings.Join(usageTaskCols, ", ")
	return readStats(ctx, db, `WITH me AS (
			SELECT project_id FROM project_repos WHERE repo_name <> '' AND lower(repo_name) = lower($1)
			ORDER BY project_id LIMIT 1
		), names AS (
			SELECT lower(r.repo_name) AS name FROM project_repos r JOIN me ON r.project_id = me.project_id
			WHERE r.repo_name <> '' ORDER BY lower(r.repo_name) = lower($1) DESC, lower(r.repo_name) LIMIT $4
		)
		SELECT `+cols+" FROM (SELECT "+cols+` FROM usage_tasks
		WHERE lower(repo) IN (SELECT name FROM names) AND taken >= $2 ORDER BY taken DESC, lower(repo), task, round LIMIT $3) newest
		ORDER BY taken DESC, lower(repo), task, round`,
		[]any{repo, since.UTC(), sampleLimit(limit), MaxSampleProjectRepos}, scanUsageTask)
}

// UsageOrgTaskSamples reads the task rounds taken from since on of owner's
// repositories (those named "owner/…", whatever the letter case), newest
// first, at most limit of them (MaxUsageSamples when limit is 0 or more
// than that): what an organization's estimate is computed from.
func (db *DB) UsageOrgTaskSamples(ctx context.Context, owner string, since time.Time, limit int) ([]UsageTask, error) {
	owner = strings.TrimSpace(owner)
	if owner == "" || strings.Contains(owner, "/") {
		return nil, errors.New("UsageOrgTaskSamples needs an organization (the owner in owner/name)")
	}
	cols := strings.Join(usageTaskCols, ", ")
	return readStats(ctx, db, "SELECT "+cols+" FROM (SELECT "+cols+` FROM usage_tasks
		WHERE split_part(lower(repo), '/', 1) = lower($1) AND taken >= $2 ORDER BY taken DESC, lower(repo), task, round LIMIT $3) newest
		ORDER BY taken DESC, lower(repo), task, round`,
		[]any{owner, since.UTC(), sampleLimit(limit)}, scanUsageTask)
}

// RunUsageMedian is the median usage of repo's runs of the same role and
// tier as start's run (its start's, as budgets read them), for the default
// most usage per run (levels.DefaultRunUsage): their newest finished runs
// that reported, at most limit (levels.RunUsageDefaultSample when 0 or
// less), start's own left out. runs is how many there were; a start whose
// role isn't recorded has none.
func (db *DB) RunUsageMedian(ctx context.Context, repo, start string, limit int) (median float64, runs int, err error) {
	repo, start = strings.TrimSpace(repo), strings.TrimSpace(start)
	if repo == "" || start == "" {
		return 0, 0, errors.New("RunUsageMedian needs the repository and the start ID")
	}
	if limit <= 0 {
		limit = levels.RunUsageDefaultSample
	}
	var list []float64
	err = pgx.BeginTxFunc(ctx, db.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		run := usageRun{repo: repo, start: start}
		if err := run.describe(ctx, tx); err != nil {
			return err
		}
		if run.role == "" {
			return nil
		}
		rows, err := tx.Query(ctx, `SELECT usage FROM usage_runs
			WHERE lower(repo) = lower($1) AND role = $2 AND tier = $3 AND run <> $4 AND status = $5
			AND usage IS NOT NULL AND ended IS NOT NULL
			ORDER BY started DESC, run LIMIT $6`, repo, run.role, run.tier, start, RunReported, limit)
		if err != nil {
			return err
		}
		list, err = pgx.CollectRows(rows, pgx.RowTo[float64])
		return err
	})
	if err != nil || len(list) == 0 {
		return 0, 0, err
	}
	slices.Sort(list)
	n := len(list)
	if n%2 == 1 {
		return list[n/2], n, nil
	}
	return (list[n/2-1] + list[n/2]) / 2, n, nil
}

// UsageDays reads repos' days from from to to (UTC dates, both included),
// ordered by repository (lower case), day, agent, role, tier and model.
func (db *DB) UsageDays(ctx context.Context, repos []string, from, to time.Time) ([]UsageDay, error) {
	lr, err := lowerRepos(repos)
	if err != nil || len(lr) == 0 {
		return nil, err
	}
	f, t := period(from, to)
	return readStats(ctx, db, "SELECT "+strings.Join(usageDayCols, ", ")+` FROM usage_daily
		WHERE lower(repo) = ANY($1) AND day >= $2 AND day <= $3 ORDER BY lower(repo), day, agent, role, tier, model`,
		[]any{lr, f, t}, func(row pgx.CollectableRow) (UsageDay, error) {
			var d UsageDay
			err := row.Scan(&d.Repo, &d.Day, &d.Agent, &d.Role, &d.Tier, &d.Model, &d.Usage,
				&d.Tokens.Read, &d.Tokens.Written, &d.Tokens.CacheRead, &d.Tokens.CacheWrite, &d.Tokens.Reasoning,
				&d.RunsReported, &d.RunsNotKnown, &d.Assumed, &d.ThrownAway, &d.Holds, &d.ComputedAt)
			d.Day, d.ComputedAt = dateOf(d.Day), d.ComputedAt.UTC()
			return d, err
		})
}

// UsageEstimates reads repos' estimates, ordered by repository (lower
// case), role, tier, group, area and size. Rows of no known group (written
// before groups were kept) are left out: the stats worker rewrites them on
// its next refresh.
func (db *DB) UsageEstimates(ctx context.Context, repos []string) ([]UsageEstimate, error) {
	lr, err := lowerRepos(repos)
	if err != nil || len(lr) == 0 {
		return nil, err
	}
	return readStats(ctx, db, "SELECT "+strings.Join(usageEstimateCols, ", ")+` FROM usage_estimates
		WHERE lower(repo) = ANY($1) AND grp BETWEEN 1 AND 5 ORDER BY lower(repo), role, tier, grp, area, size`,
		[]any{lr}, func(row pgx.CollectableRow) (UsageEstimate, error) {
			var e UsageEstimate
			err := row.Scan(&e.Repo, &e.Role, &e.Tier, &e.Group, &e.Area, &e.Size, &e.Samples, &e.P20, &e.P50, &e.P80, &e.Confidence, &e.Updated)
			e.Updated = e.Updated.UTC()
			return e, err
		})
}

// UsagePulls reads the usage columns of repo's pull requests prs (at most
// MaxStatsRefs), ordered by number. A pull request without a stats_pulls
// row is left out.
func (db *DB) UsagePulls(ctx context.Context, repo string, prs []int) ([]UsagePull, error) {
	if len(prs) > MaxStatsRefs {
		return nil, fmt.Errorf("usage can be read for at most %d pull requests at once: ask for fewer", MaxStatsRefs)
	}
	if len(prs) == 0 {
		return nil, nil
	}
	return readStats(ctx, db, `SELECT pr, usage, review_usage, review_rounds FROM stats_pulls
		WHERE lower(repo) = lower($1) AND pr = ANY($2) ORDER BY pr`,
		[]any{strings.TrimSpace(repo), prs}, func(row pgx.CollectableRow) (UsagePull, error) {
			var p UsagePull
			err := row.Scan(&p.PR, &p.Usage, &p.ReviewUsage, &p.ReviewRounds)
			return p, err
		})
}

// ---- Cleanup -------------------------------------------------------------

// DeleteOldUsageRollups deletes runs started and task rounds taken more
// than keep ago (retention.raw_days), and days older than KeepUsageDaily,
// in batches of RawBatch, and says how many rows went. Estimates are
// rewritten whole, so none are deleted here. A keep of zero or less is
// refused rather than deleting everything.
func (db *DB) DeleteOldUsageRollups(ctx context.Context, now time.Time, keep time.Duration) (int64, error) {
	if keep <= 0 {
		return 0, fmt.Errorf("usage rollups are kept for %v: give a positive time, such as retention.raw_days", keep)
	}
	var n int64
	for _, d := range []struct {
		table, where string
		arg          time.Time
	}{
		{"usage_runs", "started < $1", now.Add(-keep)},
		{"usage_tasks", "taken < $1", now.Add(-keep)},
		{"usage_daily", "day < $1", dateOf(now.Add(-KeepUsageDaily))},
	} {
		got, err := db.deleteBatched(ctx, d.table, d.where, d.arg)
		n += got
		if err != nil {
			return n, err
		}
	}
	return n, nil
}
