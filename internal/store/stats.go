package store

// The stats numbers' storage: saving one refresh's rows, reading them for
// the pages, reading one repository's events for a refresh, and the
// refresh's per-repository lock. Design: docs/design/stats/README.md ("What
// is stored for the numbers", "Computed in the background", "Per agent").
// The tables are in migrations/0007_stats.sql, with the per agent columns
// and the code host reviews in 0080_stats_per_agent.sql; internal/stats
// computes the rows and knows nothing of the database.

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/stats"
)

// PartReviewPeopleDefault is the extra part stats_daily keeps: waiting for
// people under the default merge rules.
const PartReviewPeopleDefault = "review_people_default"

// pullParts are the parts stats_pulls has columns for, in column order.
var pullParts = []string{
	stats.PartAgent, stats.PartFreeTask, stats.PartWorking, stats.PartTests, stats.PartFixTests, stats.PartFixReview,
	stats.PartReviewAgent, stats.PartReviewPeople, stats.PartMerge, stats.PartHeld, stats.PartUnknown,
}

// dayParts are the parts stats_daily has columns for, in column order.
var dayParts = append(slices.Clip(pullParts), PartReviewPeopleDefault)

// Limits on what one call reads or writes, so memory stays bounded.
const (
	// MaxStatsRepos is the most repositories one read covers.
	MaxStatsRepos = 500
	// MaxStatsRows is the most rows one read returns, and one save writes.
	MaxStatsRows = 100000
	// MaxStatsRefs is the most pull requests, and the most tasks, whose
	// events StatsEvents reads whatever their age.
	MaxStatsRefs = 2000
)

// ErrTooManyStats means a read or save went over a limit above. Its text
// says what to do. Like the other errors in this file it follows Go style
// (lower case, no final period): nothing shows these as they are, a caller
// that shows one to a person writes its own sentence around it.
var ErrTooManyStats = errors.New("too many stats rows at once: ask for fewer repositories or a shorter period")

// StatsPart is one part of a pull request's life: its time and how many
// times it started.
type StatsPart struct {
	Seconds int64
	Starts  int
}

// StatsDayPart is one part's numbers on one day: its time, how many times
// it started and its longest stretch.
type StatsDayPart struct {
	Seconds int64
	Starts  int
	Longest int64 // seconds
}

// StatsPull is a stats_pulls row: one agent pull request. Zero times are
// NULL. Parts are keyed by part name (stats.Part…); a part with nothing in
// it may be left out, and reads leave it out.
type StatsPull struct {
	Repo               string
	PR                 int
	Task               string
	Agent              string
	Opened             time.Time
	Ended              time.Time // zero while open
	Outcome            string    // open, merged, closed, unknown_end
	Parts              map[string]StatsPart
	Reviewed           int
	ChangesAsked       int
	Commits            int
	CommitsWithResults int
	CommitsFailed      int
	TestsStopped       int
	Redone             bool
	Reopened           bool
	BrokeMain          bool
	ComputedAt         time.Time
}

// StatsTask is a stats_tasks row: one round of a task (1 for its first
// pull request, 2 after a redo …). Zero times are NULL.
type StatsTask struct {
	Repo            string
	Task            string
	Round           int
	Seen            time.Time
	FirstHeld       time.Time // zero until something held it
	Taken           time.Time // zero until an agent took it
	PR              int
	Ended           time.Time // zero while open
	Outcome         string    // pr, given_back, ran_out, open
	AgentSeconds    int64
	FreeTaskSeconds int64
	Blockers        []string
	ComputedAt      time.Time
}

// StatsDay is a stats_daily row: a repository's numbers for one UTC day,
// for the whole repository (Agent "") or one agent (its stable name). Parts
// are keyed by part name, plus PartReviewPeopleDefault.
//
// With Account true, Agent is instead the code host account that opened
// pull requests nobody asked Mergepace about ("Not through Mergepace"):
// such a row is apart from an agent's of the same spelling, and only PRs,
// Merged, ChangesAsked and TimeToMerge are filled on it.
type StatsDay struct {
	Repo                     string
	Day                      time.Time // the UTC date; any time in it
	Agent                    string
	Account                  bool
	Parts                    map[string]StatsDayPart
	MainBreaks               int
	MainRedSeconds           int64
	MainRedSecondsAfterMerge int64
	ReviewerRuns             int
	ReviewerGapSeconds       int64
	StartsHeldBudget         int
	StartsHeldLimit          int
	CommitsWithResults       int
	CommitsFailed            int
	TestsRuns                int
	TestsStopped             int
	TestsStoppedMinutes      int64
	PRsReviewed              int
	PRsChangesAsked          int
	ChangesAsked             int
	TasksTaken               int
	TasksGivenBack           int
	TasksRanOut              int
	// PRs counts pull requests by the day they opened, Merged those that
	// merged by the day they merged, and Reviews the approvals made
	// through Mergepace; all three are filled on per agent rows only.
	PRs     int
	Merged  int
	Reviews int
	// Runs counts runs and visits by the day they started, RunsIdle those
	// that did nothing and RunsSilent the starts that never checked in.
	Runs            int
	RunsIdle        int
	RunsSilent      int
	TaskAsked       map[string]int // task_asked answers: code → count
	TimeToMerge     stats.Histogram
	TestWait        stats.Histogram
	MayBeIncomplete bool
	ComputedAt      time.Time
}

// StatsRun is a stats_runs row: one agent run. A zero Ended is NULL.
type StatsRun struct {
	Repo         string
	Run          string // a start ID, or an agent and when its visit started
	Agent        string
	Role         string
	Started      time.Time
	Ended        time.Time // zero while it runs
	DidSomething bool
	Answers      map[string]int // code → count
	ComputedAt   time.Time
}

