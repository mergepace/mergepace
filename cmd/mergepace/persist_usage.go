package main

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	agentpkg "github.com/mergepace/mergepace/internal/agent"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/interrupted"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/tierread"
	mpusage "github.com/mergepace/mergepace/internal/usage"
	"github.com/mergepace/mergepace/internal/web"
)

// usageDB saves usage reports through the persister's database.
type usageDB struct{ p *persister }

// Every reader the pages and jobs look for on the usage store: one that is
// missing here is never found, and what needs it shows nothing.
var _ web.UsageReaders = usageDB{}

func (u usageDB) AddUsageReport(ctx context.Context, r mpusage.Report, meta store.UsageMeta) (int64, bool, error) {
	db := u.p.conn.Load()
	if db == nil {
		return 0, false, web.ErrNoDatabase
	}
	id, isNew, err := db.AddUsageReport(ctx, r, meta)
	if err == nil && isNew {
		noteTierRead(ctx, db, r, meta.ReceivedAt, u.p.log)
	}
	return id, isNew, err
}

// noteTierRead saves the size a new usage report's model says for the
// connection its start went through (#21, internal/tierread): an event,
// read from the report itself, so no timer and no other read. When it
// can't be saved the report still is, and the size saved before stays.
func noteTierRead(ctx context.Context, s tierread.Saver, r mpusage.Report, at time.Time, log *slog.Logger) {
	if err := tierread.Note(ctx, s, r, at, agentpkg.TierOfModel); err != nil && log != nil {
		log.Warn("usage: couldn't save the connection size read from a report; the one saved before stays", "repo", r.Repo, "start", r.StartID, "err", err)
	}
}

var _ web.QuarantineReader = usageDB{}

func (u usageDB) QuarantineFailures(ctx context.Context, repo string, from, to time.Time) (map[string]int, []store.QuarantinedTest, error) {
	db := u.p.conn.Load()
	if db == nil {
		return nil, nil, web.ErrNoDatabase
	}
	return db.QuarantineFailures(ctx, repo, from, to)
}

var _ web.UsageIgnorer = usageDB{}

// IgnoreUsageReport takes a report out of every number and budget
// ("Ignore this report") through the persister's database.
func (u usageDB) IgnoreUsageReport(ctx context.Context, repo string, id int64, by string, at time.Time, count *store.BudgetCount) (store.IgnoredReport, error) {
	db := u.p.conn.Load()
	if db == nil {
		return store.IgnoredReport{}, web.ErrNoDatabase
	}
	return db.IgnoreUsageReport(ctx, repo, id, by, at, count)
}

var _ web.RunLimitStore = usageDB{}

// RunUsed reads what a run used and reserved (per-run limits, #315)
// through the persister's database.
func (u usageDB) RunUsed(ctx context.Context, repo, start string, c *store.BudgetCount) (store.RunUsed, error) {
	db := u.p.conn.Load()
	if db == nil {
		return store.RunUsed{}, web.ErrNoDatabase
	}
	return db.RunUsed(ctx, repo, start, c)
}

// ReserveRun reserves a reviewer run's review hand-out (#315) through the
// persister's database.
func (u usageDB) ReserveRun(ctx context.Context, chain store.ReserveChain, item store.ReserveItem) (store.Reserved, error) {
	db := u.p.conn.Load()
	if db == nil {
		return store.Reserved{}, web.ErrNoDatabase
	}
	return db.ReserveRun(ctx, chain, item)
}

var _ web.RunMedianStore = usageDB{}

// RunUsageMedian reads the median usage of a run's role and tier's past
// runs (#2868) through the persister's database.
func (u usageDB) RunUsageMedian(ctx context.Context, repo, start string, limit int) (float64, int, error) {
	db := u.p.conn.Load()
	if db == nil {
		return 0, 0, web.ErrNoDatabase
	}
	return db.RunUsageMedian(ctx, repo, start, limit)
}

var _ web.ExportStore = usageDB{}

// ExportRows reads an export (GET /api/v1/export) through the persister's
// database.
func (u usageDB) ExportRows(ctx context.Context, repo, what string, from, to time.Time, page func(rows [][]any) error) error {
	db := u.p.conn.Load()
	if db == nil {
		return web.ErrNoDatabase
	}
	return db.ExportRows(ctx, repo, what, from, to, page)
}

// usageDB also reads the stats rows (GET /api/v1/stats, the Report's
// JSON): without these, the web.StatsStore type assertion fails and the
// stats answer "needs a database" even with one.
var _ web.StatsStore = usageDB{}

