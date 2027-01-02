package dispatch

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/usage"
)

// fakeUsage is the runner's UsageStore in memory. Starts it accepts are
// recorded in the harness's store, as the database does in the reserving
// transaction.
type fakeUsage struct {
	t  *testing.T
	st *fakeStore

	mu       sync.Mutex
	states   []usage.BudgetState
	reports  []store.UsageReport
	rows     []store.UsageEstimate
	hold     *usage.Hold // AddStartReserved answers held with it
	stateErr error
	items    []store.ReserveItem
	chains   []store.ReserveChain
	reads    int
}

func (f *fakeUsage) BudgetStates(_ context.Context, chain store.ReserveChain) ([]usage.BudgetState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	// One state for each budget asked for, as the store answers.
	return f.states[:min(len(f.states), len(chain.Budgets))], f.stateErr
}

func (f *fakeUsage) AddStartReserved(ctx context.Context, s launcher.Start, chain store.ReserveChain, item store.ReserveItem) (store.Reserved, error) {
	f.mu.Lock()
	hold := f.hold
	f.items = append(f.items, item)
	f.chains = append(f.chains, chain)
	f.mu.Unlock()
	if hold != nil {
		return store.Reserved{Held: true, Hold: *hold}, nil
	}
	return store.Reserved{}, f.st.AddStart(ctx, s)
}

func (f *fakeUsage) PlanReports(context.Context, string, []store.BudgetLevel, time.Time) ([]store.UsageReport, error) {
	return f.reports, nil
}

func (f *fakeUsage) UsageEstimates(context.Context, []string) ([]store.UsageEstimate, error) {
	return f.rows, nil
}

// usageHarness is a harness with usage limits in force: one 1,000,000
// budget every 5 hours.
func usageHarness(t *testing.T) (*harness, *fakeUsage, *startHeldEvents) {
	t.Helper()
	h := newHarness(t)
	h.addLauncher("l-builder00001", "acme/app", launcher.RoleBuilder)
	h.kind.answer("l-builder00001", launcher.Outcome{Result: launcher.ResultSent})
	h.freeTask()
	fu := &fakeUsage{t: t, st: h.store}
	h.runner.Usage = fu
	chain := UsageChain{Budgets: []store.ReserveBudget{{
		Level:  store.BudgetLevel{Kind: store.BudgetRepo, Key: "acme/app"},
		Budget: usage.ChainBudget{Level: "acme/app", Own: true, Budget: settings.Budget{Amount: 1_000_000, Window: settings.WindowRolling, Hours: 5}},
	}}}
	h.runner.UsageChain = func(context.Context, string) (UsageChain, error) { return chain, nil }
	fu.states = []usage.BudgetState{{Level: "acme/app", Name: "every 5 hours", Amount: 1_000_000, PaceRoom: -1}}
	h.runner.Events = &events.Log{}
	got := &startHeldEvents{}
	h.runner.Events.OnAdd = got.add
	return h, fu, got
}

func TestRunUsageReservesEachStartWithItsEstimate(t *testing.T) {
	t.Parallel()
	h, fu, _ := usageHarness(t)
	h.run()
	calls := h.kind.Calls()
	if len(calls) != 1 {
		t.Fatalf("%d starts sent, want 1", len(calls))
	}
	if len(fu.items) != 1 {
		t.Fatalf("%d reservations, want 1: %+v", len(fu.items), fu.items)
	}
	it := fu.items[0]
	want := ruleEstimates(nil, h.clock.Now())[RuleNewWork]
	if it.HighEnd != want || it.Kind != usage.ReserveTask || it.Finishing || it.Tier != "standard" {
		t.Errorf("reservation %+v, want %d reserved as new work of the standard tier", it, want)
	}
	if !fu.chains[0].Now.Equal(h.clock.Now()) || fu.chains[0].Repo != "acme/app" || len(fu.chains[0].Budgets) != 1 {
		t.Errorf("chain %+v", fu.chains[0])
	}
	// The estimate goes to the launcher as a hint, in the request and the
	// start text; the recorded reason stays as Decide wrote it.
	req := calls[0].Request
	if req.Estimate != want || !strings.Contains(req.Reason, "This task is estimated at about ") {
		t.Errorf("request: estimate %d, reason %q", req.Estimate, req.Reason)
	}
	if made := h.store.made(0); len(made) != 1 || strings.Contains(made[0].Reason, "estimated") {
		t.Errorf("recorded start: %+v", made)
	}
}