// StatsFile is a stats_files row: a file on one day.
type StatsFile struct {
	Repo          string
	Day           time.Time // the UTC date
	Path          string
	MostOpen      int // most open pull requests on it at once
	Pulls         int
	TasksWaited   int
	WaitedSeconds int64
}

// StatsBlocker is a stats_blockers row: what tasks waited on, on one day.
type StatsBlocker struct {
	Repo          string
	Day           time.Time // the UTC date
	Blocker       string    // #44 for a task, pr:44 for a pull request
	TasksWaited   int
	WaitedSeconds int64
}

// StatsBreak is a stats_breaks row: a merged pull request that broke main.
type StatsBreak struct {
	Repo        string
	PR          int
	MergeCommit string
	FailingFrom time.Time
	FailingTo   time.Time // zero while main still fails
}

// StatsHostReview is a stats_host_reviews row: the reviews one account
// made on the code host on one UTC day. They are never added to an agent's
// row.
type StatsHostReview struct {
	Repo         string
	Day          time.Time // the UTC date
	Account      string    // lower case
	Approved     int
	ChangesAsked int
	ComputedAt   time.Time
}

// StatsRows is everything one refresh of a repository writes. Days holds
// the whole repository's rows and each agent's.
//
// ReplaceFrom, when set, is the first UTC day the refresh recomputes: the
// repository's per agent and account rows of stats_daily and its code host
// reviews from that day on are deleted before the rows are written, in the
// same transaction, so a row a later refresh no longer makes (a pull
// request that moved from the account that opened it to the agent that
// asked can_merge about it) doesn't stay and count twice. The whole
// repository's rows are rewritten by their upserts and stay as they are.
type StatsRows struct {
	ReplaceFrom time.Time
	Days        []StatsDay
	Pulls       []StatsPull
	Tasks       []StatsTask
	Runs        []StatsRun
	Files       []StatsFile
	Blockers    []StatsBlocker
	Breaks      []StatsBreak
	HostReviews []StatsHostReview
}

func (r StatsRows) count() int {
	return len(r.Days) + len(r.Pulls) + len(r.Tasks) + len(r.Runs) + len(r.Files) + len(r.Blockers) + len(r.Breaks) + len(r.HostReviews)
}

// ---- Saving --------------------------------------------------------------

// upsertSQL is an INSERT of cols into table that updates every column but
// keep when conflict (the table's unique key) matches.
func upsertSQL(table, conflict string, cols []string, keep ...string) string {
	marks := make([]string, len(cols))
	var set []string
	for i, c := range cols {
		marks[i] = fmt.Sprintf("$%d", i+1)
		if !slices.Contains(keep, c) {
			set = append(set, c+" = EXCLUDED."+c)
		}
	}
	return fmt.Sprintf("INSERT INTO %s (%s) VALUES (%s) ON CONFLICT (%s) DO UPDATE SET %s",
		table, strings.Join(cols, ", "), strings.Join(marks, ", "), conflict, strings.Join(set, ", "))
}

// partCols are the columns of parts: name_seconds, name_starts and, with
// longest, name_longest_seconds.
func partCols(parts []string, longest bool) []string {
	var out []string
	for _, p := range parts {
		out = append(out, p+"_seconds", p+"_starts")
		if longest {
			out = append(out, p+"_longest_seconds")
		}
	}
	return out
}

// The columns of each table, in the order rows are written and read.
var (
	pullCols = slices.Concat([]string{"repo", "pr", "task", "agent", "opened", "ended", "outcome"}, partCols(pullParts, false),
		[]string{"reviewed", "changes_asked", "commits", "commits_with_results", "commits_failed", "tests_stopped",
			"redone", "reopened", "broke_main", "computed_at"})
	taskCols = []string{"repo", "task", "round", "seen", "first_held", "taken", "pr", "ended", "outcome",
		"agent_seconds", "free_task_seconds", "blockers", "computed_at"}
	dayCols = slices.Concat([]string{"repo", "day", "agent", "account"}, partCols(dayParts, true),
		[]string{"main_breaks", "main_red_seconds", "main_red_seconds_after_merge", "reviewer_runs", "reviewer_gap_seconds",
			"starts_held_budget", "starts_held_limit", "commits_with_results", "commits_failed", "tests_runs", "tests_stopped",
			"tests_stopped_minutes", "prs_reviewed", "prs_changes_asked", "changes_asked", "tasks_taken", "tasks_given_back",
			"tasks_ran_out", "prs", "merged", "reviews", "runs", "runs_idle", "runs_silent",
			"task_asked", "time_to_merge", "test_wait", "may_be_incomplete", "computed_at"})
	runCols     = []string{"repo", "run", "agent", "role", "started", "ended", "did_something", "answers", "computed_at"}
	fileCols    = []string{"repo", "day", "path", "most_open", "pulls", "tasks_waited", "waited_seconds"}
	blockerCols = []string{"repo", "day", "blocker", "tasks_waited", "waited_seconds"}
	breakCols   = []string{"repo", "pr", "merge_commit", "failing_from", "failing_to"}
	hostRevCols = []string{"repo", "day", "account", "approved", "changes_asked", "computed_at"}

	// The repository's first spelling is kept; the rest is rewritten.
	upsertPull    = upsertSQL("stats_pulls", "lower(repo), pr", pullCols, "repo", "pr")
	upsertTask    = upsertSQL("stats_tasks", "lower(repo), task, round", taskCols, "repo", "task", "round")
	upsertDay     = upsertSQL("stats_daily", "lower(repo), day, agent, account", dayCols, "repo", "day", "agent", "account")
	upsertRun     = upsertSQL("stats_runs", "lower(repo), run", runCols, "repo", "run")
	upsertFile    = upsertSQL("stats_files", "lower(repo), day, path", fileCols, "repo", "day", "path")
	upsertBlocker = upsertSQL("stats_blockers", "lower(repo), day, blocker", blockerCols, "repo", "day", "blocker")
	upsertBreak   = upsertSQL("stats_breaks", "lower(repo), pr", breakCols, "repo", "pr")
	upsertHostRev = upsertSQL("stats_host_reviews", "lower(repo), day, account", hostRevCols, "repo", "day", "account")
)

