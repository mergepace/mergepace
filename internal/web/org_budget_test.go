package web

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
)

// #2830: "Usage, last 7 days" gains the tightest budget's state and
// forecast; a budget shared by several repositories is read once, and
// nothing shows a banner while no start is held.
func TestOrgBudgetTightest(t *testing.T) {
	t.Parallel()
	fl := &orgBudgetLevels{org: map[string]settings.Budgets{"acme": weeklyBudget(5_000_000)},
		repo: map[string]settings.Budgets{"beta/api": {{Amount: 1_000_000, Window: settings.WindowRolling, Hours: 5}}}}
	app := budgetOrgSite(t, fl)
	runsOut := time.Date(2026, 11, 22, 16, 0, 0, 0, time.UTC)
	rd := &fakeBudgets{used: map[string]int64{"org github.com:5": 4_100_000, "repo github.com:20": 200_000},
		runsOut: map[string]time.Time{"org github.com:5": runsOut}}
	d := usageOrg()
	budgetsOnPage(app, &d, rd, "", true)
	want := "From 1 of 4 repositories. Tightest budget: workspace acme, 82% of this week’s · runs out Sun Nov 22, 16:00 UTC at this pace"
	if d.Usage.Note != want {
		t.Fatalf("note %q, want %q", d.Usage.Note, want)
	}
	orgReads := 0
	for _, a := range rd.asked {
		if strings.HasSuffix(a, "org github.com:5") {
			orgReads++
		}
	}
	if orgReads != 1 {
		t.Errorf("the organization's budget read %d times, want once: %v", orgReads, rd.asked)
	}
	if d.BudgetHeld != nil {
		t.Errorf("a banner while nothing is held: %+v", d.BudgetHeld)
	}
	body := renderOrg(t, app, d)
	if !strings.Contains(body, "Tightest budget: workspace acme, 82% of this week’s · runs out <time") || strings.Contains(body, `aria-label="Usage budget"`) {
		t.Errorf("page:\n%s", body)
	}
	// withUsage reads them through the store of usage reports.
	day := app.Now().UTC().Truncate(24 * time.Hour)
	app.Usage = struct {
		*fakeUsage
		*fakeOrgUsage
		*fakeBudgets
	}{&fakeUsage{}, &fakeOrgUsage{days: []store.UsageDay{usageDay("acme/app", day, 2_000_000)}}, rd}
	d = usageOrg()
	app.withUsage(context.Background(), httptest.NewRequest("GET", "/", nil), &d)
	if d.Usage == nil || d.Usage.Note != want {
		t.Errorf("through withUsage: %+v, want the note %q", d.Usage, want)
	}
	// The budgets can't be read: the note says so, never a budget that
	// looks right.
	d = usageOrg()
	budgetsOnPage(app, &d, &fakeBudgets{fail: true}, "", true)
	if d.Usage.Note != "From 1 of 4 repositories. "+orgBudgetUnreadText {
		t.Errorf("unreadable: note %q", d.Usage.Note)
	}
}

// #2830, no budget set: the note is as before, and no budget is read.
func TestOrgBudgetNone(t *testing.T) {
	t.Parallel()
	app := budgetOrgSite(t, &orgBudgetLevels{})
	rd := &fakeBudgets{}
	d := usageOrg()
	budgetsOnPage(app, &d, rd, "", true)
	if d.Usage.Note != "From 1 of 4 repositories" || d.BudgetHeld != nil || len(rd.asked) != 0 {
		t.Errorf("note %q, banner %+v, read %v", d.Usage.Note, d.BudgetHeld, rd.asked)
	}
	if body := renderOrg(t, app, d); strings.Contains(body, "Tightest budget") || strings.Contains(body, "See the budget") {
		t.Error("the page shows a budget though none is set")
	}
}

