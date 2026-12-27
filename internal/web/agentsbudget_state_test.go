package web

import (
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/usage"
)

// The state sentence, from the facts: quiet hours first, then a plan
// limit (this repository's own runs, else through a level that holds
// all), then the dispatcher's holds, else starting normally.
func TestBudgetState(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)
	five := settings.Budget{Amount: 1_000_000, Window: settings.WindowRolling, Hours: 5}
	repoRef := levels.LevelBudget{Level: levelsRepo, Budget: five}
	room := usage.BudgetState{Amount: 1_000_000, Counted: 100_000, PaceRoom: -1, Visible: true}
	pct := func(f float64) *float64 { return &f }
	report := func(repo string, used float64) store.UsageReport {
		r := store.UsageReport{ReceivedAt: now.Add(-time.Minute)}
		r.Repo, r.StartID = repo, "s-1"
		r.Plan = []usage.PlanWindow{{Window: usage.FiveHourWindow, UsedPercent: pct(used), ResetsAt: now.Add(140 * time.Minute).Format(time.RFC3339)}}
		return r
	}
	base := func() budgetFacts {
		return budgetFacts{repo: "acme/app", now: now, states: []usage.BudgetState{room}, refs: []levels.LevelBudget{repoRef},
			planRefs: map[store.BudgetLevel]levels.Ref{{Kind: store.BudgetOrg, Key: strings.ToLower(levelsOrg.ID)}: levelsOrg}, plansRead: true}
	}
	cases := []struct {
		name string
		edit func(*budgetFacts)
		want string
	}{
		{"normal", func(*budgetFacts) {}, "Starting normally."},
		{"quiet", func(f *budgetFacts) { f.chain.QuietHours = settings.QuietHours{"thu": {12, 13}} }, "Quiet hours until 14:00 UTC."},
		{"own plan", func(f *budgetFacts) { f.reports = []store.UsageReport{report("acme/app", 96)} },
			"Your agents' plan reported 96% of its 5-hour limit used. Starts again at 14:20 UTC."},
		{"plan through the organization", func(f *budgetFacts) {
			f.chain.PlanLevels = []store.BudgetLevel{{Kind: store.BudgetOrg, Key: levelsOrg.ID}}
			f.reports = []store.UsageReport{report("acme/web", 99)}
		}, "A plan limit was reported in workspace acme. Starts again at 14:20 UTC."},
		{"plan under the limit", func(f *budgetFacts) { f.reports = []store.UsageReport{report("acme/app", 50)} }, "Starting normally."},
		{"plan reports unread", func(f *budgetFacts) { f.plansRead = false }, ""},
		{"spreading", func(f *budgetFacts) {
			f.held = []dispatch.HeldReason{{Code: dispatch.HoldUsagePace, Resets: now.Add(220 * time.Minute)}}
		}, "Spreading: next start about 15:40 UTC."},
		{"held by the dispatcher", func(f *budgetFacts) {
			f.held = []dispatch.HeldReason{{Code: dispatch.HoldUsageBudget, Resets: now.Add(140 * time.Minute)}}
		}, "Holding: the 5-hour budget is used up. Starts again about 14:20 UTC."},
		{"shared, not visible", func(f *budgetFacts) {
			f.states[0] = usage.BudgetState{Amount: 1_000_000, Counted: 1_000_000, PaceRoom: -1, FreesAt: now.Add(140 * time.Minute)}
			f.refs[0] = levels.LevelBudget{Level: levelsOrg, Budget: five}
		}, "Held by a shared budget of workspace acme; starts again about 14:20 UTC."},
		{"shared, visible", func(f *budgetFacts) {
			f.states[0] = usage.BudgetState{Amount: 1_000_000, Counted: 1_000_000, PaceRoom: -1, FreesAt: now.Add(26 * time.Hour), Visible: true}
			f.refs[0] = levels.LevelBudget{Level: levelsOrg, Budget: five}
		}, "Holding: the 5-hour budget of workspace acme is used up. Starts again about Fri Nov 20, 14:00 UTC."},
	}
	for _, c := range cases {
		f := base()
		c.edit(&f)
		if got := budgetState(f); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

// A shared budget's line carries no amount unless it is visible.
func TestBudgetLineOf(t *testing.T) {
	t.Parallel()
	st := usage.BudgetState{Amount: 5_000_000, Counted: 4_100_000, Tier: "strong"}
	bud := settings.Budget{Amount: 5_000_000, Window: settings.WindowFixed, Every: settings.EveryWeek, Tier: "strong"}
	if got := budgetLineOf(st, levelsOrg, bud); got.Shown || got.Text != "Workspace acme has a weekly budget for strong tasks (amounts shown to its admins)." {
		t.Errorf("hidden: %+v", got)
	}
	st.Visible = true
	if got := budgetLineOf(st, levelsOrg, bud); !got.Shown || got.Bar != "82.0%" || got.Text != "Each week, workspace acme, strong tasks: about 4.1M of 5M used (82%)" {
		t.Errorf("visible: %+v", got)
	}
	eight := settings.Budget{Amount: 100_000, Window: settings.WindowRolling, Hours: 8}
	if got := budgetLineOf(usage.BudgetState{Amount: 100_000}, levels.Ref{Kind: levels.Server}, eight); got.Text != "This server has an 8-hour budget (amounts shown to whoever runs it)." {
		t.Errorf("server: %q", got.Text)
	}
	for w, want := range map[string]string{"weekly": "a weekly", "hourly": "an hourly", "5-hour": "a 5-hour", "8-hour": "an 8-hour", "18-hour": "an 18-hour"} {
		if got := withArticle(w); got != want {
			t.Errorf("withArticle(%q) = %q, want %q", w, got, want)
		}
	}
}

// A budget that runs out before it resets says when, at this pace; one
// that lasts the window says nothing extra; a shared budget the person may
// not see (a repository-only person) gets no forecast, which would tell
// the amounts.
func TestAgentsBudgetRunsOut(t *testing.T) {
	t.Parallel()
	out := time.Date(2030, 1, 6, 18, 0, 0, 0, time.UTC) // a Sunday
	const want = "runs out Sun Jan 6, 18:00 UTC at this pace"
	// The page's clock, not the day the test runs (#4488): early on a
	// Monday, as the week starts, and mid-week.
	for _, now := range []time.Time{time.Date(2026, 11, 23, 0, 30, 0, 0, time.UTC), budgetNow} {
		t.Run(now.Weekday().String(), func(t *testing.T) {
			t.Parallel()
			site := func(perm string, db *budgetDB) (func() string, *fakeLevels) {
				e := budgetEnvAt(t, perm, db, now)
				return e.page, e.fl
			}
			db := &budgetDB{used: map[string]int64{store.BudgetRepo: 4_000_000}, runsOut: map[string]time.Time{store.BudgetRepo: out}}
			page, fl := site("write", db)
			fl.set(&fl.repo, levelsRepo, levels.UsageBudgets, levels.Entry{Value: weekly(5_000_000)})
			if b := budgetSection(t, page()); !strings.Contains(b, "(80%) · "+want) {
				t.Errorf("forecast not shown: %q", b)
			}

			// It lasts the window: nothing extra.
			db2 := &budgetDB{used: map[string]int64{store.BudgetRepo: 1_000_000}}
			page2, fl2 := site("write", db2)
			fl2.set(&fl2.repo, levelsRepo, levels.UsageBudgets, levels.Entry{Value: weekly(5_000_000)})
			if b := budgetSection(t, page2()); strings.Contains(b, "runs out") || strings.Contains(b, "at this pace") {
				t.Errorf("a budget that lasts shows a forecast: %q", b)
			}

			// A shared budget, to a person who doesn't see its amounts.
			db3 := &budgetDB{used: map[string]int64{store.BudgetOrg: 4_000_000}, runsOut: map[string]time.Time{store.BudgetOrg: out}}
			page3, fl3 := site("write", db3)
			fl3.set(&fl3.org, levelsOrg, levels.UsageBudgets, levels.Entry{Value: weekly(5_000_000)})
			if b := budgetSection(t, page3()); strings.Contains(b, "runs out") || strings.Contains(b, "at this pace") {
				t.Errorf("a shared budget's forecast shows to a repository-only person: %q", b)
			}

			// No write access to a repository not known to be private: no
			// amounts at all.
			page4, fl4 := site("read", db)
			fl4.set(&fl4.repo, levelsRepo, levels.UsageBudgets, levels.Entry{Value: weekly(5_000_000)})
			if b := budgetSection(t, page4()); strings.Contains(b, "runs out") {
				t.Errorf("forecast without write access: %q", b)
			}
		})
	}
}

// With only the dispatcher's usage hold known, the sentence names the
// budget whose reset matches the hold, not the one with the least room.
func TestBudgetStateNamesTheHoldingBudget(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)
	five := settings.Budget{Amount: 1_000_000, Window: settings.WindowRolling, Hours: 5}
	day := settings.Budget{Amount: 1_000_000, Window: settings.WindowFixed}
	holds := now.Add(140 * time.Minute)
	f := budgetFacts{repo: "acme/app", now: now, plansRead: true,
		// The first has less room, but the second is the one that holds.
		states: []usage.BudgetState{
			{Amount: 1_000_000, Counted: 900_000, PaceRoom: -1, Visible: true, FreesAt: now.Add(10 * time.Hour)},
			{Amount: 1_000_000, Counted: 800_000, PaceRoom: -1, Visible: true, FreesAt: holds},
		},
		refs: []levels.LevelBudget{{Level: levelsRepo, Budget: day}, {Level: levelsRepo, Budget: five}},
		held: []dispatch.HeldReason{{Code: dispatch.HoldUsageBudget, Resets: holds}},
	}
	want := "Holding: the 5-hour budget is used up. Starts again about 14:20 UTC."
	if got := budgetState(f); got != want {
		t.Errorf("%q, want %q", got, want)
	}
}