// SaveStats writes one refresh of repo: every row in rows, in one
// transaction, each an upsert on its table's key (the repository compared
// ignoring case), so recomputing the same rows, after a restart or in a
// second server copy, gives the same result. Rows not passed are left
// alone, except the per agent rows and code host reviews from
// rows.ReplaceFrom on. Every row's Repo must be repo (any case) or empty; rows are
// written under repo's spelling, and an existing row keeps its own. If
// anything fails, nothing is written.
func (db *DB) SaveStats(ctx context.Context, repo string, rows StatsRows) error {
	repo = strings.TrimSpace(repo)
	if repo == "" {
		return errors.New("SaveStats needs the repository the rows belong to")
	}
	if rows.count() > MaxStatsRows {
		return ErrTooManyStats
	}
	b := &pgx.Batch{}
	if !rows.ReplaceFrom.IsZero() {
		// First, so the upserts below write the recomputed rows.
		from := dateOf(rows.ReplaceFrom)
		b.Queue(`DELETE FROM stats_daily WHERE lower(repo) = lower($1) AND day >= $2 AND (agent <> '' OR account)`, repo, from)
		b.Queue(`DELETE FROM stats_host_reviews WHERE lower(repo) = lower($1) AND day >= $2`, repo, from)
	}
	for _, p := range rows.Pulls {
		args, err := p.args(repo)
		if err != nil {
			return err
		}
		b.Queue(upsertPull, args...)
	}
	for _, t := range rows.Tasks {
		if err := sameRepo(repo, t.Repo, "task "+t.Task); err != nil {
			return err
		}
		b.Queue(upsertTask, repo, t.Task, t.Round, t.Seen.UTC(), nullTime(t.FirstHeld), nullTime(t.Taken), t.PR, nullTime(t.Ended),
			t.Outcome, t.AgentSeconds, t.FreeTaskSeconds, notNil(t.Blockers), t.ComputedAt.UTC())
	}
	for _, d := range rows.Days {
		args, err := d.args(repo)
		if err != nil {
			return err
		}
		b.Queue(upsertDay, args...)
	}
	for _, r := range rows.Runs {
		if err := sameRepo(repo, r.Repo, "run "+r.Run); err != nil {
			return err
		}
		b.Queue(upsertRun, repo, r.Run, r.Agent, r.Role, r.Started.UTC(), nullTime(r.Ended), r.DidSomething, counts(r.Answers), r.ComputedAt.UTC())
	}
	for _, f := range rows.Files {
		if err := sameRepo(repo, f.Repo, "file "+f.Path); err != nil {
			return err
		}
		b.Queue(upsertFile, repo, dateOf(f.Day), f.Path, f.MostOpen, f.Pulls, f.TasksWaited, f.WaitedSeconds)
	}
	for _, bl := range rows.Blockers {
		if err := sameRepo(repo, bl.Repo, "blocker "+bl.Blocker); err != nil {
			return err
		}
		b.Queue(upsertBlocker, repo, dateOf(bl.Day), bl.Blocker, bl.TasksWaited, bl.WaitedSeconds)
	}
	for _, br := range rows.Breaks {
		if err := sameRepo(repo, br.Repo, fmt.Sprintf("break of pull request %d", br.PR)); err != nil {
			return err
		}
		b.Queue(upsertBreak, repo, br.PR, br.MergeCommit, br.FailingFrom.UTC(), nullTime(br.FailingTo))
	}
	for _, h := range rows.HostReviews {
		if err := sameRepo(repo, h.Repo, "reviews of "+h.Account); err != nil {
			return err
		}
		acct := strings.ToLower(strings.TrimSpace(h.Account))
		if acct == "" {
			return errors.New("SaveStats was given code host reviews with no account; leave such reviews out")
		}
		b.Queue(upsertHostRev, repo, dateOf(h.Day), acct, h.Approved, h.ChangesAsked, h.ComputedAt.UTC())
	}
	if b.Len() == 0 {
		return nil
	}
	return pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		return tx.SendBatch(ctx, b).Close()
	})
}

// DeleteStatsBefore deletes repo's saved stats rows that come from before
// since: pull requests opened, tasks seen, breaks begun and runs started
// before it, and the days before its date. A new repository can take an old
// one's name, and what the old one left is not the new one's (#481). The day
// of since itself stays: part of it is the repository's own. It is safe to
// repeat. A zero since deletes nothing.
func (db *DB) DeleteStatsBefore(ctx context.Context, repo string, since time.Time) error {
	if since.IsZero() {
		return nil
	}
	repo = strings.TrimSpace(repo)
	if repo == "" {
		return errors.New("DeleteStatsBefore needs the repository the rows belong to")
	}
	day := dateOf(since)
	return pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		for _, q := range []struct{ sql, col string }{
			{"stats_pulls", "opened"}, {"stats_tasks", "seen"}, {"stats_breaks", "failing_from"}, {"stats_runs", "started"},
		} {
			if _, err := tx.Exec(ctx, "DELETE FROM "+q.sql+" WHERE lower(repo) = lower($1) AND "+q.col+" < $2", repo, since.UTC()); err != nil {
				return err
			}
		}
		for _, t := range []string{"stats_daily", "stats_files", "stats_blockers", "stats_host_reviews"} {
			if _, err := tx.Exec(ctx, "DELETE FROM "+t+" WHERE lower(repo) = lower($1) AND day < $2", repo, day); err != nil {
				return err
			}
		}
		return nil
	})
}