func TestRunUsageStoredEstimateIsUsed(t *testing.T) {
	t.Parallel()
	h, fu, _ := usageHarness(t)
	fu.rows = []store.UsageEstimate{
		{Role: usage.RoleBuilder, Tier: "standard", Group: store.EstimateGroupTier, P80: 120_000},
		{Role: usage.RoleSetup, Tier: "standard", Group: store.EstimateGroupTier, P80: 10_000},
	}
	h.run()
	if len(fu.items) != 1 || fu.items[0].HighEnd != 130_000 {
		t.Fatalf("reservations %+v, want the stored builder estimate and the setup's: 130000", fu.items)
	}
}

func TestRunUsageHoldsWhatDoesntFitOnce(t *testing.T) {
	t.Parallel()
	h, fu, held := usageHarness(t)
	fu.states[0].Counted = 990_000
	fu.states[0].FreesAt = start0.Add(40 * time.Minute)
	h.run()
	h.run()
	if n := len(h.kind.Calls()); n != 0 {
		t.Fatalf("%d starts sent into a full budget", n)
	}
	if len(fu.items) != 0 {
		t.Errorf("reserved %+v for a start that didn't fit", fu.items)
	}
	if held.count() != 1 || held.got[0].Detail != string(HoldUsageBudget) {
		t.Fatalf("start_held events %+v, want one usage_budget", held.got)
	}
}

func TestRunUsageResumesWhenTheBudgetFrees(t *testing.T) {
	t.Parallel()
	h, fu, _ := usageHarness(t)
	fu.states[0].Counted = 990_000
	fu.states[0].FreesAt = start0.Add(40 * time.Minute)
	h.run()
	if len(h.kind.Calls()) != 0 {
		t.Fatal("started into a full budget")
	}
	// The window frees up at its reset, and the next run starts the work.
	h.clock.Add(41 * time.Minute)
	fu.mu.Lock()
	fu.states[0].Counted, fu.states[0].FreesAt = 0, time.Time{}
	fu.mu.Unlock()
	h.run()
	if n := len(h.kind.Calls()); n != 1 {
		t.Fatalf("%d starts once the budget freed, want 1", n)
	}
}

// A start Decide asked for that no longer fits when it is written (another
// copy reserved first) isn't recorded or sent, and its hold is recorded
// once with its code.
func TestRunUsageHeldAtWriteIsNotSent(t *testing.T) {
	t.Parallel()
	h, fu, held := usageHarness(t)
	fu.hold = &usage.Hold{Why: usage.WhyUsageBudget, Budget: usage.BudgetState{Name: "every 5 hours"}, Until: start0.Add(time.Hour)}
	h.run()
	h.run()
	if n := len(h.kind.Calls()); n != 0 {
		t.Fatalf("%d starts sent after the write said it didn't fit", n)
	}
	if made := h.store.made(0); len(made) != 0 {
		t.Fatalf("a start that didn't fit was recorded: %+v", made)
	}
	if held.count() != 1 || held.got[0].Detail != string(HoldUsageBudget) || held.got[0].Agent != string(RoleBuilder) {
		t.Fatalf("start_held events %+v, want one usage_budget for the builder", held.got)
	}
	fu.hold = &usage.Hold{Why: usage.WhyUsagePace, Budget: usage.BudgetState{Name: "weekly"}}
	h.run()
	if held.count() != 2 || held.got[1].Detail != string(HoldUsagePace) {
		t.Fatalf("start_held events %+v, want usage_pace too", held.got)
	}
}

func TestRunUsageQuietHoursHoldEverything(t *testing.T) {
	t.Parallel()
	h, _, held := usageHarness(t)
	// start0 is a Sunday, 12:00 UTC.
	h.runner.UsageChain = func(context.Context, string) (UsageChain, error) {
		return UsageChain{QuietHours: settings.QuietHours{"sun": {12, 13}}}, nil
	}
	h.run()
	if n := len(h.kind.Calls()); n != 0 {
		t.Fatalf("%d starts in quiet hours", n)
	}
	if held.count() != 1 || held.got[0].Detail != string(HoldQuietHours) {
		t.Fatalf("start_held events %+v, want quiet_hours", held.got)
	}
	h.clock.Add(2 * time.Hour)
	h.run()
	if n := len(h.kind.Calls()); n != 1 {
		t.Fatalf("%d starts once quiet hours ended, want 1", n)
	}
}

