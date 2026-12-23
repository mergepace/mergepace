package web

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agents"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/settings"
)

// agentLaunchersDB is fakeLaunchers that keeps each agent's launcher, as
// store.DB does (AgentLauncherStore).
type agentLaunchersDB struct {
	*fakeLaunchers
	mu    sync.Mutex
	byAgt map[string]string
	// lastStart: each agent's last start ID (AgentStarts, #1966).
	lastStart map[string]string
	// noRow: NoteAgentLauncher finds no row for the name; notes counts
	// its calls.
	noRow bool
	notes int
}

func (f *agentLaunchersDB) NoteAgentLauncher(_ context.Context, repo, name, startID string) (bool, error) {
	f.mu.Lock()
	f.notes++
	noRow := f.noRow
	f.mu.Unlock()
	if noRow {
		return false, nil // the agents seen don't have the name's row
	}
	f.fakeLaunchers.mu.Lock()
	id := ""
	for _, st := range f.starts {
		if strings.EqualFold(st.Repo, repo) && st.ID == startID {
			id = st.LauncherID
		}
	}
	f.fakeLaunchers.mu.Unlock()
	if id == "" {
		return false, nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.byAgt == nil {
		f.byAgt = map[string]string{}
	}
	f.byAgt[name] = id
	if f.lastStart == nil {
		f.lastStart = map[string]string{}
	}
	f.lastStart[name] = startID
	return true, nil
}

func (f *agentLaunchersDB) AgentLaunchers(context.Context, string) (map[string]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return maps.Clone(f.byAgt), nil
}

func (f *agentLaunchersDB) AgentStarts(context.Context, string) (map[string]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return maps.Clone(f.lastStart), nil
}

// stillKind is a launcher kind that says what still runs once paused.
type stillKind struct{ *launcher.Fake }

func (stillKind) StillRuns() string { return "Its own timer still runs." }

// Pausing an agent holds its access key (another name on the same key
// gets agent_paused, an agent on its own key goes on) and pauses the
// launcher that started it; the Agents page says what else it pauses and
// what still runs; Resume, even from the other name, undoes all of it (#1335).
func TestAgentPauseByKeyAndLauncher(t *testing.T) {
	t.Parallel()

	app, u, db := launcherServer(t)
	setModeForTest(t, app, "acme/app", settings.ModeFull) // not a new repository: it starts in Watch only (#1612)
	api := strings.TrimSuffix(u, "/launchers")
	ldb := &agentLaunchersDB{fakeLaunchers: db}
	app.Launch.Store = ldb
	app.Launch.Kinds.Register(stillKind{&launcher.Fake{KindName: "still"}})
	const repo = "acme/app"
	db.saved["l-a"] = launcher.Launcher{ID: "l-a", Repo: repo, Kind: "still", Role: launcher.RoleBuilder, RunsAs: "octo"}
	db.starts = append(db.starts, launcher.Start{ID: "s-00000000aa", Repo: repo, LauncherID: "l-a", Role: launcher.RoleBuilder, At: time.Now()})
	key, own := agentToken(t, app, repo), agentToken(t, app, repo)
	next := func(tok, agent string) string {
		t.Helper()
		code, body := call(t, "POST", api+"/next", tok, `{"repo":"acme/app","agent":"`+agent+`"}`)
		if code != http.StatusOK {
			t.Fatalf("next for %s: %d %s", agent, code, body)
		}
		return body
	}
	next(key, "b1-s-00000000aa")
	next(key, "b2")
	next(own, "b3")
	if got := ldb.byAgt["b1"]; got != "l-a" {
		t.Fatalf("b1's launcher %q", got)
	}
	detail := func(name string) agentStatus {
		t.Helper()
		rows, err := app.agentStatuses(repo, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			if r.Name == name {
				return r
			}
		}
		t.Fatalf("no row for %s in %+v", name, rows)
		return agentStatus{}
	}
	if a := strings.Join(detail("b1").Also, "|"); a != "This also pauses: b2" {
		t.Fatalf("b1 before pausing: %q", a)
	}

	if err := app.setAgentPause(repo, "b1", "octo", true); err != nil {
		t.Fatal(err)
	}
	p := app.Settings.For(repo).PausedAgents
	if len(p) != 1 || p[0].Name != "b1" || p[0].Key == "" || p[0].Launcher != "l-a" {
		t.Fatalf("paused %+v", p)
	}
	if !db.saved["l-a"].Paused {
		t.Fatal("the launcher isn't paused")
	}
	if evs := launcherEvents(app); len(evs) != 1 || evs[0].Kind != events.LauncherPaused || evs[0].Agent != "octo" {
		t.Fatalf("launcher events %+v", evs)
	}
	if body := next(key, "renamed"); !strings.Contains(body, WhyAgentPaused) || !strings.Contains(body, "with the agent b1") {
		t.Fatalf("a new name on the paused key: %s", body)
	}
	if body := next(own, "b3"); strings.Contains(body, WhyAgentPaused) {
		t.Fatalf("an agent on its own key: %s", body)
	}
	if r := detail("b1"); !r.Paused || r.Detail != "Paused · gets no new tasks · its connection starts no new runs here" || r.StillRuns != "Its own timer still runs." || r.Also != nil {
		t.Fatalf("b1 paused: %+v", r)
	}
	if r := detail("b2"); !r.Paused || r.Status != statusPaused || !strings.Contains(r.Detail, "Paused with b1") {
		t.Fatalf("b2 paused through the key: %+v", r)
	}

	// Resume from the other name undoes the pause, its key and its launcher.
	if err := app.setAgentPause(repo, "b2", "hubot", false); err != nil {
		t.Fatal(err)
	}
	if p := app.Settings.For(repo).PausedAgents; len(p) != 0 {
		t.Fatalf("still paused %+v", p)
	}
	if db.saved["l-a"].Paused {
		t.Fatal("the launcher is still paused")
	}
	if body := next(key, "renamed"); strings.Contains(body, WhyAgentPaused) {
		t.Fatalf("after resuming: %s", body)
	}

	// A launcher paused already stays paused when the agent resumes.
	db.saved["l-a"] = launcher.Launcher{ID: "l-a", Repo: repo, Kind: "still", Role: launcher.RoleBuilder, Paused: true}
	if err := app.setAgentPause(repo, "b1", "octo", true); err != nil {
		t.Fatal(err)
	}
	if p := app.Settings.For(repo).PausedAgents; len(p) != 1 || p[0].Launcher != "" {
		t.Fatalf("paused %+v", p)
	}
	if err := app.setAgentPause(repo, "b1", "octo", false); err != nil {
		t.Fatal(err)
	}
	if !db.saved["l-a"].Paused {
		t.Fatal("resuming the agent resumed a launcher paused on its own")
	}
}

// twoRunsOneLauncher is a server where b1-s-00000000aa and r1-s-00000000bb
// (two runs of launcher l-a) and b9 (no launcher) have asked for work.
func twoRunsOneLauncher(t *testing.T) (*Server, *fakeLaunchers) {
	t.Helper()
	app, u, db := launcherServer(t)
	api := strings.TrimSuffix(u, "/launchers")
	app.Launch.Store = &agentLaunchersDB{fakeLaunchers: db}
	const repo = "acme/app"
	// Not a new repository (#1465): these tests are about pauses, so the
	// agents' first calls don't save Small for it.
	app.newSeen.first(repo)
	db.saved["l-a"] = launcher.Launcher{ID: "l-a", Repo: repo, Kind: "pasted", Role: launcher.RoleBuilder, RunsAs: "octo"}
	db.starts = append(db.starts,
		launcher.Start{ID: "s-00000000aa", Repo: repo, LauncherID: "l-a", Role: launcher.RoleBuilder, At: time.Now()},
		launcher.Start{ID: "s-00000000bb", Repo: repo, LauncherID: "l-a", Role: launcher.RoleBuilder, At: time.Now()})
	// The two runs' calls are saved in the background (call-ins); wait
	// for both, so no worker is still reading the store when a test
	// swaps it.
	saved := make(chan string, 2)
	app.Launch.callIns.handled = func(_, id string) {
		select {
		case saved <- id:
		default:
		}
	}
	for _, a := range []string{"b1-s-00000000aa", "r1-s-00000000bb", "b9"} {
		if code, body := call(t, "POST", api+"/next", agentToken(t, app, repo), `{"repo":"acme/app","agent":"`+a+`"}`); code != http.StatusOK {
			t.Fatalf("next for %s: %d %s", a, code, body)
		}
	}
	for range 2 {
		select {
		case <-saved:
		case <-time.After(30 * time.Second):
			t.Fatal("the runs' call-ins weren't saved")
		}
	}
	return app, db
}

// Two runs of one launcher, both paused through the page: the launcher is
// resumed only once both are resumed, in either order, and both rows say
// their launcher starts no new runs (#1335).
func TestAgentResumeKeepsSharedLauncher(t *testing.T) {
	t.Parallel()

	for _, order := range [][2]string{{"b1", "r1"}, {"r1", "b1"}} {
		t.Run(order[0]+" first", func(t *testing.T) {
			app, db := twoRunsOneLauncher(t)
			const repo = "acme/app"
			for _, a := range []string{"b1", "r1"} {
				if err := app.setAgentPause(repo, a, "octo", true); err != nil {
					t.Fatal(err)
				}
			}
			for _, p := range app.Settings.For(repo).PausedAgents {
				if p.Launcher != "l-a" {
					t.Fatalf("%s's pause keeps no launcher: %+v", p.Name, p)
				}
			}
			rows, err := app.agentStatuses(repo, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range rows {
				if (r.Name == "b1" || r.Name == "r1") && !strings.Contains(r.Detail, "its connection starts no new runs here") {
					t.Errorf("%s: %q", r.Name, r.Detail)
				}
			}
			if err := app.setAgentPause(repo, order[0], "octo", false); err != nil {
				t.Fatal(err)
			}
			if !db.saved["l-a"].Paused {
				t.Fatalf("resumed while %s's pause holds it", order[1])
			}
			if err := app.setAgentPause(repo, order[1], "octo", false); err != nil {
				t.Fatal(err)
			}
			if db.saved["l-a"].Paused {
				t.Fatal("still paused once no pause holds it")
			}
		})
	}
}

// A pause that is refused, or that changes nothing because another server
// copy paused the agent meanwhile, leaves the launcher as it was (#1335).
func TestAgentPauseRefusedLeavesLauncher(t *testing.T) {
	t.Parallel()

	const repo = "acme/app"
	t.Run("limit", func(t *testing.T) {
		app, db := twoRunsOneLauncher(t)
		now := time.Now()
		if _, _, err := app.Settings.Update(repo, func(st *settings.Settings) {
			for i := range settings.MaxPausedAgents {
				st.PauseAgent(fmt.Sprintf("x%d", i), "octo", now)
			}
		}); err != nil {
			t.Fatal(err)
		}
		err := app.setAgentPause(repo, "b1", "octo", true)
		var pe *pauseErr
		if !errors.As(err, &pe) || pe.code != http.StatusUnprocessableEntity {
			t.Fatalf("got %v", err)
		}
		if db.saved["l-a"].Paused || len(launcherEvents(app)) != 0 {
			t.Fatalf("a refused pause paused the launcher: %+v", launcherEvents(app))
		}
	})
	t.Run("paused meanwhile", func(t *testing.T) {
		app, db := twoRunsOneLauncher(t)
		calls := 0
		app.Settings.Fresh = func(string) {
			// The second read is Update's: another copy has just paused
			// b1, with no launcher.
			if calls++; calls == 2 {
				st := app.Settings.For(repo)
				st.PauseAgent("b1", "hubot", time.Now())
				app.Settings.Adopt(repo, st, true)
			}
		}
		if err := app.setAgentPause(repo, "b1", "octo", true); err != nil {
			t.Fatal(err)
		}
		// The other copy's pause stays, and keeps the launcher this
		// press paused, so b1 is never paused while its launcher runs.
		if p := app.Settings.For(repo).AgentPaused("b1"); p == nil || p.By != "hubot" || p.Launcher != "l-a" {
			t.Fatalf("pause %+v", p)
		}
		if !db.saved["l-a"].Paused {
			t.Fatal("b1 is paused while its launcher runs")
		}
		// Resume undoes both.
		if err := app.setAgentPause(repo, "b1", "octo", false); err != nil {
			t.Fatal(err)
		}
		if app.Settings.For(repo).AgentPaused("b1") != nil || db.saved["l-a"].Paused {
			t.Fatalf("after Resume: pause %+v, launcher paused %v", app.Settings.For(repo).AgentPaused("b1"), db.saved["l-a"].Paused)
		}
	})
	t.Run("double press", func(t *testing.T) {
		app, db := twoRunsOneLauncher(t)
		calls := 0
		app.Settings.Fresh = func(string) {
			// Between the first press pausing the launcher and its
			// save, a second press for b1 runs all the way through: it
			// finds the launcher paused already.
			if calls++; calls == 2 {
				if err := app.setAgentPause(repo, "b1", "octo", true); err != nil {
					t.Error(err)
				}
			}
		}
		if err := app.setAgentPause(repo, "b1", "octo", true); err != nil {
			t.Fatal(err)
		}
		app.Settings.Fresh = nil
		p := app.Settings.For(repo).AgentPaused("b1")
		if p == nil || p.Launcher != "l-a" || !db.saved["l-a"].Paused {
			t.Fatalf("pause: %+v, launcher paused: %v", p, db.saved["l-a"].Paused)
		}
		if err := app.setAgentPause(repo, "b1", "octo", false); err != nil {
			t.Fatal(err)
		}
		if app.Settings.For(repo).AgentPaused("b1") != nil || db.saved["l-a"].Paused {
			t.Fatalf("after Resume: pause %+v, launcher paused %v", app.Settings.For(repo).AgentPaused("b1"), db.saved["l-a"].Paused)
		}
	})
}

// When the agents seen can't be read, nothing is paused, so a pause never
// holds less than it says.
func TestAgentPauseIdentityUnread(t *testing.T) {
	t.Parallel()

	app, _, _ := launcherServer(t)
	app.SeenAgents = &agents.Book{Store: &brokenAgents{}}
	err := app.setAgentPause("acme/app", "b1", "octo", true)
	var pe *pauseErr
	if !errors.As(err, &pe) || pe.code != http.StatusServiceUnavailable || len(app.Settings.For("acme/app").PausedAgents) != 0 {
		t.Fatalf("got %v, paused %+v", err, app.Settings.For("acme/app").PausedAgents)
	}
}