// StatsPullsOverlong lists repo's saved pull requests (the newest
// MaxStatsRefs, ordered by number) with a part that lasted longer than max:
// more time than the repository has existed, so the part came from an older
// repository with the same name (#700). A zero or negative max lists none.
func (db *DB) StatsPullsOverlong(ctx context.Context, repo string, max time.Duration) ([]int, error) {
	repo = strings.TrimSpace(repo)
	if repo == "" || max <= 0 {
		return nil, nil
	}
	conds := make([]string, len(pullParts))
	for i, p := range pullParts {
		conds[i] = p + "_seconds > $2"
	}
	rows, err := db.pool.Query(ctx, "SELECT pr FROM (SELECT pr FROM stats_pulls WHERE lower(repo) = lower($1) AND ("+
		strings.Join(conds, " OR ")+") ORDER BY pr DESC LIMIT $3) t ORDER BY pr", repo, int64(max/time.Second), MaxStatsRefs)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[int])
}

func (p StatsPull) args(repo string) ([]any, error) {
	if err := sameRepo(repo, p.Repo, fmt.Sprintf("pull request %d", p.PR)); err != nil {
		return nil, err
	}
	if err := knownParts(p.Parts, pullParts); err != nil {
		return nil, err
	}
	args := []any{repo, p.PR, p.Task, p.Agent, p.Opened.UTC(), nullTime(p.Ended), p.Outcome}
	for _, name := range pullParts {
		part := p.Parts[name]
		args = append(args, part.Seconds, part.Starts)
	}
	return append(args, p.Reviewed, p.ChangesAsked, p.Commits, p.CommitsWithResults, p.CommitsFailed, p.TestsStopped,
		p.Redone, p.Reopened, p.BrokeMain, p.ComputedAt.UTC()), nil
}

func (d StatsDay) args(repo string) ([]any, error) {
	if err := sameRepo(repo, d.Repo, "day "+d.Day.UTC().Format(time.DateOnly)); err != nil {
		return nil, err
	}
	if err := knownParts(d.Parts, dayParts); err != nil {
		return nil, err
	}
	if d.Account && strings.TrimSpace(d.Agent) == "" {
		return nil, fmt.Errorf("SaveStats was given an account's day %s with no account; leave it out", d.Day.UTC().Format(time.DateOnly))
	}
	args := []any{repo, dateOf(d.Day), d.Agent, d.Account}
	for _, name := range dayParts {
		part := d.Parts[name]
		args = append(args, part.Seconds, part.Starts, part.Longest)
	}
	return append(args, d.MainBreaks, d.MainRedSeconds, d.MainRedSecondsAfterMerge, d.ReviewerRuns, d.ReviewerGapSeconds,
		d.StartsHeldBudget, d.StartsHeldLimit, d.CommitsWithResults, d.CommitsFailed, d.TestsRuns, d.TestsStopped,
		d.TestsStoppedMinutes, d.PRsReviewed, d.PRsChangesAsked, d.ChangesAsked, d.TasksTaken, d.TasksGivenBack,
		d.TasksRanOut, d.PRs, d.Merged, d.Reviews, d.Runs, d.RunsIdle, d.RunsSilent,
		counts(d.TaskAsked), d.TimeToMerge[:], d.TestWait[:], d.MayBeIncomplete, d.ComputedAt.UTC()), nil
}

// sameRepo refuses a row of another repository than the one being saved.
func sameRepo(repo, rowRepo, what string) error {
	if rowRepo != "" && !strings.EqualFold(strings.TrimSpace(rowRepo), repo) {
		return fmt.Errorf("SaveStats for %s was given the %s of %s; save each repository on its own", repo, what, rowRepo)
	}
	return nil
}

// knownParts refuses a part that has no columns.
func knownParts[P any](parts map[string]P, known []string) error {
	for name := range parts {
		if !slices.Contains(known, name) {
			return fmt.Errorf("stats has no columns for the part %q", name)
		}
	}
	return nil
}

// nullTime is t in UTC, or NULL when it is zero.
func nullTime(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t.UTC()
}

// dateOf is t's UTC date, at midnight UTC.
func dateOf(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

// notNil keeps a nil list from becoming NULL in a NOT NULL column.
func notNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// counts keeps a nil map from becoming JSON null.
func counts(m map[string]int) map[string]int {
	if m == nil {
		return map[string]int{}
	}
	return m
}

// ---- Reading -------------------------------------------------------------

// lowerRepos is repos in lower case, without blanks or repeats, and at most
// MaxStatsRepos of them.
func lowerRepos(repos []string) ([]string, error) {
	out := make([]string, 0, len(repos))
	for _, r := range repos {
		if r = strings.ToLower(strings.TrimSpace(r)); r != "" && !slices.Contains(out, r) {
			out = append(out, r)
		}
	}
	if len(out) > MaxStatsRepos {
		return nil, fmt.Errorf("stats can be read for at most %d repositories at once: ask for fewer", MaxStatsRepos)
	}
	return out, nil
}

// readStats runs sql with args, scanning each row with scan, and refuses
// more than MaxStatsRows rows rather than returning a list cut short.
func readStats[T any](ctx context.Context, db *DB, sql string, args []any, scan func(pgx.CollectableRow) (T, error)) ([]T, error) {
	rows, err := db.pool.Query(ctx, sql+fmt.Sprintf(" LIMIT %d", MaxStatsRows+1), args...)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, scan)
	if err != nil {
		return nil, err
	}
	if len(out) > MaxStatsRows {
		return nil, ErrTooManyStats
	}
	return out, nil
}