// statsDB is the persister's database, or web.ErrNoDatabase while it isn't
// connected.
func (u usageDB) statsDB() (*store.DB, error) {
	if db := u.p.conn.Load(); db != nil {
		return db, nil
	}
	return nil, web.ErrNoDatabase
}

// usageDB also reads the saved events behind the "why" pages.
var _ web.WhyStore = usageDB{}

func (u usageDB) WhyEventsForPR(ctx context.Context, repo string, pr int, now time.Time) ([]events.Event, error) {
	db, err := u.statsDB()
	if err != nil {
		return nil, err
	}
	return db.WhyEventsForPR(ctx, repo, pr, now)
}

// usageDB reads the audit log for Report › Changes and actions.
var _ web.AuditReader = usageDB{}

func (u usageDB) AuditEvents(ctx context.Context, repo string, before store.AuditCursor, limit int, now time.Time) ([]events.Event, store.AuditCursor, error) {
	db, err := u.statsDB()
	if err != nil {
		return nil, "", err
	}
	return db.AuditEvents(ctx, repo, before, limit, now)
}

// usageDB reads when the tests on main failed, for the Report, Today and
// the digest.
var _ web.MainEventReader = usageDB{}

func (u usageDB) MainEvents(ctx context.Context, repo string, from, to time.Time) ([]events.Event, error) {
	return spanOf(u.statsDB, (*store.DB).MainEvents, ctx, repo, from, to)
}

func (u usageDB) WhyEventsForTask(ctx context.Context, repo, task string, now time.Time) ([]events.Event, error) {
	db, err := u.statsDB()
	if err != nil {
		return nil, err
	}
	return db.WhyEventsForTask(ctx, repo, task, now)
}

// usageDB also counts the saved events, for the Report's "What Mergepace
// prevented". Without this the section never shows on a real server.
var _ web.PreventedCounter = usageDB{}

func (u usageDB) PreventedCounts(ctx context.Context, repo string, from, to time.Time) ([]stats.PreventedGroup, error) {
	db, err := u.statsDB()
	if err != nil {
		return nil, err
	}
	return db.PreventedCounts(ctx, repo, from, to)
}

// StatsEventsBetween reads the saved events of a period, for the team
// report.
func (u usageDB) StatsEventsBetween(ctx context.Context, repo string, from, to time.Time, prs []int, tasks []string) ([]stats.Event, error) {
	db, err := u.statsDB()
	if err != nil {
		return nil, err
	}
	return db.StatsEventsBetween(ctx, repo, from, to, prs, tasks)
}

func (u usageDB) StatsDays(ctx context.Context, repos []string, from, to time.Time) ([]store.StatsDay, error) {
	db, err := u.statsDB()
	if err != nil {
		return nil, err
	}
	return db.StatsDays(ctx, repos, from, to)
}

func (u usageDB) StatsPulls(ctx context.Context, repos []string, from, to time.Time) ([]store.StatsPull, error) {
	db, err := u.statsDB()
	if err != nil {
		return nil, err
	}
	return db.StatsPulls(ctx, repos, from, to)
}

func (u usageDB) StatsTasks(ctx context.Context, repos []string, from, to time.Time) ([]store.StatsTask, error) {
	db, err := u.statsDB()
	if err != nil {
		return nil, err
	}
	return db.StatsTasks(ctx, repos, from, to)
}

func (u usageDB) StatsFiles(ctx context.Context, repos []string, from, to time.Time) ([]store.StatsFile, error) {
	db, err := u.statsDB()
	if err != nil {
		return nil, err
	}
	return db.StatsFiles(ctx, repos, from, to)
}

func (u usageDB) StatsBlockers(ctx context.Context, repos []string, from, to time.Time) ([]store.StatsBlocker, error) {
	db, err := u.statsDB()
	if err != nil {
		return nil, err
	}
	return db.StatsBlockers(ctx, repos, from, to)
}

func (u usageDB) StatsBreaks(ctx context.Context, repos []string, from, to time.Time) ([]store.StatsBreak, error) {
	db, err := u.statsDB()
	if err != nil {
		return nil, err
	}
	return db.StatsBreaks(ctx, repos, from, to)
}

func (u usageDB) StatsRuns(ctx context.Context, repos []string, since time.Time) ([]store.StatsRun, error) {
	db, err := u.statsDB()
	if err != nil {
		return nil, err
	}
	return db.StatsRuns(ctx, repos, since)
}

