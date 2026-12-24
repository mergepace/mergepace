package main

// The stats worker's database side: it maps the rows internal/stats
// computes onto internal/store's rows (internal/stats can't import the
// store). Design: docs/design/stats/README.md ("Computed in the
// background").

import (
	"context"
	"log/slog"
	"math"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/orglimits"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/store"
	mpusage "github.com/mergepace/mergepace/internal/usage"
	"github.com/mergepace/mergepace/internal/web"
)

// statsDB is the stats.WorkerStore of the persister's database. Each call
// uses the database when it is connected and fails with web-neutral
// plain words when it isn't; the worker tries again on its next tick.
type statsDB struct{ db func() *store.DB }

var _ stats.WorkerStore = statsDB{}
var _ stats.HistoryStore = statsDB{}
var _ stats.OverlongStore = statsDB{}

func (s statsDB) get() (*store.DB, error) {
	if db := s.db(); db != nil {
		return db, nil
	}
	return nil, errNoStatsDB
}

type statsError string

func (e statsError) Error() string { return string(e) }

const errNoStatsDB = statsError("the database isn't connected yet; stats will be computed when it is")

func (s statsDB) EventRepos(ctx context.Context, since time.Time) ([]string, error) {
	db, err := s.get()
	if err != nil {
		return nil, err
	}
	return db.EventRepos(ctx, since)
}

func (s statsDB) Events(ctx context.Context, repo string, since time.Time, prs []int, tasks []string) ([]stats.Event, error) {
	db, err := s.get()
	if err != nil {
		return nil, err
	}
	return db.StatsEvents(ctx, repo, since, prs, tasks)
}

// spanOf is read on the database get gives, for repo between from and to.
func spanOf[T any](get func() (*store.DB, error), read func(*store.DB, context.Context, string, time.Time, time.Time) ([]T, error), ctx context.Context, repo string, from, to time.Time) ([]T, error) {
	db, err := get()
	if err != nil {
		return nil, err
	}
	return read(db, ctx, repo, from, to)
}

var _ stats.MainStore = statsDB{}

// MainEvents gives the worker the times the tests on main failed and passed.
func (s statsDB) MainEvents(ctx context.Context, repo string, from, to time.Time) ([]events.Event, error) {
	return spanOf(s.get, (*store.DB).MainEvents, ctx, repo, from, to)
}

var _ stats.MainDayStore = statsDB{}

// SaveMainDays corrects the main numbers of days already saved.
func (s statsDB) SaveMainDays(ctx context.Context, repo string, days []stats.Day, breaks []stats.Break) error {
	db, err := s.get()
	if err != nil {
		return err
	}
	rows := statsRows(stats.Rows{Repo: repo, Days: days, Breaks: breaks})
	return db.SaveMainDays(ctx, repo, rows.Days, rows.Breaks)
}

// PauseEvents gives the worker the events that tell when nothing could
// merge, so time to merge leaves those hours out (#5623).
func (s statsDB) PauseEvents(ctx context.Context, repo string, from, to time.Time) ([]events.Event, error) {
	return spanOf(s.get, (*store.DB).PauseEvents, ctx, repo, from, to)
}

// LevelPausePeriods gives the worker the periods the repository's project or
// organization was paused, so time to merge leaves those hours out like the
// pace does (#5727).
func (s statsDB) LevelPausePeriods(ctx context.Context, repo string, from, to time.Time) ([]events.StopPeriod, error) {
	return spanOf(s.get, (*store.DB).LevelPausePeriods, ctx, repo, from, to)
}

func (s statsDB) Save(ctx context.Context, rows stats.Rows) error {
	db, err := s.get()
	if err != nil {
		return err
	}
	return db.SaveStats(ctx, rows.Repo, statsRows(rows))
}

// DeleteBefore deletes repo's saved rows from before since (an older
// repository's with the same name).
func (s statsDB) DeleteBefore(ctx context.Context, repo string, since time.Time) error {
	db, err := s.get()
	if err != nil {
		return err
	}
	return db.DeleteStatsBefore(ctx, repo, since)
}