// period is from and to as UTC dates, to inclusive.
func period(from, to time.Time) (time.Time, time.Time) { return dateOf(from), dateOf(to) }

// timeOf is t in UTC, or zero for NULL.
func timeOf(t *time.Time) time.Time {
	if t == nil {
		return time.Time{}
	}
	return t.UTC()
}

// StatsDays reads the whole repository's rows (Agent "", not an account)
// of repos' days from from to to (UTC dates, both included), ordered by
// repository (lower case) and day. Each agent's and account's rows are
// left out in the query, so they never count against MaxStatsRows here:
// StatsAgentDays reads those.
func (db *DB) StatsDays(ctx context.Context, repos []string, from, to time.Time) ([]StatsDay, error) {
	return db.statsDays(ctx, repos, from, to, `agent = '' AND NOT account`)
}

// StatsAgentDays reads each agent's and account's rows of repos' days from
// from to to (UTC dates, both included), ordered by repository (lower
// case), day and agent, with an agent's row before an account's of the
// same spelling. The whole repository's rows are left out.
func (db *DB) StatsAgentDays(ctx context.Context, repos []string, from, to time.Time) ([]StatsDay, error) {
	return db.statsDays(ctx, repos, from, to, `(agent <> '' OR account)`)
}

// statsDays reads stats_daily rows matching which, a fixed condition.
func (db *DB) statsDays(ctx context.Context, repos []string, from, to time.Time, which string) ([]StatsDay, error) {
	lr, err := lowerRepos(repos)
	if err != nil || len(lr) == 0 {
		return nil, err
	}
	f, t := period(from, to)
	return readStats(ctx, db, "SELECT "+strings.Join(dayCols, ", ")+` FROM stats_daily
		WHERE lower(repo) = ANY($1) AND day >= $2 AND day <= $3 AND `+which+` ORDER BY lower(repo), day, agent, account`,
		[]any{lr, f, t}, scanDay)
}

func scanDay(row pgx.CollectableRow) (StatsDay, error) {
	var d StatsDay
	n := len(dayParts)
	sec, starts, longest := make([]int64, n), make([]int, n), make([]int64, n)
	var ttm, tw []int32
	dest := []any{&d.Repo, &d.Day, &d.Agent, &d.Account}
	for i := range dayParts {
		dest = append(dest, &sec[i], &starts[i], &longest[i])
	}
	dest = append(dest, &d.MainBreaks, &d.MainRedSeconds, &d.MainRedSecondsAfterMerge, &d.ReviewerRuns, &d.ReviewerGapSeconds,
		&d.StartsHeldBudget, &d.StartsHeldLimit, &d.CommitsWithResults, &d.CommitsFailed, &d.TestsRuns, &d.TestsStopped,
		&d.TestsStoppedMinutes, &d.PRsReviewed, &d.PRsChangesAsked, &d.ChangesAsked, &d.TasksTaken, &d.TasksGivenBack,
		&d.TasksRanOut, &d.PRs, &d.Merged, &d.Reviews, &d.Runs, &d.RunsIdle, &d.RunsSilent,
		&d.TaskAsked, &ttm, &tw, &d.MayBeIncomplete, &d.ComputedAt)
	if err := row.Scan(dest...); err != nil {
		return d, err
	}
	d.Day, d.ComputedAt = dateOf(d.Day), d.ComputedAt.UTC()
	for i, name := range dayParts {
		if sec[i] != 0 || starts[i] != 0 || longest[i] != 0 {
			if d.Parts == nil {
				d.Parts = map[string]StatsDayPart{}
			}
			d.Parts[name] = StatsDayPart{Seconds: sec[i], Starts: starts[i], Longest: longest[i]}
		}
	}
	d.TimeToMerge, d.TestWait = histogram(ttm), histogram(tw)
	return d, nil
}

// histogram fills a stats.Histogram from a stored list (a shorter list
// leaves the rest 0; a longer one is cut).
func histogram(list []int32) stats.Histogram {
	var h stats.Histogram
	for i := 0; i < len(h) && i < len(list); i++ {
		h[i] = int(list[i])
	}
	return h
}

// StatsPulls reads repos' pull requests that ended from from to to (UTC
// dates, both included) and those still open, whenever they opened,
// ordered by repository (lower case), opened and number.
func (db *DB) StatsPulls(ctx context.Context, repos []string, from, to time.Time) ([]StatsPull, error) {
	lr, err := lowerRepos(repos)
	if err != nil || len(lr) == 0 {
		return nil, err
	}
	f, t := period(from, to)
	return readStats(ctx, db, "SELECT "+strings.Join(pullCols, ", ")+` FROM stats_pulls
		WHERE lower(repo) = ANY($1) AND (ended IS NULL OR (ended >= $2 AND ended < $3)) ORDER BY lower(repo), opened, pr`,
		[]any{lr, f, t.AddDate(0, 0, 1)}, scanPull)
}

func scanPull(row pgx.CollectableRow) (StatsPull, error) {
	var p StatsPull
	var ended *time.Time
	n := len(pullParts)
	sec, starts := make([]int64, n), make([]int, n)
	dest := []any{&p.Repo, &p.PR, &p.Task, &p.Agent, &p.Opened, &ended, &p.Outcome}
	for i := range pullParts {
		dest = append(dest, &sec[i], &starts[i])
	}
	dest = append(dest, &p.Reviewed, &p.ChangesAsked, &p.Commits, &p.CommitsWithResults, &p.CommitsFailed, &p.TestsStopped,
		&p.Redone, &p.Reopened, &p.BrokeMain, &p.ComputedAt)
	if err := row.Scan(dest...); err != nil {
		return p, err
	}
	p.Opened, p.Ended, p.ComputedAt = p.Opened.UTC(), timeOf(ended), p.ComputedAt.UTC()
	for i, name := range pullParts {
		if sec[i] != 0 || starts[i] != 0 {
			if p.Parts == nil {
				p.Parts = map[string]StatsPart{}
			}
			p.Parts[name] = StatsPart{Seconds: sec[i], Starts: starts[i]}
		}
	}
	return p, nil
}