// #2830, budget_held: while the dispatcher holds a repository's starts
// with the usage-budget code, the banner says which budget, how much,
// when starts begin again and what waits, with "See the budget"; the
// total says the budget is used up. Repositories of other owners are
// said not to be affected.
func TestOrgBudgetHeld(t *testing.T) {
	t.Parallel()
	fl := &orgBudgetLevels{org: map[string]settings.Budgets{"acme": weeklyBudget(5_000_000)}}
	app := budgetOrgSite(t, fl)
	resets := time.Date(2026, 11, 18, 14, 20, 0, 0, time.UTC)
	app.Launch.Held = func(repo string) []dispatch.HeldReason {
		if repo != "acme/app" {
			return nil
		}
		return []dispatch.HeldReason{{Code: dispatch.HoldUsageBudget, Task: "#12", Resets: resets}, {Code: dispatch.HoldUsageBudget, Task: "#12"},
			{Code: "main_red", Task: "#13"}}
	}
	rd := &fakeBudgets{used: map[string]int64{"org github.com:5": 5_000_000}}
	d := usageOrg()
	budgetsOnPage(app, &d, rd, "", true)
	b := d.BudgetHeld
	if b == nil {
		t.Fatal("no banner while starts are held")
	}
	// The weekly budget frees up at its reset, Sunday 18:00: later than
	// the dispatcher's 14:20.
	if b.Title != "Starts are on hold: the weekly budget for workspace acme is used up" ||
		b.Text != "About 5M of 5M tokens, including about 300k set aside for 2 runs still going. Mergepace starts work again about Sun Nov 22, 18:00 UTC; runs already going finish the task they hold. 1 task is waiting in acme/app. Repositories of other owners aren't affected." ||
		b.Href != "/r/acme/app/agents?open=budget" {
		t.Errorf("banner %+v", b)
	}
	if want := "From 1 of 4 repositories. Workspace acme: weekly budget used up until about Sun Nov 22, 18:00 UTC"; d.Usage.Note != want {
		t.Errorf("note %q, want %q", d.Usage.Note, want)
	}
	body := renderOrg(t, app, d)
	for _, w := range []string{`class="ui-notice warn" role="status"`, "Starts are on hold: the weekly budget for workspace acme is used up",
		`<a class="button ui-act" href="/r/acme/app/agents?open=budget">See the budget</a>`} {
		if !strings.Contains(body, w) {
			t.Errorf("page lacks %q", w)
		}
	}
}

// #2830, "Who sees usage": a repository whose usage the person may not see
// has its budgets neither read nor shown, and a shared budget whose
// amounts they may not see shows no numbers, in the total or the banner.
func TestOrgBudgetOnlyWhatThePersonMaySee(t *testing.T) {
	t.Parallel()
	fl := &orgBudgetLevels{org: map[string]settings.Budgets{"acme": weeklyBudget(5_000_000)},
		repo: map[string]settings.Budgets{"beta/api": {{Amount: 1_000_000, Window: settings.WindowRolling, Hours: 5}}}}
	app := budgetOrgSite(t, fl)
	rd := &fakeBudgets{used: map[string]int64{"org github.com:5": 1_000_000, "repo github.com:20": 990_000}}
	d := usageOrg()
	budgetsOnPage(app, &d, rd, "beta/api", true)
	for _, a := range rd.asked {
		if strings.HasPrefix(a, "beta/api") {
			t.Fatalf("read the budgets of a repository whose usage the person may not see: %v", rd.asked)
		}
	}
	if want := "From 1 of 3 repositories. Tightest budget: workspace acme, 20% of this week’s"; d.Usage.Note != want {
		t.Errorf("note %q, want %q", d.Usage.Note, want)
	}

	// The organization's amounts aren't theirs to see: no tightest budget,
	// and while held, the banner says whose budget holds, without numbers.
	d = usageOrg()
	budgetsOnPage(app, &d, rd, "beta/api", false)
	if d.Usage.Note != "From 1 of 3 repositories" {
		t.Errorf("note %q shows a budget the person may not see", d.Usage.Note)
	}
	app.Launch.Held = func(repo string) []dispatch.HeldReason {
		if repo == "acme/web" {
			return []dispatch.HeldReason{{Code: dispatch.HoldUsageBudget, Resets: time.Date(2026, 11, 18, 14, 20, 0, 0, time.UTC)}}
		}
		return nil
	}
	d = usageOrg()
	budgetsOnPage(app, &d, rd, "beta/api", false)
	b := d.BudgetHeld
	if b == nil || b.Title != "Starts are on hold: a usage budget is used up" ||
		b.Text != "Held by a shared budget of workspace acme; starts again about 14:20 UTC. Runs already going finish the task they hold." {
		t.Fatalf("banner %+v", b)
	}
	body := renderOrg(t, app, d)
	for _, not := range []string{"5M", "20%", "set aside"} {
		if strings.Contains(body[strings.Index(body, "Usage, last 7 days"):], not) {
			t.Errorf("the page shows %q of a budget the person may not see", not)
		}
	}
}