// OverlongPulls lists repo's saved pull requests with a part longer than max.
func (s statsDB) OverlongPulls(ctx context.Context, repo string, max time.Duration) ([]int, error) {
	db, err := s.get()
	if err != nil {
		return nil, err
	}
	return db.StatsPullsOverlong(ctx, repo, max)
}

// Marks gives the worker what earlier refreshes saved: the days marked
// may-be-incomplete and when each unknown_end pull request was noticed.
func (s statsDB) Marks(ctx context.Context, repo string, since time.Time) ([]time.Time, map[int]time.Time, error) {
	db, err := s.get()
	if err != nil {
		return nil, nil, err
	}
	to := since.Add(stats.Recent + 24*time.Hour)
	days, err := db.StatsDays(ctx, []string{repo}, since, to)
	if err != nil {
		return nil, nil, err
	}
	var marked []time.Time
	for _, d := range days {
		if d.MayBeIncomplete {
			marked = append(marked, d.Day)
		}
	}
	pulls, err := db.StatsPulls(ctx, []string{repo}, since, to)
	if err != nil {
		return nil, nil, err
	}
	noticed := map[int]time.Time{}
	for _, p := range pulls {
		if p.Outcome == stats.OutcomeUnknownEnd && !p.Ended.IsZero() {
			noticed[p.PR] = p.Ended
		}
	}
	return marked, noticed, nil
}

func (s statsDB) TryLock(ctx context.Context, repo string) (func(), bool) {
	db, err := s.get()
	if err != nil {
		return nil, false
	}
	return db.TryStatsLock(ctx, repo)
}

func (s statsDB) DeleteOld(ctx context.Context, now time.Time) error {
	db, err := s.get()
	if err != nil {
		return err
	}
	if _, err = db.DeleteOldStats(ctx, now); err != nil {
		return err
	}
	if _, err = db.DeleteOldSuggestionTicks(ctx, now); err != nil {
		return err
	}
	_, err = db.DeleteOldStatsHostReviews(ctx, now)
	return err
}

var _ stats.AutoStore = statsDB{}

// HeldOn saves the ticks the auto suggestions held on (store.DB
// SaveSuggestionTicks), so the two ticks stats.Decide needs survive a
// restart and count across server copies.
func (s statsDB) HeldOn(ctx context.Context, repo string, held []stats.AutoKey, now time.Time) (map[stats.AutoKey]stats.AutoSeen, error) {
	db, err := s.get()
	if err != nil {
		return nil, err
	}
	keys := make([]store.SuggestionKey, len(held))
	for i, k := range held {
		keys[i] = store.SuggestionKey{Rule: k.Rule, Target: k.Target}
	}
	saved, err := db.SaveSuggestionTicks(ctx, repo, keys, now)
	if err != nil {
		return nil, err
	}
	return autoSeen(saved), nil
}

// autoSeen is the saved ticks as the worker reads them: when each first
// held in this run of ticks, then its last tick.
func autoSeen(saved map[store.SuggestionKey]store.SuggestionSeen) map[stats.AutoKey]stats.AutoSeen {
	out := make(map[stats.AutoKey]stats.AutoSeen, len(saved))
	for k, v := range saved {
		seen := []time.Time{v.LastSeen}
		if v.HeldSince.Before(v.LastSeen) {
			seen = []time.Time{v.HeldSince, v.LastSeen}
		}
		out[stats.AutoKey{Rule: k.Rule, Target: k.Target}] = stats.AutoSeen{Seen: seen, Applied: v.Applied}
	}
	return out
}

// statsUsageDB is the stats.UsageStore of the persister's database: it
// reads a repository's starts, launcher tiers and usage reports, and writes
// the rolled-up usage rows (design: docs/design/usage, "3. Evaluate").
type statsUsageDB struct {
	statsDB
	// count is how the repository's runs count in usage budgets
	// (web.Server.BudgetCountFor); nil ends no run's reservations.
	count func(ctx context.Context, repo string) (*store.BudgetCount, error)
}