// StatsTasks reads repos' task rounds that ended from from to to (UTC
// dates, both included) and those still open, ordered by repository (lower
// case), seen, task and round.
func (db *DB) StatsTasks(ctx context.Context, repos []string, from, to time.Time) ([]StatsTask, error) {
	lr, err := lowerRepos(repos)
	if err != nil || len(lr) == 0 {
		return nil, err
	}
	f, t := period(from, to)
	return readStats(ctx, db, "SELECT "+strings.Join(taskCols, ", ")+` FROM stats_tasks
		WHERE lower(repo) = ANY($1) AND (ended IS NULL OR (ended >= $2 AND ended < $3)) ORDER BY lower(repo), seen, task, round`,
		[]any{lr, f, t.AddDate(0, 0, 1)}, func(row pgx.CollectableRow) (StatsTask, error) {
			var k StatsTask
			var held, taken, ended *time.Time
			err := row.Scan(&k.Repo, &k.Task, &k.Round, &k.Seen, &held, &taken, &k.PR, &ended, &k.Outcome,
				&k.AgentSeconds, &k.FreeTaskSeconds, &k.Blockers, &k.ComputedAt)
			k.Seen, k.FirstHeld, k.Taken, k.Ended, k.ComputedAt = k.Seen.UTC(), timeOf(held), timeOf(taken), timeOf(ended), k.ComputedAt.UTC()
			return k, err
		})
}

// StatsFiles reads repos' files from from to to (UTC dates, both included),
// ordered by repository (lower case), day and path.
func (db *DB) StatsFiles(ctx context.Context, repos []string, from, to time.Time) ([]StatsFile, error) {
	lr, err := lowerRepos(repos)
	if err != nil || len(lr) == 0 {
		return nil, err
	}
	f, t := period(from, to)
	return readStats(ctx, db, "SELECT "+strings.Join(fileCols, ", ")+` FROM stats_files
		WHERE lower(repo) = ANY($1) AND day >= $2 AND day <= $3 ORDER BY lower(repo), day, path`,
		[]any{lr, f, t}, func(row pgx.CollectableRow) (StatsFile, error) {
			var x StatsFile
			err := row.Scan(&x.Repo, &x.Day, &x.Path, &x.MostOpen, &x.Pulls, &x.TasksWaited, &x.WaitedSeconds)
			x.Day = dateOf(x.Day)
			return x, err
		})
}

// StatsBlockers reads what repos' tasks waited on from from to to (UTC
// dates, both included), ordered by repository (lower case), day and
// blocker.
func (db *DB) StatsBlockers(ctx context.Context, repos []string, from, to time.Time) ([]StatsBlocker, error) {
	lr, err := lowerRepos(repos)
	if err != nil || len(lr) == 0 {
		return nil, err
	}
	f, t := period(from, to)
	return readStats(ctx, db, "SELECT "+strings.Join(blockerCols, ", ")+` FROM stats_blockers
		WHERE lower(repo) = ANY($1) AND day >= $2 AND day <= $3 ORDER BY lower(repo), day, blocker`,
		[]any{lr, f, t}, func(row pgx.CollectableRow) (StatsBlocker, error) {
			var x StatsBlocker
			err := row.Scan(&x.Repo, &x.Day, &x.Blocker, &x.TasksWaited, &x.WaitedSeconds)
			x.Day = dateOf(x.Day)
			return x, err
		})
}

// StatsBreaks reads repos' breaks of main that overlap from to to (UTC
// dates, both included): main started failing before the period ended, and
// passed again in it, after it, or not yet. Ordered by repository (lower
// case), when main started failing and pull request.
func (db *DB) StatsBreaks(ctx context.Context, repos []string, from, to time.Time) ([]StatsBreak, error) {
	lr, err := lowerRepos(repos)
	if err != nil || len(lr) == 0 {
		return nil, err
	}
	f, t := period(from, to)
	return readStats(ctx, db, "SELECT "+strings.Join(breakCols, ", ")+` FROM stats_breaks
		WHERE lower(repo) = ANY($1) AND failing_from < $3 AND (failing_to IS NULL OR failing_to >= $2)
		ORDER BY lower(repo), failing_from, pr`,
		[]any{lr, f, t.AddDate(0, 0, 1)}, func(row pgx.CollectableRow) (StatsBreak, error) {
			var x StatsBreak
			var to *time.Time
			err := row.Scan(&x.Repo, &x.PR, &x.MergeCommit, &x.FailingFrom, &to)
			x.FailingFrom, x.FailingTo = x.FailingFrom.UTC(), timeOf(to)
			return x, err
		})
}

// StatsHostReviews reads the reviews made on the code host in repos from
// from to to (UTC dates, both included), ordered by repository (lower
// case), day and account.
func (db *DB) StatsHostReviews(ctx context.Context, repos []string, from, to time.Time) ([]StatsHostReview, error) {
	lr, err := lowerRepos(repos)
	if err != nil || len(lr) == 0 {
		return nil, err
	}
	f, t := period(from, to)
	return readStats(ctx, db, "SELECT "+strings.Join(hostRevCols, ", ")+` FROM stats_host_reviews
		WHERE lower(repo) = ANY($1) AND day >= $2 AND day <= $3 ORDER BY lower(repo), day, account`,
		[]any{lr, f, t}, func(row pgx.CollectableRow) (StatsHostReview, error) {
			var x StatsHostReview
			err := row.Scan(&x.Repo, &x.Day, &x.Account, &x.Approved, &x.ChangesAsked, &x.ComputedAt)
			x.Day, x.ComputedAt = dateOf(x.Day), x.ComputedAt.UTC()
			return x, err
		})
}