func TestRunUsagePlanLimitHoldsEverything(t *testing.T) {
	t.Parallel()
	h, fu, held := usageHarness(t)
	used := 98.0
	fu.reports = []store.UsageReport{{ReceivedAt: start0.Add(-time.Minute), Report: usage.Report{Repo: "acme/app", StartID: "s-a1",
		Plan: []usage.PlanWindow{{Window: usage.FiveHourWindow, UsedPercent: &used, ResetsAt: start0.Add(2 * time.Hour).Format(time.RFC3339)}}}}}
	h.run()
	if n := len(h.kind.Calls()); n != 0 {
		t.Fatalf("%d starts at the plan limit", n)
	}
	if held.count() != 1 || held.got[0].Detail != string(HoldPlanLimit) {
		t.Fatalf("start_held events %+v, want plan_limit", held.got)
	}
}

// Settings that can't be read: nothing starts (fail closed), and the run
// says why.
func TestRunUsageUnreadableSettingsStartNothing(t *testing.T) {
	t.Parallel()
	h, fu, _ := usageHarness(t)
	h.runner.UsageChain = func(context.Context, string) (UsageChain, error) {
		return UsageChain{}, errors.New("settings are not available")
	}
	err := h.runner.Run(context.Background(), "acme/app")
	if err == nil || !strings.Contains(err.Error(), "usage settings of acme/app") {
		t.Fatalf("run answered %v, want the usage settings named", err)
	}
	if n := len(h.kind.Calls()); n != 0 {
		t.Fatalf("%d starts with unreadable settings", n)
	}
	h.runner.UsageChain = func(context.Context, string) (UsageChain, error) {
		return UsageChain{Budgets: []store.ReserveBudget{{}}}, nil
	}
	fu.stateErr = errors.New("database is away")
	if err := h.runner.Run(context.Background(), "acme/app"); err == nil || len(h.kind.Calls()) != 0 {
		t.Fatalf("unreadable budgets: %v, %d starts", err, len(h.kind.Calls()))
	}
}

// With settings at levels off there is no limit: starts are recorded as
// they were, with no reservation.
func TestRunUsageOffRecordsAsBefore(t *testing.T) {
	t.Parallel()
	h, fu, _ := usageHarness(t)
	h.runner.UsageChain = func(context.Context, string) (UsageChain, error) { return UsageChain{Off: true}, nil }
	h.run()
	if n := len(h.kind.Calls()); n != 1 || len(fu.items) != 0 || fu.reads != 0 {
		t.Fatalf("%d starts, %d reservations, %d budget reads; want 1, 0, 0", n, len(fu.items), fu.reads)
	}
}

func TestRunUsageFactsAreReadFreshEachRun(t *testing.T) {
	t.Parallel()
	h, fu, _ := usageHarness(t)
	fu.states[0].Counted = 1_000_000
	h.run()
	h.run()
	if fu.reads != 2 {
		t.Fatalf("%d budget reads for 2 runs, want a fresh read each", fu.reads)
	}
}