var _ stats.UsageStore = statsUsageDB{}
var _ stats.RunEndStore = statsUsageDB{}

// EndRuns ends the reservations of runs that never reported
// (stats.RunEndStore): each gets an assumed row in the budgets of the
// repository's chain, and its reservations are released (store.DB.EndRuns).
// Without the budgets' settings (they can't be read) nothing ends: the
// next refresh tries again, and the reservations keep counting meanwhile.
func (s statsUsageDB) EndRuns(ctx context.Context, repo string, ends []stats.RunEnd, now time.Time) error {
	if s.count == nil {
		return nil
	}
	db, err := s.get()
	if err != nil {
		return err
	}
	count, err := s.count(ctx, repo)
	if err != nil {
		return err
	}
	list := make([]store.RunEnd, 0, len(ends))
	for _, e := range ends {
		list = append(list, store.RunEnd{StartID: e.StartID, NeverCalled: e.NeverCalled})
	}
	_, err = db.EndRuns(ctx, repo, list, count, now)
	return err
}

// Starts reads repo's launcher starts made since since, for the runs
// numbers (stats.Worker.Starts): without them every call of a run
// Mergepace started (its agent name ends with the start ID) counts
// nowhere, so no such run, reviewer runs included, is counted (#3222).
// It reads every start of the window (store.DB.StatsStarts), not only
// RecentStarts' newest 1,000 (#3316).
func (s statsDB) Starts(ctx context.Context, repo string, since time.Time) ([]stats.StartInfo, error) {
	db, err := s.get()
	if err != nil {
		return nil, err
	}
	starts, err := db.StatsStarts(ctx, repo, since)
	if err != nil {
		return nil, err
	}
	return statsStarts(starts), nil
}

// statsStarts maps launcher starts to the stats worker's. Starts the
// launcher refused (limited or failed) started no run, so they aren't
// runs (nor silent ones). A role other than builder or reviewer is left
// "", for the stats to read from what the run did.
func statsStarts(starts []launcher.Start) []stats.StartInfo {
	out := make([]stats.StartInfo, 0, len(starts))
	for _, st := range starts {
		if st.Result == launcher.ResultLimited || st.Result == launcher.ResultFailed {
			continue
		}
		si := stats.StartInfo{ID: st.ID, Repo: st.Repo, PR: st.PR, Task: st.Task, Started: st.At, CalledIn: st.CalledIn}
		switch st.Role {
		case launcher.RoleBuilder:
			si.Role = stats.RoleBuilder
		case launcher.RoleReviewer:
			si.Role = stats.RoleReviewer
		}
		out = append(out, si)
	}
	return out
}