// DeleteOldStatsHostReviews deletes the code host reviews kept longer than
// KeepStats, as DeleteOldStats does stats_daily's rows, and says how many
// went.
func (db *DB) DeleteOldStatsHostReviews(ctx context.Context, now time.Time) (int64, error) {
	tag, err := db.pool.Exec(ctx, `DELETE FROM stats_host_reviews WHERE day < $1`, dateOf(now.Add(-KeepStats)))
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// StatsRuns reads repos' agent runs (one query for all of them) that were
// going at any time since since: started since, ended since, or still
// running. Ordered by repository (lower case), when they started, then run.
func (db *DB) StatsRuns(ctx context.Context, repos []string, since time.Time) ([]StatsRun, error) {
	lr, err := lowerRepos(repos)
	if err != nil || len(lr) == 0 {
		return nil, err
	}
	return readStats(ctx, db, "SELECT "+strings.Join(runCols, ", ")+` FROM stats_runs
		WHERE lower(repo) = ANY($1) AND (started >= $2 OR ended IS NULL OR ended >= $2) ORDER BY lower(repo), started, run`,
		[]any{lr, since.UTC()}, func(row pgx.CollectableRow) (StatsRun, error) {
			var x StatsRun
			var ended *time.Time
			err := row.Scan(&x.Repo, &x.Run, &x.Agent, &x.Role, &x.Started, &ended, &x.DidSomething, &x.Answers, &x.ComputedAt)
			x.Started, x.Ended, x.ComputedAt = x.Started.UTC(), timeOf(ended), x.ComputedAt.UTC()
			return x, err
		})
}

// ---- Events for a refresh ------------------------------------------------

// statsEventsSQL reads one repository's events since a time ($2), plus
// every event of the pull requests ($3) and tasks ($4) given, whatever
// their age. The second and third parts repeat the partial indexes'
// conditions (a pull request number, a task that isn't empty) so
// events_repo_pr and events_repo_task serve them.
const statsEventsSQL = `SELECT id, at, repo, kind, agent, task, pr, detail FROM events
		WHERE lower(repo) = lower($1) AND at >= $2
	UNION
	SELECT id, at, repo, kind, agent, task, pr, detail FROM events
		WHERE lower(repo) = lower($1) AND pr <> 0 AND pr = ANY($3)
	UNION
	SELECT id, at, repo, kind, agent, task, pr, detail FROM events
		WHERE lower(repo) = lower($1) AND task <> '' AND task = ANY($4)
	ORDER BY at, id`

// StatsEvents reads repo's events since since, plus every event of the pull
// requests prs and tasks tasks whatever their age, each once, with its
// database ID, ordered by (at, id). At most MaxStatsRefs pull requests and
// MaxStatsRefs tasks, and MaxStatsRows events.
func (db *DB) StatsEvents(ctx context.Context, repo string, since time.Time, prs []int, tasks []string) ([]stats.Event, error) {
	if len(prs) > MaxStatsRefs || len(tasks) > MaxStatsRefs {
		return nil, fmt.Errorf("stats can read the events of at most %d pull requests and %d tasks at once: ask for fewer", MaxStatsRefs, MaxStatsRefs)
	}
	if prs == nil {
		prs = []int{}
	}
	return readStats(ctx, db, statsEventsSQL, []any{strings.TrimSpace(repo), since.UTC(), prs, notNil(tasks)}, scanStatsEvent)
}

// newestStatsEventsSQL reads repo's ($1) newest events at or after $2, at
// most $3 of them, in statsEventsSQL's order.
const newestStatsEventsSQL = `SELECT id, at, repo, kind, agent, task, pr, detail FROM (
		SELECT id, at, repo, kind, agent, task, pr, detail FROM events
		WHERE lower(repo) = lower($1) AND at >= $2
		ORDER BY at DESC, id DESC LIMIT $3) AS newest
	ORDER BY at, id`

// NewestStatsEvents reads repo's events since since as StatsEvents does, but
// the newest MaxStatsRows when there are more, where StatsEvents fails: for
// a reader that would rather have a shorter history than none.
func (db *DB) NewestStatsEvents(ctx context.Context, repo string, since time.Time) ([]stats.Event, error) {
	return readStats(ctx, db, newestStatsEventsSQL, []any{strings.TrimSpace(repo), since.UTC(), MaxStatsRows}, scanStatsEvent)
}

// statsEventsBetweenSQL reads repo's ($1) events at or after $2 and
// before $3, plus every event before $3 of the pull requests ($4) and tasks
// ($5) given, whatever their age. Each part has its upper bound, so a past
// period reads none of the events after it; the pull request and task
// parts repeat the partial indexes' conditions as statsEventsSQL does.
const statsEventsBetweenSQL = `SELECT id, at, repo, kind, agent, task, pr, detail FROM events
		WHERE lower(repo) = lower($1) AND at >= $2 AND at < $3
	UNION
	SELECT id, at, repo, kind, agent, task, pr, detail FROM events
		WHERE lower(repo) = lower($1) AND pr <> 0 AND pr = ANY($4) AND at < $3
	UNION
	SELECT id, at, repo, kind, agent, task, pr, detail FROM events
		WHERE lower(repo) = lower($1) AND task <> '' AND task = ANY($5) AND at < $3
	ORDER BY at, id`

// StatsEventsBetween reads repo's events in [from, to), plus every event
// before to of the pull requests prs and tasks tasks whatever their age,
// each once, with its database ID, ordered by (at, id): nothing at or after
// to is read, so a past period counts only its own events against
// MaxStatsRows. from may equal to, to read only the pull requests' and
// tasks' events before to. Both must be set, with to not before from. At
// most MaxStatsRefs pull requests and MaxStatsRefs tasks, and MaxStatsRows
// events.
func (db *DB) StatsEventsBetween(ctx context.Context, repo string, from, to time.Time, prs []int, tasks []string) ([]stats.Event, error) {
	if from.IsZero() || to.IsZero() || to.Before(from) {
		return nil, fmt.Errorf("the events need a period with a start not after its end: got %v to %v", from, to)
	}
	if len(prs) > MaxStatsRefs || len(tasks) > MaxStatsRefs {
		return nil, fmt.Errorf("stats can read the events of at most %d pull requests and %d tasks at once: ask for fewer", MaxStatsRefs, MaxStatsRefs)
	}
	if prs == nil {
		prs = []int{}
	}
	return readStats(ctx, db, statsEventsBetweenSQL, []any{strings.TrimSpace(repo), from.UTC(), to.UTC(), prs, notNil(tasks)}, scanStatsEvent)
}

// scanStatsEvent reads one row of statsEventsSQL or statsEventsBetweenSQL.
func scanStatsEvent(row pgx.CollectableRow) (stats.Event, error) {
	var e stats.Event
	err := row.Scan(&e.ID, &e.At, &e.Repo, &e.Kind, &e.Agent, &e.Task, &e.PR, &e.Detail)
	e.At = e.At.UTC()
	return e, err
}

// preventedCountsSQL counts repo's ($1) events of the kinds $4 at or
// after $2 and before $3, grouped by kind and detail (trimmed, lower
// case), with the number of different tasks each group names. The range on
// at is read through an index (events_repo_at or events_at), so only the
// period's rows are read.
const preventedCountsSQL = `SELECT kind, lower(btrim(detail, E' \t\n\r\v\f')) AS d, count(*),
		count(DISTINCT task) FILTER (WHERE task <> '')
	FROM events
	WHERE lower(repo) = lower($1) AND at >= $2 AND at < $3 AND kind = ANY($4)
	GROUP BY kind, d
	ORDER BY kind, d`

// PreventedCounts counts repo's events in [from, to) that "What Mergepace
// prevented" reads (stats.PreventedKinds), grouped in the database by kind
// and detail: one row per group rather than one per event, however many
// events the period has. Both ends must be set, to after from.
func (db *DB) PreventedCounts(ctx context.Context, repo string, from, to time.Time) ([]stats.PreventedGroup, error) {
	if from.IsZero() || to.IsZero() || !to.After(from) {
		return nil, fmt.Errorf("the counts need a period with a start before its end: got %v to %v", from, to)
	}
	return readStats(ctx, db, preventedCountsSQL, []any{strings.TrimSpace(repo), from.UTC(), to.UTC(), stats.PreventedKinds},
		func(row pgx.CollectableRow) (stats.PreventedGroup, error) {
			var g stats.PreventedGroup
			var n, tasks int64
			err := row.Scan(&g.Kind, &g.Detail, &n, &tasks)
			g.Events, g.Tasks = int(n), int(tasks)
			return g, err
		})
}

// EventRepos lists the repositories with events since since, each once (in
// the spelling of one of its events), ordered by name ignoring case, at
// most MaxStatsRepos. The stats worker reads it to know which repositories
// are active.
func (db *DB) EventRepos(ctx context.Context, since time.Time) ([]string, error) {
	// readStats adds its own row limit, so the cap on repositories is applied here.
	repos, err := readStats(ctx, db, `SELECT min(repo) FROM events WHERE at >= $1 GROUP BY lower(repo) ORDER BY lower(repo)`,
		[]any{since.UTC()},
		func(row pgx.CollectableRow) (string, error) {
			var repo string
			err := row.Scan(&repo)
			return repo, err
		})
	if err != nil {
		return nil, err
	}
	if len(repos) > MaxStatsRepos {
		repos = repos[:MaxStatsRepos]
	}
	return repos, nil
}

// ---- The refresh lock ----------------------------------------------------

// StatsLockKey is the advisory lock key of repo's stats refresh: a hash of
// the lower-case name, apart from the dispatcher's (RepoLockKey).
func StatsLockKey(repo string) int64 {
	h := fnv.New64a()
	h.Write([]byte("mergepace stats " + strings.ToLower(strings.TrimSpace(repo))))
	return int64(h.Sum64())
}

// TryStatsLock takes repo's stats refresh lock without waiting
// (pg_try_advisory_lock), held on one connection until release is called;
// calling release again does nothing. ok is false when another refresh
// holds it, in this server copy or another one, or when the database
// can't be reached: either way the refresh is skipped and tried again on
// the next tick.
//
// The lock lives on the connection the dispatcher's repository locks use
// (repoLocks in dispatch.go), so locks never take the pool's connections.
// That also means they share its fate: if the unlock fails, the connection
// is closed, and PostgreSQL lets go of every lock on it, the dispatcher's
// repository locks too (RepoLock.Held then says so), as it does when a
// RepoLock's unlock fails.
//
// Like TryRepoLock, every database call has a time limit (lockTimeout) and
// none uses ctx as is: cancelling a query closes its connection, which
// would drop every other lock on it.
func (db *DB) TryStatsLock(ctx context.Context, repo string) (release func(), ok bool) {
	lock, ok, err := db.tryLock(ctx, StatsLockKey(repo))
	if err != nil || !ok {
		return nil, false
	}
	return lock.Unlock, true
}