func TestRunWakesAtTheEarliestFreesAt(t *testing.T) {
	t.Parallel()
	h, fu, _ := usageHarness(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h.runner.mu.Lock()
	h.runner.loopCtx = ctx
	h.runner.mu.Unlock()
	defer h.runner.stopWakes()
	fu.states[0].Counted = 1_000_000
	fu.states[0].FreesAt = start0.Add(3 * time.Hour)
	h.run()
	w := h.runner.wakes["acme/app"]
	if w == nil || w.at.Before(start0.Add(3*time.Hour)) || w.at.After(start0.Add(3*time.Hour+wakeSpread)) {
		t.Fatalf("wake at %v (start0 %v) %+v, want one at the budget's FreesAt (and no more than %v later)", w.at, start0, w, wakeSpread)
	}
	// An earlier time replaces it; a later one is ignored.
	fu.states[0].FreesAt = start0.Add(time.Hour)
	h.run()
	if w = h.runner.wakes["acme/app"]; w.at.After(start0.Add(time.Hour + wakeSpread)) {
		t.Fatalf("wake at %v, want the earlier time", w.at)
	}
	h.runner.wakeAt("acme/app", start0.Add(5*time.Hour), start0)
	if h.runner.wakes["acme/app"] != w {
		t.Fatal("a later wake replaced an earlier one")
	}
	h.runner.stopWakes()
	if len(h.runner.wakes) != 0 {
		t.Fatal("wakes kept after stopWakes")
	}
}

func TestWakeAtIgnoresThePastAndAStoppedLoop(t *testing.T) {
	t.Parallel()
	r := &Runner{}
	r.wakeAt("acme/app", start0.Add(time.Hour), start0) // Loop isn't running
	if len(r.wakes) != 0 {
		t.Fatal("a wake was kept while Loop isn't running")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r.loopCtx = ctx
	r.wakeAt("acme/app", start0.Add(-time.Minute), start0)
	r.wakeAt("acme/app", time.Time{}, start0)
	if len(r.wakes) != 0 {
		t.Fatal("a wake in the past was kept")
	}
}

func TestQuietUntil(t *testing.T) {
	t.Parallel()
	q := settings.QuietHours{"sun": {22, 23}, "mon": {0, 1, 2}}
	at := func(d, h, m int) time.Time { return time.Date(2026, 11, d, h, m, 0, 0, time.UTC) } // Nov 15 2026 is a Sunday
	for _, c := range []struct {
		name string
		now  time.Time
		want time.Time
	}{
		{"not quiet", at(15, 21, 59), time.Time{}},
		{"first quiet hour", at(15, 22, 0), at(16, 3, 0)},
		{"mid hour", at(15, 23, 30), at(16, 3, 0)},
		{"after midnight", at(16, 1, 5), at(16, 3, 0)},
		{"the hour after", at(16, 3, 0), time.Time{}},
	} {
		if got := QuietUntil(q, c.now); !got.Equal(c.want) {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
	all := settings.QuietHours{}
	for _, d := range settings.Weekdays {
		for h := 0; h < 24; h++ {
			all[d] = append(all[d], h)
		}
	}
	if got := QuietUntil(all, at(15, 5, 0)); !got.Equal(at(22, 5, 0)) {
		t.Errorf("all week quiet: until %v, want a week on", got)
	}
}

func TestPlanHeldUntilScopes(t *testing.T) {
	t.Parallel()
	used := func(p float64) []usage.PlanWindow {
		return []usage.PlanWindow{{Window: usage.FiveHourWindow, UsedPercent: &p, ResetsAt: start0.Add(2 * time.Hour).Format(time.RFC3339)}}
	}
	rep := func(repo, start string, p float64) store.UsageReport {
		return store.UsageReport{ReceivedAt: start0.Add(-time.Minute), Report: usage.Report{Repo: repo, StartID: start, Plan: used(p)}}
	}
	org := store.BudgetLevel{Kind: store.BudgetOrg, Key: "host.example:1"}
	for _, c := range []struct {
		name    string
		chain   UsageChain
		reports []store.UsageReport
		want    bool
	}{
		{"own report at the limit", UsageChain{}, []store.UsageReport{rep("acme/app", "s-a1", 96)}, true},
		{"below the default 95", UsageChain{}, []store.UsageReport{rep("acme/app", "s-a1", 90)}, false},
		{"its own percent", UsageChain{PlanPercent: 80}, []store.UsageReport{rep("acme/app", "s-a1", 90)}, true},
		{"another repository, no shared level", UsageChain{}, []store.UsageReport{rep("acme/web", "s-b1", 99)}, false},
		{"another repository under a level that holds all", UsageChain{PlanLevels: []store.BudgetLevel{org}}, []store.UsageReport{rep("acme/web", "s-b1", 99)}, true},
		{"no start ID holds nothing", UsageChain{}, []store.UsageReport{rep("acme/app", "", 99)}, false},
	} {
		got := planHeldUntil("acme/app", c.chain, c.reports, start0)
		if (!got.IsZero()) != c.want {
			t.Errorf("%s: held until %v, want held %v", c.name, got, c.want)
		}
	}
}

// A full budget that only tells people ("only tell me") holds no start and
// reserves against no budget; the same budget set to hold does hold.
func TestRunUsageNotifyBudgetDoesntHold(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		reached string
		starts  int
	}{
		{settings.ReachedNotify, 1},
		{settings.ReachedHold, 0},
		{"", 0},
		{"unreadable", 0}, // a value Mergepace can't read holds
	} {
		t.Run(c.reached, func(t *testing.T) {
			t.Parallel()
			h, fu, _ := usageHarness(t)
			chain, _ := h.runner.UsageChain(context.Background(), "acme/app")
			chain.Budgets[0].Budget.Budget.Reached = c.reached
			h.runner.UsageChain = func(context.Context, string) (UsageChain, error) { return chain, nil }
			fu.states[0].Counted = 1_000_000
			fu.states[0].FreesAt = start0.Add(40 * time.Minute)
			h.run()
			if n := len(h.kind.Calls()); n != c.starts {
				t.Fatalf("reached %q: %d starts sent into a full budget, want %d", c.reached, n, c.starts)
			}
			if c.starts == 1 && (len(fu.items) != 1 || len(fu.chains[0].Budgets) != 0) {
				t.Errorf("reservations %+v against chain %+v; want one, checked against no budget", fu.items, fu.chains)
			}
		})
	}
}

func TestSplitNotifyAndReachedStates(t *testing.T) {
	t.Parallel()
	mk := func(reached string) store.ReserveBudget {
		return store.ReserveBudget{Budget: usage.ChainBudget{Budget: settings.Budget{Reached: reached}}}
	}
	chain := []store.ReserveBudget{mk(""), mk(settings.ReachedNotify), mk("bogus")}
	hold, notify, ok := SplitNotify(chain, []string{"a", "b", "c"})
	if !ok || len(hold) != 2 || hold[0] != "a" || hold[1] != "c" || len(notify) != 1 || notify[0] != "b" {
		t.Errorf("hold %v notify %v ok %v", hold, notify, ok)
	}
	// Items that don't match the chain are all kept: a mismatch holds.
	if hold, notify, ok := SplitNotify(chain, []string{"a"}); ok || len(hold) != 1 || len(notify) != 0 {
		t.Errorf("mismatch: hold %v notify %v ok %v", hold, notify, ok)
	}
	full := ReachedStates([]usage.BudgetState{{Amount: 100, Counted: 100}, {Amount: 100, Counted: 99}, {Counted: 5}})
	if len(full) != 1 || full[0].Amount != 100 {
		t.Errorf("reached %+v", full)
	}
}

// Quiet hours end on each level's own clock, across a night the clocks change,
// and with two levels in different zones.
func TestQuietUntilOnEachLevelsClock(t *testing.T) {
	t.Parallel()
	night := []int{22, 23, 0, 1, 2, 3, 4, 5}
	week := func(hours ...int) settings.QuietHours {
		q := settings.QuietHours{}
		for _, d := range settings.Weekdays {
			q[d] = hours
		}
		return q
	}
	paris := settings.InZone("Europe/Paris", week(night...))
	at := func(m time.Month, d, h, min int) time.Time { return time.Date(2027, m, d, h, min, 0, 0, time.UTC) }
	for _, c := range []struct {
		name string
		q    settings.QuietHours
		now  time.Time
		want time.Time
	}{
		{"January: 22:00 is 21:00 UTC", paris, at(1, 10, 21, 30), at(1, 11, 5, 0)},
		{"July: 22:00 is 20:00 UTC", paris, at(7, 10, 20, 30), at(7, 11, 4, 0)},
		{"the night the clocks go forward", paris, at(3, 27, 23, 30), at(3, 28, 4, 0)},
		{"the night the clocks go back", paris, at(10, 30, 21, 0), at(10, 31, 5, 0)},
		{"not quiet", paris, at(7, 10, 12, 0), time.Time{}},
		{"two levels in two zones", paris.Add(settings.InZone("Asia/Tokyo", week(8, 9))), at(7, 10, 23, 30), at(7, 11, 4, 0)},
		{"a zone half an hour off", settings.InZone("Asia/Kolkata", week(night...)), at(1, 10, 16, 30), at(1, 11, 0, 30)},
	} {
		if got := QuietUntil(c.q, c.now); !got.Equal(c.want) {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}
