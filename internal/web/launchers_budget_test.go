package web

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/settings"
)

func TestStartBudget(t *testing.T) {
	t.Parallel()

	app, u, db := launcherServer(t)
	db.saved["l-a"] = sealedLauncher(t, app, "l-a", "acme/app")
	now := time.Now().UTC()
	db.starts = []launcher.Start{
		{ID: "s-1", Repo: "acme/app", LauncherID: "l-a", At: now.Add(-time.Hour), Result: launcher.ResultSent},
		{ID: "s-2", Repo: "acme/app", LauncherID: "l-a", At: now.Add(-2 * time.Hour), Result: launcher.ResultFailed},
		{ID: "s-3", Repo: "acme/app", LauncherID: "l-a", At: now.Add(-25 * time.Hour), Result: launcher.ResultSent}, // yesterday's
	}
	list := func() launcherList {
		t.Helper()
		_, body := call(t, "GET", u+"?repo=acme/app", sharedToken, "")
		var l launcherList
		decodeJSON(t, body, &l)
		return l
	}
	// The server's budget until the repository saves its own (on the Rules
	// page: here, straight into its settings).
	if l := list(); l.StartBudget != 24 || l.StartsToday != 2 || l.BudgetLeft != 22 {
		t.Fatalf("server's: %+v", l.budgetView)
	}
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.DailyStarts = 3 }); err != nil {
		t.Fatal(err)
	}
	if l := list(); l.StartBudget != 3 || l.StartsToday != 2 || l.BudgetLeft != 1 || l.StartsPaused {
		t.Fatalf("saved 3: %+v", l.budgetView)
	}
	// Used up: none left, never below 0.
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.DailyStarts = 1 }); err != nil {
		t.Fatal(err)
	}
	if l := list(); l.BudgetLeft != 0 {
		t.Fatalf("left %d, want 0", l.BudgetLeft)
	}
}

// No token changes the start budget (projects design, "Only people change
// settings"): POST /api/v1/launchers/settings is refused with the agents'
// sentence for the server-wide key and an access key alike, whatever the
// body, while the repository's ID can't be read too, and nothing is saved
// or logged.
func TestStartBudgetRefusesTokens(t *testing.T) {
	t.Parallel()

	app, u, _ := launcherServer(t)
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.DailyStarts = 7 }); err != nil {
		t.Fatal(err)
	}
	before, _ := app.Settings.Get("acme/app")
	key := agentToken(t, app, "acme/app")
	for _, token := range []string{sharedToken, key} {
		for _, body := range []string{
			`{"repo":"acme/app","start_budget":3}`,
			`{"repo":"acme/app","start_budget":0}`,
			`{"repo":"acme/app","start_budget":1001}`,
			`{"repo":"nope","start_budget":5}`,
			`not json`,
		} {
			code, got := call(t, "POST", u+"/settings", token, body)
			if code != http.StatusForbidden || !strings.Contains(got, msgAgentsCantChangeSettings) || !strings.Contains(got, "Merging page") {
				t.Errorf("%s with %s: %d %s; want 403 with the agents' sentence", body, token[:4], code, got)
			}
		}
	}
	// While the repository's ID can't be read: refused the same way, not
	// "try again".
	app.Settings.CurrentID = func(context.Context, string) (string, string) { return "", "" }
	if code, got := call(t, "POST", u+"/settings", sharedToken, `{"repo":"acme/app","start_budget":3}`); code != http.StatusForbidden || !strings.Contains(got, msgAgentsCantChangeSettings) {
		t.Errorf("ID unknown: %d %s; want 403", code, got)
	}
	if after, _ := app.Settings.Get("acme/app"); after.DailyStarts != 7 || after.UpdatedBy != before.UpdatedBy || !after.UpdatedAt.Equal(before.UpdatedAt) {
		t.Fatalf("a refused change was saved: %+v", after)
	}
	if evs := budgetEvents(app); len(evs) != 0 {
		t.Fatalf("a refused change was logged: %+v", evs)
	}
}

// The daily start budget is read for the repository with its current ID
// (#1124): a replaced repository has the server's, and while the ID can't
// be read it is 0.
func TestStartBudgetRepoID(t *testing.T) {
	t.Parallel()

	app, h := idApp(t, func(st *settings.Settings) { st.DailyStarts = 3 })
	ctx := context.Background()
	if n := app.startBudget(ctx, "acme/app"); n != 3 {
		t.Fatalf("own: %d, want 3", n)
	}
	h.set("acme/app", "43")
	if n := app.startBudget(ctx, "acme/app"); n != app.Settings.Base.Pace.DailyStarts {
		t.Fatalf("replaced: %d, want the server's %d", n, app.Settings.Base.Pace.DailyStarts)
	}
	h.set("acme/app", "")
	if n := app.startBudget(ctx, "acme/app"); n != 0 {
		t.Fatalf("ID unknown: %d, want 0", n)
	}
	// The budget view says why, not just a budget of 0.
	if v := app.budgetOf(ctx, "acme/app", nil, nil); !v.StartsPaused || !strings.Contains(v.StartsPausedWhy, "ID") {
		t.Fatalf("ID unknown: budget view %+v; want starts paused, saying the ID can't be read", v)
	}
}
