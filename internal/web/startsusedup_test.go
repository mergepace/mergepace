package web

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/settings"
)

// Once the day's agent starts are used up, Today › Needs you says so with
// the numbers and the fix, read from the database (the Agents tab's
// numbers), so every server copy shows it (#3700); with starts left, or
// when they can't be read, it says nothing.
func TestStartsUsedUpNeedsYou(t *testing.T) {
	t.Parallel()
	app, _, db := launcherServer(t)
	db.saved["l-a"] = sealedLauncher(t, app, "l-a", "acme/app")
	now := time.Now().UTC()
	app.Now = func() time.Time { return now }
	db.starts = []launcher.Start{
		{ID: "s-1", Repo: "acme/app", LauncherID: "l-a", At: now.Add(-time.Hour), Result: launcher.ResultSent},
		{ID: "s-2", Repo: "acme/app", LauncherID: "l-a", At: now.Add(-2 * time.Hour), Result: launcher.ResultSent},
		{ID: "s-3", Repo: "acme/app", LauncherID: "l-a", At: now.Add(-25 * time.Hour), Result: launcher.ResultSent}, // yesterday's
	}
	ctx := context.Background()
	budget := func(n int) {
		t.Helper()
		if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.DailyStarts = n }); err != nil {
			t.Fatal(err)
		}
	}
	budget(3)
	if got := app.budgetReachedRows(ctx, "acme/app"); len(got) != 0 {
		t.Fatalf("one start left: %+v", got)
	}
	budget(2)
	got := app.budgetReachedRows(ctx, "acme/app")
	want := "No more agent starts today: 2 of 2 used. Raise “Agent starts a day” on Team › How much agents may do."
	if len(got) != 1 || got[0].Text != want || got[0].Link != "/r/acme/app/agents?open=atonce" {
		t.Fatalf("used up: %+v, want %q on Team", got, want)
	}
	db.mu.Lock()
	db.down = true
	db.mu.Unlock()
	if got := app.budgetReachedRows(ctx, "acme/app"); len(got) != 0 {
		t.Errorf("starts unreadable: %+v", got)
	}
}

// At the most Agent starts a day allows, there is nothing to raise: the
// line says to wait.
func TestStartsUsedUpTextAtTheMost(t *testing.T) {
	t.Parallel()
	got := startsUsedUpText(settings.MaxDailyStarts, settings.MaxDailyStarts)
	if strings.Contains(got, "Raise") || !strings.Contains(got, "already at its most") || !strings.HasPrefix(got, "No more agent starts today: ") {
		t.Errorf("at the most: %q", got)
	}
}

// repo_status's held names a used-up Agent starts a day with the numbers
// and the fix, read from the database, even on a server copy whose
// dispatcher never ran the repository (#3700). Once the starts are read,
// the dispatcher's own budget line (another copy's, or stale) isn't said
// as well; when they can't be read, it is.
func TestStartsUsedUpHeld(t *testing.T) {
	t.Parallel()
	app, _, db := launcherServer(t)
	db.saved["l-a"] = sealedLauncher(t, app, "l-a", "acme/app")
	now := time.Now().UTC()
	app.Now = func() time.Time { return now }
	db.starts = []launcher.Start{
		{ID: "s-1", Repo: "acme/app", LauncherID: "l-a", At: now.Add(-time.Hour), Result: launcher.ResultSent},
		{ID: "s-2", Repo: "acme/app", LauncherID: "l-a", At: now.Add(-2 * time.Hour), Result: launcher.ResultSent},
	}
	ctx := context.Background()
	budget := func(n int) {
		t.Helper()
		if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.DailyStarts = n }); err != nil {
			t.Fatal(err)
		}
	}
	const dispatcherLine = "Today's 2 starts are used up."
	held := func() []string {
		t.Helper()
		st, err := app.Router.Status(ctx, "acme/app")
		if err != nil {
			t.Fatal(err)
		}
		return app.statusFor(ctx, "acme/app", st).Held
	}
	has := func(lines []string, want string) bool {
		for _, l := range lines {
			if l == want {
				return true
			}
		}
		return false
	}
	want := "No more agent starts today: 2 of 2 used. Raise “Agent starts a day” on Team › How much agents may do."

	// No dispatcher here: the line still comes from the database.
	budget(2)
	if got := held(); !has(got, want) {
		t.Fatalf("used up, no dispatcher: held %q, want %q", got, want)
	}

	// The dispatcher's own budget line isn't said twice.
	app.Launch.Held = func(string) []dispatch.HeldReason {
		return []dispatch.HeldReason{{Why: dispatcherLine, Since: now, Code: dispatch.HoldBudget, Used: 2, Limit: 2}}
	}
	if got := held(); !has(got, want) || has(got, dispatcherLine) {
		t.Fatalf("used up, with dispatcher: held %q, want only %q", got, want)
	}

	// Raised since: starts are left, so neither line, not the stale one.
	budget(3)
	if got := held(); has(got, want) || has(got, dispatcherLine) {
		t.Fatalf("one start left: held %q", got)
	}

	// Starts unreadable: the dispatcher's line is kept, none made up.
	budget(2)
	db.mu.Lock()
	db.down = true
	db.mu.Unlock()
	if got := held(); has(got, want) || !has(got, dispatcherLine) {
		t.Fatalf("starts unreadable: held %q, want the dispatcher's %q", got, dispatcherLine)
	}
}
