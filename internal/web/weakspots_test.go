package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/weakspot"
	"github.com/mergepace/mergepace/internal/weakspot/presses"
)

// improveDB is a launcher store that also keeps the switch.
type improveDB struct {
	LauncherStore
	off map[string]bool
}

func (d *improveDB) WeakOff(_ context.Context, id string) (bool, error) { return d.off[id], nil }
func (d *improveDB) SetWeakOff(_ context.Context, id string, off bool, _ time.Time) error {
	d.off[id] = off
	return nil
}

func TestImproveSwitch(t *testing.T) {
	t.Parallel()
	o, _ := newOrgPageSite(t, "", nil, nil)
	db := &improveDB{LauncherStore: o.app.Launch.Store, off: map[string]bool{}}
	o.app.Launch.Store = db
	const at = "/w/fabrikam/settings"
	if _, page := o.get(at); strings.Contains(page, `id="improve"`) {
		t.Error("the switch shows on a server that doesn't count every workspace")
	}
	if code, _ := o.post(at, form("act", "improve-off")); code != http.StatusNotFound || len(db.off) != 0 {
		t.Errorf("turned off where there is nothing to: %d, %v", code, db.off)
	}
	o.app.Config.WeakSpots.Everyone = true
	_, page := o.get(at)
	wantIn(t, "on", page, "Help improve Mergepace", "Turn it off", "kept 90 days", "3 or more workspaces")
	if strings.Contains(strings.ToLower(page), "anonym") {
		t.Error("the row says the counts are anonymous, and they aren't")
	}
	code, page := o.post(at, form("act", "improve-off"))
	if code != http.StatusOK || !db.off[fabrikamID] {
		t.Fatalf("off: %d, %v", code, db.off)
	}
	wantIn(t, "off", page, "is off. What was counted for FABRIKAM is deleted.", "Turn it on")
	if code, _ = o.post(at, form("act", "improve-on")); code != http.StatusOK || db.off[fabrikamID] {
		t.Errorf("on again: %d, %v", code, db.off)
	}
}

// weakDB is a launcher store that also has weak spots.
type weakDB struct {
	*startsDB
	days []weakspot.Day
}

func (d *weakDB) WeakDays(context.Context, store.WeakWho, time.Time, time.Time, time.Time) ([]weakspot.Day, error) {
	return d.days, nil
}

func TestWeakListForTheImprover(t *testing.T) {
	t.Parallel()
	_, app, starts, _ := startInfoApp(t)
	wed := time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)
	db := &weakDB{startsDB: starts, days: []weakspot.Day{{Workspace: "secret-ws", Repo: "secret/app", Date: weakspot.Today(wed).AddDate(0, 0, -1),
		Spot: weakspot.Spot{Kind: weakspot.PromiseBroken, What: "idle_team"}, Count: 2, Chances: 9}}}
	app.Launch.Store = db
	start := launcher.Start{ID: "s-00000000e2", Repo: "acme/app", Role: launcher.RoleImprover, At: wed, Result: launcher.ResultSent}
	list := func(repo string) []weakspot.Item { return weakList(context.Background(), app, start, repo) }
	if got := list("acme/app"); got != nil {
		t.Errorf("with nothing counted: %+v", got)
	}
	app.Config.WeakSpots = config.WeakSpots{Everyone: true}
	for range 2 { // the same start may ask twice
		if got := list("Acme/App"); len(got) != 1 || got[0].What != "idle_team" || got[0].Where != "one or two workspaces" {
			t.Errorf("%+v", got)
		}
	}
	for _, other := range []string{"", "acme/server"} {
		if got := list(other); got != nil {
			t.Errorf("a start on another repository than %q got %+v", other, got)
		}
	}
	before := start
	before.ID, before.At = "s-00000000e1", wed.AddDate(0, 0, -3) // Sunday
	starts.starts = append(starts.starts, before)
	if got := list("acme/app"); len(got) != 1 {
		t.Errorf("last week's start took this week's: %+v", got)
	}
	starts.starts[len(starts.starts)-1].At = wed.AddDate(0, 0, -2) // Monday
	if got := list("acme/app"); got != nil {
		t.Errorf("a second start of the week got %+v", got)
	}
}