// UsageInputs reads repo's starts made since since, their launchers' tiers
// and the reports received from then on.
func (s statsUsageDB) UsageInputs(ctx context.Context, repo string, since time.Time) (stats.UsageInputs, error) {
	db, err := s.get()
	if err != nil {
		return stats.UsageInputs{}, err
	}
	starts, err := db.StatsStarts(ctx, repo, since)
	if err != nil {
		return stats.UsageInputs{}, err
	}
	launchers, err := db.RepoLaunchers(ctx, repo)
	if err != nil {
		return stats.UsageInputs{}, err
	}
	launcherTier := map[string]string{}
	for _, l := range launchers {
		launcherTier[l.ID] = l.Tier
	}
	now := time.Now().UTC()
	reports, err := db.UsageReports(ctx, repo, since, now.Add(time.Hour))
	if err != nil {
		return stats.UsageInputs{}, err
	}
	// The events of the last 30 days, for the reviews later wrong: the
	// worker's own are the last 48 hours. A busy repository can have more
	// than one read returns: then the newest that fit, so its usage is
	// still saved (the caller holds the repository's lock).
	wider, err := db.NewestStatsEvents(ctx, repo, now.Add(-stats.ReviewWrongWindow))
	if err != nil {
		return stats.UsageInputs{}, err
	}
	in := stats.UsageInputs{Tiers: map[string]string{}, TaskTiers: stats.TaskTiersFrom(wider), Wider: wider}
	for _, st := range starts {
		u := mpusage.Start{ID: st.ID, Repo: st.Repo, PR: st.PR, Task: st.Task, Started: st.At, CalledIn: st.CalledIn, Ended: st.Ended, Fire: string(st.Result)}
		switch st.Role {
		case launcher.RoleBuilder:
			u.Role = mpusage.RoleBuilder
		case launcher.RoleReviewer:
			u.Role = mpusage.RoleReviewer
		}
		in.Starts = append(in.Starts, u)
		in.Tiers[strings.ToLower(st.ID)] = launcherTier[st.LauncherID]
	}
	for _, r := range reports {
		in.Reports = append(in.Reports, mpusage.StoredReport{Report: r.Report, ReceivedAt: r.ReceivedAt})
	}
	return in, nil
}

// SaveUsage replaces repo's usage rows for the period rows covers.
func (s statsUsageDB) SaveUsage(ctx context.Context, rows stats.UsageRows) error {
	db, err := s.get()
	if err != nil {
		return err
	}
	return db.ReplaceUsageRollups(ctx, rows.Repo, rows.From, rows.To, usageRollups(rows))
}

// usageRollups maps one refresh's usage rows to the store's.
func usageRollups(r stats.UsageRows) store.UsageRollups {
	var out store.UsageRollups
	for _, x := range r.Runs {
		out.Runs = append(out.Runs, store.UsageRun{
			Repo: r.Repo, Run: x.Run, Agent: x.Agent, Role: x.Role, Tier: x.Tier, Started: x.Started, Ended: x.Ended,
			SetupSeconds: x.Setup, WorkingSeconds: x.Working, TestsSeconds: x.Tests, Tokens: x.Tokens, Usage: x.Usage,
			Cost: x.Cost, Status: x.Status, EndReason: x.EndReason, Steps: x.Steps, Tasks: x.Tasks, PRs: x.PRs, ComputedAt: r.To,
		})
	}
	for _, x := range r.Tasks {
		out.Tasks = append(out.Tasks, store.UsageTask{
			Repo: r.Repo, Task: x.Task, Round: x.Round, Taken: x.Taken, Ended: x.Ended, Usage: x.Usage, Seconds: x.Seconds,
			ReviewRounds: x.ReviewRounds, SetAside: x.SetAside, Reverted: x.Reverted, Bugs: x.Bugs, Tier: x.Tier, ComputedAt: r.To,
		})
	}
	for _, x := range r.Days {
		out.Days = append(out.Days, store.UsageDay{
			Repo: r.Repo, Day: x.Day, Agent: x.Agent, Role: x.Role, Tier: x.Tier, Model: x.Model, Usage: x.Usage, Tokens: x.Tokens,
			RunsReported: x.RunsReported, RunsNotKnown: x.RunsNotKnown, ThrownAway: x.ThrownAway, Holds: x.Holds, ComputedAt: r.To,
		})
	}
	for _, x := range r.Pulls {
		out.Pulls = append(out.Pulls, store.UsagePull{PR: x.PR, Usage: x.Usage, ReviewUsage: x.ReviewUsage, ReviewRounds: x.ReviewRounds})
	}
	return out
}

var _ stats.EstimateStore = statsUsageDB{}

// SaveUsageShown is SaveUsage with each task round's area, size and the
// estimate shown when it was handed out (shown) on its usage_tasks row, so
// actual vs estimate is stored with the round (design: docs/design/usage,
// "Learning and accuracy").
func (s statsUsageDB) SaveUsageShown(ctx context.Context, rows stats.UsageRows, shown []stats.TaskShown) error {
	db, err := s.get()
	if err != nil {
		return err
	}
	return db.ReplaceUsageRollups(ctx, rows.Repo, rows.From, rows.To, withShown(usageRollups(rows), shown))
}

