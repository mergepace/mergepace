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
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/weakspot/presses"
	"github.com/mergepace/mergepace/internal/workspaces"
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
	o, f := newOrgPageSite(t, "", nil, nil)
	db := &improveDB{LauncherStore: o.app.Launch.Store, off: map[string]bool{}}
	o.app.Launch.Store = db
	const at = "/w/fabrikam/settings"
	if code, _ := o.post(at, form("act", "improve-off")); code != http.StatusNotFound || len(db.off) != 0 {
		t.Errorf("turned off where there is nothing to: %d, %v", code, db.off)
	}
	o.app.Config.WeakSpots.Everyone = true
	code, page := o.post(at, form("act", "improve-off"))
	wantIn(t, "off", page, "is off. What was counted for FABRIKAM is deleted.", "Turn it on")
	if code != http.StatusOK || !db.off[fabrikamID] || strings.Contains(strings.ToLower(page), "anonym") {
		t.Errorf("off: %d, %v, or the page calls the counts anonymous", code, db.off)
	}
	// So does a workspace with no connected account.
	f.add(workspaces.Workspace{ID: "0192f0a0-0000-7000-8000-0000000000b9", Name: "Fresh", Slug: "fresh", MadeBy: workspaces.Person{ID: "1", Login: "octo"}})
	wantIn(t, "no account", mustGet(t, o, "/w/fresh/settings?open=improve"), `id="feature-improve"`, `data-panel="improve"`, "Turn it off")
	// A member of the organization who isn't an admin deletes nothing.
	db.off = map[string]bool{}
	o.role(acmeMember, http.StatusOK)
	o.perm("write")
	if code, page := o.post(at, form("act", "improve-off")); code != http.StatusForbidden || len(db.off) != 0 || strings.Contains(page, "Turn it off") {
		t.Errorf("a member: %d, %v", code, db.off)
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
	r := httptest.NewRequest(http.MethodPost, "/r/acme/app/settings/merge", strings.NewReader("action=answer:nope&page=first"))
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
		if !strings.HasPrefix(c.Spot.What, "POST /r/{owner}/{name}/settings/merge ") || c.Tally.Chances != 1 || (c.Tally.Count == 1) != strings.HasSuffix(c.Spot.What, " 422") {
			t.Errorf("%+v", c)
		}
	}
}
