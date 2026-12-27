package web

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
)

func TestBudgetReachedRows(t *testing.T) {
	t.Parallel()
	_, app, _, fl, _ := levelsSite(t)
	ctx := context.Background()
	db := &budgetDB{used: map[string]int64{}}
	app.Usage = db
	budget := func(reached string) settings.Budgets {
		return settings.Budgets{{Amount: 100_000, Window: settings.WindowRolling, Hours: 5, Reached: reached}}
	}
	fl.set(&fl.repo, levelsRepo, levels.RunUsage, levels.Entry{Value: settings.RunUsage{"builder": 50_000}})

	fl.set(&fl.repo, levelsRepo, levels.UsageBudgets, levels.Entry{Value: budget(settings.ReachedNotify)})
	if got := app.budgetReachedRows(ctx, "acme/app"); len(got) != 0 {
		t.Fatalf("a budget with room: %+v", got)
	}
	db.mu.Lock()
	db.used[store.BudgetRepo] = 100_000
	db.mu.Unlock()
	got := app.budgetReachedRows(ctx, "acme/app")
	if len(got) != 1 || !strings.Contains(got[0].Text, "usage budget is reached") || !strings.Contains(got[0].Text, "only tells you") ||
		got[0].Link != "/r/acme/app/agents" {
		t.Fatalf("a full notify budget: %+v", got)
	}
	// A new window: the same budget with room again says nothing.
	db.mu.Lock()
	db.used[store.BudgetRepo] = 0
	db.mu.Unlock()
	if got := app.budgetReachedRows(ctx, "acme/app"); len(got) != 0 {
		t.Errorf("after the window reset: %+v", got)
	}
	// A full budget that holds is a hold, not a line here.
	db.mu.Lock()
	db.used[store.BudgetRepo] = 100_000
	db.mu.Unlock()
	app.levels.cache.Reset()
	fl.set(&fl.repo, levelsRepo, levels.UsageBudgets, levels.Entry{Value: budget("")})
	if got := app.budgetReachedRows(ctx, "acme/app"); len(got) != 0 {
		t.Errorf("a full budget that holds: %+v", got)
	}
	// Unreadable usage: no line, no panic (the next call asks again).
	db.mu.Lock()
	db.fail = true
	db.mu.Unlock()
	if got := app.budgetReachedRows(ctx, "acme/app"); len(got) != 0 {
		t.Errorf("unreadable: %+v", got)
	}
}

// A full "only tell me" budget is listed on the repository's Needs you, in
// the digest and on the organization page (#3552); a budget that holds is
// not (it shows as a held start instead).
func TestBudgetReachedShowsEverywhere(t *testing.T) {
	t.Parallel()
	srv, app, _, fl, _ := levelsSite(t)
	ctx := context.Background()
	db := &budgetDB{used: map[string]int64{store.BudgetRepo: 100_000}}
	app.Usage = db
	fl.set(&fl.repo, levelsRepo, levels.RunUsage, levels.Entry{Value: settings.RunUsage{"builder": 50_000}})
	// Each change moves the clock past the cards' age limit, so the digest
	// reads them again (it uses Today's cards).
	clock := time.Now()
	app.Now = func() time.Time { return clock }
	set := func(reached string) {
		clock = clock.Add(liveMaxAge + time.Minute)
		app.levels.cache.Reset()
		fl.set(&fl.repo, levelsRepo, levels.UsageBudgets, levels.Entry{Value: settings.Budgets{{Amount: 100_000, Window: settings.WindowRolling, Hours: 5, Reached: reached}}})
	}
	const line = "usage budget is reached"
	check := func(want bool) {
		t.Helper()
		_, body := get(t, noFollow(), srv.URL+"/r/acme/app/live")
		// The live cards are cached for a moment, so only "shown" is checked
		// here; "not shown" for a holding budget is TestBudgetReachedRows.
		if got := strings.Contains(body, line); want && !got {
			t.Errorf("repository page shows it: %v, want %v", got, want)
		}
		now := app.Now()
		f := app.digestFacts(ctx, "acme/app", now.Add(-24*time.Hour), now, false, false)
		got := false
		for _, l := range f.NeedsYou {
			got = got || strings.Contains(l.Text, line)
		}
		if got != want {
			t.Errorf("digest shows it: %v, want %v (%+v)", got, want, f.NeedsYou)
		}
		_, needs, _ := app.orgRowFor(ctx, "acme/app")
		got = false
		for _, n := range needs {
			got = got || strings.Contains(n.Text, line)
		}
		if got != want {
			t.Errorf("organization page shows it: %v, want %v (%+v)", got, want, needs)
		}
	}
	set(settings.ReachedNotify)
	check(true)
	set("")
	check(false)
}

// A watchdog line (a self-heal that didn't help, #3950) and a run that
// couldn't say why no agent started are held reasons: held 10 minutes,
// each shows in Needs you, and the banner names the first.
func TestNeedsYouShowsWatchdogLines(t *testing.T) {
	t.Parallel()
	h := newDispatchHost(t)
	line := "Pull request #5 is green and approved but didn't merge: Mergepace merges it once the queue has room."
	h.app.Launch.Held = func(string) []dispatch.HeldReason {
		return []dispatch.HeldReason{
			{Why: line, Since: dispatchNow.Add(-15 * time.Minute), Code: dispatch.HeldWatchdog},
			{Why: dispatch.NoReasonWhy, Since: dispatchNow.Add(-12 * time.Minute), Code: dispatch.HeldNoReason, Role: dispatch.RoleBuilder},
		}
	}
	ctx := context.Background()
	st, err := h.app.Router.Status(ctx, "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	d := liveData{Repo: "acme/app", Stuck: stuckLines(changeLinks{}, "acme/app", h.app.stuckNow(ctx, "acme/app", st, nil))}
	var whys []string
	for _, it := range d.Stuck {
		whys = append(whys, it.Why)
	}
	if d.stuckNeedsYou() != 2 || !slices.Contains(whys, line) || !slices.Contains(whys, dispatch.NoReasonWhy) {
		t.Fatalf("Needs you: %q", whys)
	}
	if n := d.FirstNeed(); n == nil || (n.Text != line && n.Text != dispatch.NoReasonWhy) {
		t.Fatalf("banner: %+v", n)
	}
}

// Without sign-in with GitHub no one may hand a set-aside task out again:
// liveForViewer leaves CanHandOut off, so the page shows no button (#321).
