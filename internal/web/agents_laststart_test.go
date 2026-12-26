package web

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/launcher"
)

// recentStartsOnly is a LauncherStore that can't read older starts (no
// LastStartsReader): the rows fall back to the recent-starts window.
type recentStartsOnly struct{ LauncherStore }

// #3049: a launcher that has started anything says when it last did,
// even past the recent-starts window; "Not tested yet" is only for one
// that never started anything.
func TestAgentsLauncherLastStart(t *testing.T) {
	t.Parallel()

	app, u, db := launcherServer(t)
	const repo = "acme/app"
	now := time.Now().UTC().Truncate(time.Minute)
	old := now.Add(-2*startedAgainShown - time.Hour) // outside the window
	for _, id := range []string{"l-old", "l-new", "l-never", "l-failed", "l-conn"} {
		db.saved[id] = launcher.Launcher{ID: id, Repo: repo, Kind: "made", Role: launcher.RoleBuilder}
	}
	db.starts = []launcher.Start{
		// Started an agent days ago, then nothing: the issue's case.
		{Repo: repo, ID: "s-old", LauncherID: "l-old", Rule: "new_work", At: old, Result: launcher.ResultSent, CalledIn: old.Add(time.Minute)},
		// Started one an hour ago that hasn't called in yet.
		{Repo: repo, ID: "s-new", LauncherID: "l-new", Rule: "new_work", At: now.Add(-time.Hour), Result: launcher.ResultSent},
		// Only ever failed to send: it never started anything.
		{Repo: repo, ID: "s-failed", LauncherID: "l-failed", Rule: "new_work", At: old, Result: launcher.ResultFailed},
		// Tested and called back lately, after an older start.
		{Repo: repo, ID: "s-conn-old", LauncherID: "l-conn", Rule: "new_work", At: old, Result: launcher.ResultSent},
		{Repo: repo, ID: "s-conn", LauncherID: "l-conn", Rule: testRule, At: now.Add(-2 * time.Hour), Result: launcher.ResultSent, CalledIn: now.Add(-2*time.Hour + time.Minute)},
	}

	byName := func() map[string]agentStatus {
		t.Helper()
		rows, err := app.agentStatuses(repo, now)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]agentStatus{}
		for _, r := range rows {
			out[r.Name] = r
		}
		return out
	}
	rows := byName()
	for _, c := range []struct {
		id, status, detail string
	}{
		{"l-old", statusQuiet, "Last start " + pastClock(old, now) + "."},
		{"l-new", statusQuiet, "Last start " + pastClock(now.Add(-time.Hour), now) + "."},
		{"l-never", statusNotTested, "Press Test to check that it reaches your agent."},
		{"l-failed", statusNotTested, "Press Test to check that it reaches your agent."},
		{"l-conn", statusConnected, "Last start " + pastClock(now.Add(-2*time.Hour), now) + ". It called back at " + pastClock(now.Add(-2*time.Hour+time.Minute), now) + "."},
	} {
		if r := rows[c.id]; r.Status != c.status || r.Detail != c.detail {
			t.Errorf("%s: got %q %q, want %q %q", c.id, r.Status, r.Detail, c.status, c.detail)
		}
	}
	if r := rows["l-old"]; !r.LastSeen.Equal(old) {
		t.Errorf("l-old last seen %v, want its last start %v", r.LastSeen, old)
	}
	// A quiet launcher or agent is neither a problem nor a warning on the
	// page; a launcher sorts with Connected, an agent's Quiet above.
	quiet := agentRow{Name: "l-old", Status: statusQuiet, Class: statusClass(statusQuiet), IsLauncher: true}
	if c := quiet.StatusClass(); c != "idle" {
		t.Errorf("a launcher's Quiet class is %q, want idle", c)
	}
	agent := agentRow{Name: "octo/builder", Status: statusQuiet, Class: statusClass(statusQuiet)}
	if c := agent.StatusClass(); c != "idle" {
		t.Errorf("an agent's Quiet class is %q, want idle (neutral grey, #3271)", c)
	}
	sorted := []agentStatus{
		{Name: "l-quiet", Status: statusQuiet, IsLauncher: true, LastSeen: now},
		{Name: "l-conn", Status: statusConnected, IsLauncher: true, LastSeen: now.Add(-time.Minute)},
		{Name: "octo/builder", Status: statusQuiet, LastSeen: now.Add(-2 * time.Minute)},
		{Name: "octo/worker", Status: statusWorking, LastSeen: now.Add(-3 * time.Minute)},
	}
	sortStatuses(sorted)
	var order []string
	for _, a := range sorted {
		order = append(order, a.Name)
	}
	if got, want := strings.Join(order, ","), "octo/builder,octo/worker,l-quiet,l-conn"; got != want {
		t.Errorf("sorted %s, want %s (a launcher's Quiet with Connected)", got, want)
	}

	// The page shows it, in the viewer's local time.
	site := strings.TrimSuffix(u, "/api/v1/launchers")
	_, body := getTeam(t, http.DefaultClient, site+"/r/acme/app/agents")
	if !strings.Contains(body, `<span class="ui-pill idle">Quiet</span>`) || !strings.Contains(body, "Last start <time datetime=\""+old.Format(time.RFC3339)) {
		t.Errorf("page lacks l-old's neutral Quiet row with its last start in local time")
	}

	// A store that reads only the recent window still counts a start
	// inside it, and never claims a start it can't see. The page above
	// left its refresh running, which reads the store: let it finish
	// before swapping the store (a data race under -race on main).
	settleBackground(t, app)
	app.Launch.Store = recentStartsOnly{db}
	rows = byName()
	if r := rows["l-new"]; r.Status != statusQuiet {
		t.Errorf("recent window only: l-new %q, want %q", r.Status, statusQuiet)
	}
	if r := rows["l-old"]; r.Status != statusNotTested {
		t.Errorf("recent window only: l-old %q, want %q (its start isn't readable)", r.Status, statusNotTested)
	}
}

// withLastStart leaves a row about a test as it is: the test is what to
// look at.
func TestWithLastStartKeepsTestRows(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	at := now.Add(-time.Hour)
	for _, st := range []string{statusTesting, statusTestFailed, statusNoCallBack} {
		if s, d, _ := withLastStart(st, "detail", time.Time{}, at, now); s != st || d != "detail" {
			t.Errorf("%s: got %q %q, want it unchanged", st, s, d)
		}
	}
	if s, d, seen := withLastStart(statusNotTested, "Press Test", time.Time{}, time.Time{}, now); s != statusNotTested || d != "Press Test" || !seen.IsZero() {
		t.Errorf("never started: got %q %q %v, want not tested", s, d, seen)
	}
}