// withShown puts each round's shown area, size and estimate on its row
// (matched by task, any case, and round).
func withShown(out store.UsageRollups, shown []stats.TaskShown) store.UsageRollups {
	type key struct {
		task  string
		round int
	}
	by := map[key]stats.TaskShown{}
	for _, sh := range shown {
		by[key{strings.ToLower(strings.TrimSpace(sh.Task)), sh.Round}] = sh
	}
	for i := range out.Tasks {
		t := &out.Tasks[i]
		sh, ok := by[key{strings.ToLower(strings.TrimSpace(t.Task)), t.Round}]
		if !ok {
			continue
		}
		t.Area, t.Size = sh.Area, sh.Size
		if e := sh.Estimate; e != nil {
			median, low, high := float64(e.Median), float64(e.Low), float64(e.High)
			t.EstimateMedian, t.EstimateLow, t.EstimateHigh = &median, &low, &high
			t.EstimateConfidence, t.EstimateGroup = e.Confidence, e.Group
		}
	}
	return out
}

// TaskSamples reads repo's task rounds taken from since on, newest first,
// for its estimates.
func (s statsUsageDB) TaskSamples(ctx context.Context, repo string, since time.Time) ([]stats.TaskSample, error) {
	db, err := s.get()
	if err != nil {
		return nil, err
	}
	rows, err := db.UsageTaskSamples(ctx, repo, since, 0)
	if err != nil {
		return nil, err
	}
	return taskSamples(rows), nil
}

// taskSamples maps stored task rounds to the stats worker's samples.
func taskSamples(rows []store.UsageTask) []stats.TaskSample {
	out := make([]stats.TaskSample, 0, len(rows))
	for _, k := range rows {
		out = append(out, stats.TaskSample{Repo: k.Repo, Task: k.Task, Round: k.Round, Taken: k.Taken, Tier: k.Tier, Area: k.Area, Size: k.Size,
			Usage: k.Usage, Merged: k.Seconds != nil})
	}
	return out
}

var _ stats.GroupSampleStore = statsUsageDB{}

// GroupSamples reads the task rounds taken from since on of repo's
// project's repositories (none when it is in no project) and of its
// organization's (its owner's), newest first, each read capped by the
// store (store.MaxUsageSamples), for the estimates of groups 4 and 5.
func (s statsUsageDB) GroupSamples(ctx context.Context, repo string, since time.Time) (project, org []stats.TaskSample, err error) {
	db, err := s.get()
	if err != nil {
		return nil, nil, err
	}
	p, err := db.UsageProjectTaskSamples(ctx, repo, since, 0)
	if err != nil {
		return nil, nil, err
	}
	owner := orglimits.OrgOf(repo)
	if owner == "" {
		return taskSamples(p), nil, nil // a name with no owner: no organization to read
	}
	o, err := db.UsageOrgTaskSamples(ctx, owner, since, 0)
	if err != nil {
		return nil, nil, err
	}
	return taskSamples(p), taskSamples(o), nil
}

// SaveEstimates replaces repo's estimates with list.
func (s statsUsageDB) SaveEstimates(ctx context.Context, repo string, list []stats.EstimateRow, now time.Time) error {
	db, err := s.get()
	if err != nil {
		return err
	}
	rows := make([]store.UsageEstimate, 0, len(list))
	for _, x := range list {
		e := x.Estimate
		rows = append(rows, store.UsageEstimate{Repo: repo, Role: x.Role, Tier: x.Tier, Group: x.Group, Area: x.Area, Size: x.Size,
			Samples: e.Samples, P20: float64(e.Low), P50: float64(e.Median), P80: float64(e.High), Confidence: e.Confidence, Updated: now})
	}
	return db.ReplaceUsageEstimates(ctx, repo, rows)
}

