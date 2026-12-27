package web

import (
	"os"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/stats"
)

// TestTaskPanelBrowser opens tasks in a side panel in a real browser
// (e2e/taskpanel.mjs): from Work, Today, the Report and Needs you, with the
// keyboard, its address and Back, and the page when a panel can't be loaded. It
// runs only with MERGEPACE_E2E=1 (e2e/README.md).
func TestTaskPanelBrowser(t *testing.T) {
	if os.Getenv("MERGEPACE_E2E") != "1" {
		t.Skip("browser test: set MERGEPACE_E2E=1 (see e2e/README.md)")
	}
	t.Parallel()
	st, _ := trackerSite(t)
	app := st.app
	app.Config.AppErrors.Orgs = []string{"acme"}
	now := time.Now()
	app.Launch.Store = &stopLaunchers{startsDB: newStartsDB(launcher.Start{ID: "s-00000000d1", Repo: "acme/app", LauncherID: "l-x", Role: launcher.RoleBuilder, Rule: "new_work",
		At: now.Add(-12 * time.Minute), Result: launcher.ResultSent})}
	evs := []events.Event{
		{At: now.Add(-12 * time.Minute), Repo: "acme/app", Kind: events.ClaimGranted, Agent: "octo/builder-a-s-00000000d1", Task: "#41"},
		{At: now.Add(-50 * time.Minute), Repo: "acme/app", Kind: events.ClaimGranted, Agent: "octo/builder-b", Task: "#42"},
		{At: now.Add(-20 * time.Minute), Repo: "acme/app", Kind: events.PROpened, Task: "#42", PR: 7},
	}
	app.Why = fakeWhy{evs: evs}
	src := settings.Sources{GitHub: true, Builtin: true}
	if _, _, err := app.Settings.Update("acme/app", func(s *settings.Settings) { s.Sources = &src }); err != nil {
		t.Fatal(err)
	}
	seedCards(app, liveData{Repo: "acme/app", CanAllow: true,
		Queue: []route.Queued{{Task: route.Task{Ref: "#43", Title: "Work shows who merges next and why"}, WaitsFor: "PR #8"}},
		Working: []working{{Lease: lease.Lease{Agent: "octo/builder-a-s-00000000d1", Task: "#41", Paths: []string{"web/search/**"}, Granted: now.Add(-12 * time.Minute), LastSeen: now},
			Title: "Search finds archived projects"}},
		Over: overview{Pulls: []overviewPull{
			{Number: 7, Title: "Show required checks that never started", Link: "https://github.com/acme/app/pull/7", Phase: stats.PhaseTests, State: "Tests running", Tasks: []int{42}, ByAgent: true},
			{Number: 8, Title: "A second merge train runs on top of the first", Link: "https://github.com/acme/app/pull/8", Phase: stats.PhaseReady, State: "Ready to merge", ByAgent: true}}},
		Merges: []mergeSeen{{PR: 6, At: now.Add(-time.Minute), Title: "Slow page lines say what they waited for"}}, MergesKnown: true,
	})
	runE2E(t, "taskpanel.mjs", "E2E_BASE="+st.srv.URL, "E2E_COOKIE="+cookieLine(st.srv.URL, st.c))
}