func TestWeakLook(t *testing.T) {
	t.Parallel()
	_, app, _, fl, _ := levelsSite(t)
	fl.setWorkspace(levels.ClaimMinutes, levels.Entry{Value: 45})
	app.LevelsChanged()
	got, err := WeakLook(context.Background(), app, "acme/app")
	if err != nil || got.Moved["claim_minutes"] != "down" || len(got.Differ) != 0 || !slices.Contains(got.Compared, "claim_minutes") {
		t.Errorf("%+v, %v", got, err)
	}
	fl.setFail(true)
	app.LevelsChanged()
	if got, err := WeakLook(context.Background(), app, "acme/app"); err == nil {
		t.Errorf("settings that can't be read say %+v", got)
	}
}

// Every setting a level can hold reaches the config the engine reads, or is
// read at the levels itself (levels.NoEffect's list): a new one in neither
// would save and change nothing.
func TestEveryLevelSettingIsCompared(t *testing.T) {
	t.Parallel()
	base := config.Default()
	other := map[levels.Setting]any{levels.Label: "x-ready", levels.Agents: levels.AgentRange{Fewest: 2, Most: 3}, levels.AimHours: 7.5,
		levels.ClaimMinutes: 45, levels.StartBudget: 33, levels.MaxOpenPerFolder: 7, levels.BranchName: "x-{task}", levels.Planner: config.PlannerQuestions,
		levels.Train: config.TrainOff, levels.TrainSize: 3, levels.TrainsAtOnce: "1", levels.MaxPerHour: 9, levels.FreshBase: !base.Merge.FreshBaseOn(),
		levels.FoldersFirst: !base.FoldersFirstOn(), levels.RerunFailedOnMain: !base.CI.RerunFailedOnMain, levels.ApprovalCarriesOver: true, levels.AutoRevert: true,
		levels.QAURL: "https://app.example", levels.StopAfterBreak: mergerule.StopOff,
		levels.Improver: config.ImproverLevels[len(config.ImproverLevels)-1], levels.QA: config.QALevels[len(config.QALevels)-1], levels.Ideas: config.IdeasLevels[len(config.IdeasLevels)-1],
		levels.TrustedStatuses: []config.TrustedStatus{{Name: "ci/x", By: "x"}}}
	for _, d := range levels.Defs() {
		name := d.Setting
		if levels.ReadAtLevels(name) {
			continue
		}
		v, ok := other[name]
		if !ok {
			t.Errorf("%s: give this test a value of it, or say in readAtLevels where it is read", name)
			continue
		}
		eff := levels.Effective{Settings: map[levels.Setting]levels.Resolved{name: {Value: v, Set: true}}, MergeSets: []levels.MergeSet{{Policy: base.Merge}}}
		cfg, _, err := effectiveConfig(base, eff)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if differ, compared := levels.NoEffect(eff, cfg); len(differ) != 0 || len(compared) != 1 {
			t.Errorf("%s: differs %v, compared %v", name, differ, compared)
		}
		if differ, _ := levels.NoEffect(eff, base); !slices.Equal(differ, []levels.Setting{name}) {
			t.Errorf("%s: an engine that never reads it isn't found: %v", name, differ)
		}
	}
}

func TestWeakTasksNeedARepository(t *testing.T) {
	t.Parallel()
	_, app, _, _ := startInfoApp(t)
	if got := WeakTasks(app, func(string) string { return "" }); got != nil {
		t.Errorf("no repository is named, and tasks go to %q", got.Repo)
	}
	if got := WeakTasks(app, func(string) string { return "o/server" }); got != nil {
		t.Error("no GitHub App can write issues, and tasks open")
	}
}

// The server counts a press where its routes are known: the pattern, never
// the address.
func TestPressesAreCountedInTheServer(t *testing.T) {
	t.Parallel()
	_, app, _, _, _ := levelsSite(t)
	if app.Launch.Presses != nil {
		t.Fatal("a server counts presses without being asked")
	}
	app.Launch.Presses = presses.New(app.Now)
	r := httptest.NewRequest(http.MethodPost, "/r/acme/app/settings", strings.NewReader("act=nothing"))
	r.Host = "localhost"
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Cookie", "session=x")
	w := httptest.NewRecorder()
	app.Handler().ServeHTTP(w, r)
	if w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("the form is answered %d, and this test needs a refusal", w.Code)
	}
	days := app.Launch.Presses.Take()
	if len(days) != 1 || days[0].Repo != "acme/app" || len(days[0].Counts) != 4 {
		t.Fatalf("%+v, want one press, by what could have gone wrong with it", days)
	}
	for _, c := range days[0].Counts {
		if !strings.HasPrefix(c.Spot.What, "POST /r/{owner}/{name}/settings ") || c.Tally.Chances != 1 || (c.Tally.Count == 1) != strings.HasSuffix(c.Spot.What, " 422") {
			t.Errorf("%+v", c)
		}
	}
}