// routerEstimates reads a repository's stored estimates for the router
// (route.Router.Estimates), so each task handed out carries its own.
func routerEstimates(db func() *store.DB) func(ctx context.Context, repo string) ([]stats.EstimateRow, error) {
	return func(ctx context.Context, repo string) ([]stats.EstimateRow, error) {
		d, err := statsDB{db}.get()
		if err != nil {
			return nil, err
		}
		rows, err := d.UsageEstimates(ctx, []string{repo})
		if err != nil {
			return nil, err
		}
		out := make([]stats.EstimateRow, 0, len(rows))
		for _, x := range rows {
			out = append(out, stats.EstimateRow{Role: x.Role, Tier: x.Tier, Group: x.Group, Area: x.Area, Size: x.Size,
				Estimate: mpusage.Estimate{Median: int64(math.Round(x.P50)), Low: int64(math.Round(x.P20)), High: int64(math.Round(x.P80)),
					Samples: x.Samples, Group: x.Group, Confidence: x.Confidence}})
		}
		return out, nil
	}
}

func secs(f float64) int64 { return int64(math.Round(f)) }

// computeFrom is the first day stats.Compute keeps per agent rows and code
// host reviews from, worked out exactly as Compute does: the UTC date of now
// (whatever time zone it is in), minus one. The delete must start on that
// same day: an earlier day would be deleted and never written again, a later
// one would get a day's rows added twice.
func computeFrom(now time.Time) time.Time {
	u := now.UTC()
	return time.Date(u.Year(), u.Month(), u.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, -1)
}