func (u usageDB) StatsAgentDays(ctx context.Context, repos []string, from, to time.Time) ([]store.StatsDay, error) {
	db, err := u.statsDB()
	if err != nil {
		return nil, err
	}
	return db.StatsAgentDays(ctx, repos, from, to)
}

func (u usageDB) StatsHostReviews(ctx context.Context, repos []string, from, to time.Time) ([]store.StatsHostReview, error) {
	db, err := u.statsDB()
	if err != nil {
		return nil, err
	}
	return db.StatsHostReviews(ctx, repos, from, to)
}

// usageDB also reads the daily usage (All repositories) and the usage
// reports (the team report, the Setup row "Agents report their usage"):
// without these, those readers are never found and no usage shows.
var _ web.OrgUsageReader = usageDB{}

func (u usageDB) UsageDays(ctx context.Context, repos []string, from, to time.Time) ([]store.UsageDay, error) {
	db, err := u.statsDB()
	if err != nil {
		return nil, err
	}
	return db.UsageDays(ctx, repos, from, to)
}

// usageDB also reads the budgets' state, forecast and plan reports for
// pages (All repositories, the Agents tab's Budget block): without these,
// those readers are never found and pages say budgets need a database.
var _ web.OrgBudgetReader = usageDB{}

func (u usageDB) BudgetForecasts(ctx context.Context, chain store.ReserveChain) ([]store.BudgetForecast, error) {
	db, err := u.statsDB()
	if err != nil {
		return nil, err
	}
	return db.BudgetForecasts(ctx, chain)
}

func (u usageDB) BudgetStates(ctx context.Context, chain store.ReserveChain) ([]mpusage.BudgetState, error) {
	db, err := u.statsDB()
	if err != nil {
		return nil, err
	}
	return db.BudgetStates(ctx, chain)
}

func (u usageDB) PlanReports(ctx context.Context, repo string, levels []store.BudgetLevel, since time.Time) ([]store.UsageReport, error) {
	db, err := u.statsDB()
	if err != nil {
		return nil, err
	}
	return db.PlanReports(ctx, repo, levels, since)
}

// usageReportReader is what the team report and the Setup row read.
type usageReportReader interface {
	UsageReports(ctx context.Context, repo string, from, to time.Time) ([]store.UsageReport, error)
}

var _ usageReportReader = usageDB{}

func (u usageDB) UsageReports(ctx context.Context, repo string, from, to time.Time) ([]store.UsageReport, error) {
	db, err := u.statsDB()
	if err != nil {
		return nil, err
	}
	return db.UsageReports(ctx, repo, from, to)
}

func (u usageDB) UsageStartsSeen(ctx context.Context, repo string, from, to time.Time) ([]store.UsageStartSeen, error) {
	db, err := u.statsDB()
	if err != nil {
		return nil, err
	}
	return db.UsageStartsSeen(ctx, repo, from, to)
}

// dispatchUsage is the dispatcher's usage store (dispatch.UsageStore): the
// database's budgets, reservations, plan reports and estimates. After a
// start is saved with its reservation it tells added, so the board shows
// the pending start at once, as for checkingStore. It also saves when a
// launcher that answered 429 may start again (dispatch.RetryStore, #5014),
// so a restart waits only as long as the launcher asked. A start saved
// (not held by a budget) is also given to saved (web.Server.HoldStartTask,
// #5876), so a builder start for new work has its task held for it.
type dispatchUsage struct {
	l     launcherDB
	added func(repo string)
	saved func(ctx context.Context, s launcher.Start)
}

var (
	_ dispatch.UsageStore = dispatchUsage{}
	_ dispatch.RetryStore = dispatchUsage{}
)

func (d dispatchUsage) SetStartRetryAt(ctx context.Context, repo, startID string, until time.Time) error {
	db, err := d.l.db()
	if err != nil {
		return err
	}
	return db.SetStartRetryAt(ctx, repo, startID, until)
}

func (d dispatchUsage) BudgetStates(ctx context.Context, chain store.ReserveChain) ([]mpusage.BudgetState, error) {
	db, err := d.l.db()
	if err != nil {
		return nil, err
	}
	return db.BudgetStates(ctx, chain)
}