// statsRows maps one refresh's rows to the store's.
func statsRows(r stats.Rows) store.StatsRows {
	// A refresh recomputes today and yesterday (stats.Compute): their per
	// agent rows and code host reviews are replaced, not added to. Rows
	// with no refresh time replace nothing.
	var out store.StatsRows
	if !r.Now.IsZero() {
		out.ReplaceFrom = computeFrom(r.Now)
	}
	for _, d := range r.Days {
		sd := store.StatsDay{
			Repo: d.Repo, Day: d.Date, Parts: map[string]store.StatsDayPart{},
			MainBreaks: d.MainBreaks, MainRedSeconds: secs(d.MainRedSeconds), MainRedSecondsAfterMerge: secs(d.MainRedSecondsAfterMerge),
			CommitsWithResults: d.CommitsWithResults, CommitsFailed: d.CommitsFailed,
			TestsRuns: d.TestsRuns, TestsStopped: d.TestsStopped, TestsStoppedMinutes: secs(d.TestsStoppedMinutes),
			PRsReviewed: d.PRsReviewed, PRsChangesAsked: d.PRsChangesAsked, ChangesAsked: d.ChangesAsked,
			TasksTaken: d.TasksTaken, TasksGivenBack: d.TasksGivenBack, TasksRanOut: d.TasksRanOut,
			TimeToMerge: d.TimeToMerge, TestWait: d.TestWait, ComputedAt: r.Now,
		}
		for name := range d.Seconds {
			sd.Parts[name] = store.StatsDayPart{}
		}
		for name := range d.Started {
			sd.Parts[name] = store.StatsDayPart{}
		}
		for name := range d.Longest {
			sd.Parts[name] = store.StatsDayPart{}
		}
		for name := range sd.Parts {
			sd.Parts[name] = store.StatsDayPart{Seconds: secs(d.Seconds[name]), Starts: d.Started[name], Longest: secs(d.Longest[name])}
		}
		if p := d.ReviewPeopleDefault; p.Seconds != 0 || p.Started != 0 || p.Longest != 0 {
			sd.Parts[store.PartReviewPeopleDefault] = store.StatsDayPart{Seconds: secs(p.Seconds), Starts: p.Started, Longest: secs(p.Longest)}
		}
		setRuns(&sd, d.RunCounts)
		out.Days = append(out.Days, sd)
	}
	for i := range out.Days {
		for _, d := range r.Incomplete {
			if d.Equal(out.Days[i].Day) {
				out.Days[i].MayBeIncomplete = true
			}
		}
	}
	out.Days = append(out.Days, agentDays(r)...)
	for _, h := range r.HostReviews {
		out.HostReviews = append(out.HostReviews, store.StatsHostReview{
			Repo: h.Repo, Day: h.Date, Account: h.Account, Approved: h.Approved, ChangesAsked: h.ChangesAsked, ComputedAt: r.Now,
		})
	}
	for _, p := range r.Pulls {
		sp := store.StatsPull{
			Repo: p.Repo, PR: p.PR, Task: p.Task, Agent: p.Agent, Opened: p.Opened, Ended: p.Ended, Outcome: p.Outcome,
			Parts: map[string]store.StatsPart{}, ChangesAsked: p.ChangesAsked, Commits: p.Commits,
			CommitsWithResults: p.CommitsWithResults, CommitsFailed: p.CommitsFailed, TestsStopped: p.TestsStopped,
			Redone: p.Redone, Reopened: p.Reopened, BrokeMain: p.BrokeMain, ComputedAt: r.Now,
		}
		if p.Reviewed {
			sp.Reviewed = 1
		}
		for name, sec := range p.Seconds {
			sp.Parts[name] = store.StatsPart{Seconds: secs(sec), Starts: p.Started[name]}
		}
		for name, n := range p.Started {
			if _, ok := sp.Parts[name]; !ok {
				sp.Parts[name] = store.StatsPart{Starts: n}
			}
		}
		out.Pulls = append(out.Pulls, sp)
	}
	for _, t := range r.Tasks {
		out.Tasks = append(out.Tasks, store.StatsTask{
			Repo: t.Repo, Task: t.Task, Round: t.Round, Seen: t.Seen, FirstHeld: t.FirstHeld, Taken: t.Taken, PR: t.PR,
			Ended: t.Ended, Outcome: t.Outcome, AgentSeconds: secs(t.Agent), FreeTaskSeconds: secs(t.FreeTask),
			Blockers: blockerNames(t.Blockers), ComputedAt: r.Now,
		})
	}
	for _, f := range r.Files {
		out.Files = append(out.Files, store.StatsFile{
			Repo: f.Repo, Day: f.Date, Path: f.Path, MostOpen: f.MostAtOnce, Pulls: f.Pulls, TasksWaited: f.Tasks, WaitedSeconds: secs(f.Seconds),
		})
	}
	for _, b := range r.Blockers {
		out.Blockers = append(out.Blockers, store.StatsBlocker{
			Repo: b.Repo, Day: b.Date, Blocker: blockerName(b.Kind, b.Ref), TasksWaited: b.Tasks, WaitedSeconds: secs(b.Seconds),
		})
	}
	for _, b := range r.Breaks {
		out.Breaks = append(out.Breaks, store.StatsBreak{Repo: b.Repo, PR: b.PR, MergeCommit: b.Commit, FailingFrom: b.From, FailingTo: b.To})
	}
	return out
}

// setRuns puts c on d's runs columns.
func setRuns(d *store.StatsDay, c stats.RunCounts) {
	d.Runs, d.RunsIdle, d.RunsSilent = c.Runs, c.RunsIdle, c.RunsSilent
	d.ReviewerRuns, d.ReviewerGapSeconds = c.ReviewerRuns, secs(c.ReviewerGapSeconds)
}