func (d dispatchUsage) AddStartReserved(ctx context.Context, s launcher.Start, chain store.ReserveChain, item store.ReserveItem) (store.Reserved, error) {
	db, err := d.l.db()
	if err != nil {
		return store.Reserved{}, err
	}
	got, err := db.AddStartReserved(ctx, s, chain, item)
	if err == nil && !got.Held && d.added != nil {
		d.added(s.Repo)
	}
	if err == nil && !got.Held && d.saved != nil {
		d.saved(ctx, s)
	}
	return got, err
}

func (d dispatchUsage) PlanReports(ctx context.Context, repo string, levels []store.BudgetLevel, since time.Time) ([]store.UsageReport, error) {
	db, err := d.l.db()
	if err != nil {
		return nil, err
	}
	return db.PlanReports(ctx, repo, levels, since)
}

// CreditStops and UsageReports are what the dispatcher learns a plan's limit
// from (dispatch.StopReader).
func (d dispatchUsage) CreditStops(ctx context.Context, repo string, since time.Time) ([]interrupted.AccountHold, error) {
	db, err := d.l.db()
	if err != nil {
		return nil, err
	}
	return db.CreditStops(ctx, repo, since)
}

func (d dispatchUsage) UsageReports(ctx context.Context, repo string, from, to time.Time) ([]store.UsageReport, error) {
	db, err := d.l.db()
	if err != nil {
		return nil, err
	}
	return db.UsageReports(ctx, repo, from, to)
}

func (d dispatchUsage) UsageEstimates(ctx context.Context, repos []string) ([]store.UsageEstimate, error) {
	db, err := d.l.db()
	if err != nil {
		return nil, err
	}
	return db.UsageEstimates(ctx, repos)
}

// handOutUsage puts the usage limits on hand-outs (route.HandOutUsage,
// docs/design/usage/README.md, build step U14): the settings in force are
// the dispatcher's (web.Server.DispatchUsageChain, read fresh for each
// call), the budgets' states and plan reports are read fresh from the
// database, and each hand-out reserves in its claim's own transaction
// (store.ReserveClaimTx).
type handOutUsage struct {
	l     launcherDB
	chain func(ctx context.Context, repo string) (dispatch.UsageChain, error)
}

var _ route.HandOutUsage = handOutUsage{}

// handOutPlanSince is how far back hand-outs read reports that may hold
// them: a plan window is at most a week long (as the dispatcher's).
const handOutPlanSince = time.Duration(settings.MaxRollingHours) * time.Hour

// Limits reads repo's usage limits in force at now. Not On while settings
// at levels are off. An error when anything can't be read: nothing is
// handed out then (fail closed).
func (u handOutUsage) Limits(ctx context.Context, repo string, now time.Time) (route.UsageLimits, error) {
	c, err := u.chain(ctx, repo)
	if err != nil {
		return route.UsageLimits{}, err
	}
	if c.Off {
		return route.UsageLimits{}, nil
	}
	db, err := u.l.db()
	if err != nil {
		return route.UsageLimits{}, err
	}
	now = now.UTC()
	out := route.UsageLimits{On: true, Chain: c.Budgets, At: now, QuietUntil: dispatch.QuietUntil(c.QuietHours, now)}
	states, err := db.BudgetStates(ctx, store.ReserveChain{Repo: repo, Budgets: c.Budgets, Now: now})
	if err != nil {
		return route.UsageLimits{}, err
	}
	if len(states) != len(c.Budgets) {
		return route.UsageLimits{}, fmt.Errorf("read %d usage budgets of %s, not %d", len(states), repo, len(c.Budgets))
	}
	for i, s := range states {
		out.Budgets = append(out.Budgets, route.BudgetLimit{BudgetState: s, Of: budgetOf(c.Budgets[i].Level)})
	}
	reports, err := db.PlanReports(ctx, repo, c.PlanLevels, now.Add(-handOutPlanSince))
	if err != nil {
		return route.UsageLimits{}, err
	}
	out.PlanHeldUntil, out.PlanWindow = handOutPlanHold(repo, c, reports, now)
	out.PlanSlow, err = dispatch.PlanSlowOf(ctx, db, repo, c, reports, now)
	return out, err
}

// Reserve reserves want in tx, the claim's own transaction, against the
// budgets limits read. A run's start ID is the end of its agent name; the
// store keeps it only for a start of repo still in flight.
func (u handOutUsage) Reserve(ctx context.Context, tx any, repo string, limits route.UsageLimits, want route.Reservation) (mpusage.Hold, bool, error) {
	_, start, _ := launcher.StartIDFromAgent(want.Agent)
	item := store.ReserveItem{StartID: start, ClaimID: want.ClaimID, Task: want.Task, Kind: want.Kind, Tier: want.Tier,
		HighEnd: want.HighEnd, Finishing: want.Finishing}
	items := []store.ReserveItem{item}
	for i, old := range want.TakeOver {
		if i == 0 {
			items[0].TakeOver = old
			continue
		}
		// Every other claim taken over moves its open reservations too;
		// the first item already reserves what the task needs.
		more := item
		more.HighEnd, more.TakeOver = 0, old
		items = append(items, more)
	}
	got, err := store.ReserveClaimTx(ctx, tx, store.ReserveChain{Repo: repo, Budgets: limits.Chain, Now: limits.At}, items)
	if err != nil {
		return mpusage.Hold{}, false, err
	}
	return got.Hold, got.Held, nil
}

// budgetOf names a shared budget's level for agents' sentences, without
// amounts; "" for the repository's own budget.
func budgetOf(l store.BudgetLevel) string {
	switch l.Kind {
	case store.BudgetRepo:
		return ""
	case store.BudgetOrg:
		return "organization " + l.Key
	case store.BudgetShared:
		return "a shared budget of this repository's workspace"
	}
	return "this Mergepace server"
}

// handOutPlanHold is until when reported plan windows hold repo's
// hand-outs, and the window that holds longest: the reports of repo
// itself, and those of repositories under a level of the chain's
// PlanLevels (that level holds all of its repositories), as for the
// dispatcher's starts.
func handOutPlanHold(repo string, c dispatch.UsageChain, reports []store.UsageReport, now time.Time) (time.Time, string) {
	percent := c.PlanPercent
	if percent == 0 {
		percent = settings.DefaultPlanLimitPercent
	}
	scopes := []string{"repo:" + strings.ToLower(repo)}
	for _, l := range c.PlanLevels {
		scopes = append(scopes, l.Kind+":"+strings.ToLower(l.Key))
	}
	var until time.Time
	var window string
	for _, rep := range reports {
		held := scopes
		if !strings.EqualFold(rep.Report.Repo, repo) {
			held = scopes[1:] // another repository holds only through a shared level
		}
		h, ok := mpusage.NewPlanHold(rep.Report, rep.ReceivedAt, percent, held)
		if !ok {
			continue
		}
		if u := mpusage.PlanHeldUntil([]mpusage.PlanHold{h}, scopes, now); u.After(until) {
			until, window = u, h.Window
		}
	}
	return until, window
}

// readDB runs one read on the saved database, or says there is none.
func readDB[T any](u usageDB, read func(*store.DB) (T, error)) (T, error) {
	db, err := u.statsDB()
	if err != nil {
		var zero T
		return zero, err
	}
	return read(db)
}

func (u usageDB) UsageRuns(ctx context.Context, repos []string, from, to time.Time) ([]store.UsageRun, error) {
	return readDB(u, func(db *store.DB) ([]store.UsageRun, error) { return db.UsageRuns(ctx, repos, from, to) })
}

func (u usageDB) UsageTasks(ctx context.Context, repos []string, from, to time.Time) (t []store.UsageTask, err error) {
	db, err := u.statsDB()
	if err == nil {
		t, err = db.UsageTasks(ctx, repos, from, to)
	}
	return t, err
}

func (u usageDB) UsagePulls(ctx context.Context, repo string, prs []int) ([]store.UsagePull, error) {
	return readDB(u, func(db *store.DB) ([]store.UsagePull, error) { return db.UsagePulls(ctx, repo, prs) })
}

func (u usageDB) StartReports(ctx context.Context, repo, startID string) ([]store.UsageReport, error) {
	return readDB(u, func(db *store.DB) ([]store.UsageReport, error) { return db.StartReports(ctx, repo, startID) })
}

func (u usageDB) OnboardingTimes(ctx context.Context, repo string) (code, taken, firstMerge time.Time, err error) {
	db, err := u.statsDB()
	if err != nil {
		return time.Time{}, time.Time{}, time.Time{}, err
	}
	return db.OnboardingTimes(ctx, repo)
}

var _ web.FirstCheckCounter = usageDB{}

// FirstCheckCounts counts how many new tasks passed the task check when
// first listed, through the persister's database.
func (u usageDB) FirstCheckCounts(ctx context.Context, repo string, from, to time.Time) (stats.FirstChecks, error) {
	db := u.p.conn.Load()
	if db == nil {
		return stats.FirstChecks{}, web.ErrNoDatabase
	}
	return db.FirstCheckCounts(ctx, repo, from, to)
}