// agentDays is r's per agent rows of stats_daily: each agent's numbers
// (r.Agents) and runs (r.AgentRuns) on one row per agent and day, and the
// accounts' rows apart. Both lists group agents by their stable name, so
// one agent's start IDs are already one row.
func agentDays(r stats.Rows) []store.StatsDay {
	type key struct {
		agent   string
		account bool
		day     time.Time
	}
	var out []store.StatsDay
	at := map[key]int{}
	get := func(repo, agent string, account bool, day time.Time) *store.StatsDay {
		k := key{agent, account, day.UTC()}
		i, ok := at[k]
		if !ok {
			i = len(out)
			at[k] = i
			out = append(out, store.StatsDay{Repo: repo, Day: day, Agent: agent, Account: account, ComputedAt: r.Now})
		}
		return &out[i]
	}
	for _, a := range r.Agents {
		if a.Agent == "" {
			continue // the whole repository's row is in r.Days
		}
		d := get(a.Repo, a.Agent, a.Account, a.Date)
		d.TasksTaken, d.TasksGivenBack = a.TasksTaken, a.TasksGivenBack
		d.PRs, d.Merged, d.ChangesAsked, d.TimeToMerge = a.PRs, a.Merged, a.ChangesAsked, a.TimeToMerge
		d.Reviews = a.Reviews
	}
	for _, a := range r.AgentRuns {
		if a.Agent == "" {
			continue
		}
		setRuns(get(a.Repo, a.Agent, false, a.Date), a.RunCounts)
	}
	return out
}

// blockerName writes a blocker as stats_blockers keeps it: #44 for a task,
// pr:44 for a pull request.
func blockerName(kind, ref string) string {
	ref = strings.ToLower(strings.TrimSpace(ref))
	if kind == "files" {
		return "pr:" + strings.TrimPrefix(ref, "#")
	}
	return ref
}

// blockerNames converts a task's blockers, written "files #12" or
// "after #44", the same way.
func blockerNames(list []string) []string {
	out := make([]string, 0, len(list))
	for _, b := range list {
		kind, ref, _ := strings.Cut(b, " ")
		out = append(out, blockerName(kind, ref))
	}
	return out
}

// suggestApplyDB is the database applying auto suggestions saves to
// (web.SuggestApplyStore), nil while it isn't connected.
func suggestApplyDB(db func() *store.DB) func() web.SuggestApplyStore {
	return func() web.SuggestApplyStore {
		if d := db(); d != nil {
			return d
		}
		return nil
	}
}

// newStatsWorker is the stats worker for a server with a database (docs:
// "Computed in the background"). It owns the timer that also re-reads the
// stored 7-day reports (refreshReplays, run every 5 minutes), so there is
// one loop. A merge or a close kicks a refresh of that repository.
func newStatsWorker(db func() *store.DB, count func(ctx context.Context, repo string) (*store.BudgetCount, error), router *route.Router, evs *events.Log, refreshReplays func(), log *slog.Logger) *stats.Worker {
	w := &stats.Worker{
		Store: statsDB{db},
		Usage: statsUsageDB{statsDB: statsDB{db}, count: count},
		Hook:  refreshReplays,
		Log:   func(msg string, args ...any) { log.Warn(msg, args...) },
		// Auto suggestions are applied once Undo exists (#4935): until
		// then AutoApplies is false and nothing is read or saved for them.
		AutoApply: stats.AutoApplies,
		Auto:      statsDB{db},
	}
	w.Starts = statsDB{db}.Starts
	if router != nil {
		w.OpenRepos = router.CachedRepos
		w.OpenPulls = func(repo string) ([]stats.OpenPull, bool) {
			pulls, _, ok := router.CachedOpenPulls(repo)
			out := make([]stats.OpenPull, 0, len(pulls))
			for _, p := range pulls {
				out = append(out, stats.OpenPull{Number: p.Number, Agent: p.Agent, Opened: p.Opened, Files: p.Files})
			}
			return out, ok
		}
	}
	if evs != nil {
		prev := evs.OnAdd // the database's write of events, in requests mode
		evs.OnAdd = func(e events.Event) {
			if prev != nil {
				defer prev(e)
			}
			if e.Kind == events.PRMerged || e.Kind == events.PRClosed {
				w.Kick(e.Repo)
			}
		}
	}
	return w
}
