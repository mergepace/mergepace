package web

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
)

// heldLevels gives app a database of levels with the switch still off: a
// save writes the repository's level as well as repo_settings, and
// decisions read repo_settings as before.
func heldLevels(app *Server) *fakeLevels {
	fl := &fakeLevels{version: 1}
	app.levelsRepoOf = func(context.Context, string, repoIDRead) (store.Repository, error) {
		return store.Repository{Host: "github.com", OwnerID: "5", RepoID: "9", OwnerLogin: "acme", Name: "acme/app"}, nil
	}
	app.UseLevels(func(context.Context) bool { return false }, func() LevelsStore { return fl })
	return fl
}

// heldWritten is each setting the saves made wrote, with its last value
// (nil: it follows the level above again).
func heldWritten(fl *fakeLevels) map[levels.Setting]any {
	out := map[levels.Setting]any{}
	for _, s := range fl.savesMade() {
		for _, c := range s.changes {
			out[c.Setting] = c.Value
		}
	}
	return out
}

// Agent starts a day is held at levels now (#3673): its save writes the
// repository's level as well as repo_settings, while the switch is off.
// Settings levels don't hold (the planner's starts a day here) are saved
// to repo_settings alone, as before.
func TestHeldOnlyLevelSettings(t *testing.T) {
	t.Parallel()

	_, app := settingsSite(t)
	fl := heldLevels(app)
	if _, _, err := app.updateHeld(context.Background(), heldBy{}, "acme/app", func(st *settings.Settings) { st.DailyStarts = 5 }); err != nil {
		t.Fatal(err)
	}
	if st, _ := app.Settings.Get("acme/app"); st.DailyStarts != 5 {
		t.Fatalf("budget not saved: %d", st.DailyStarts)
	}
	if w := heldWritten(fl); len(w) != 1 || w[levels.StartBudget] != 5 {
		t.Fatalf("saved %v at the repository's level, want the start budget 5 alone", w)
	}
	n := len(fl.savesMade())
	if _, _, err := app.updateHeld(context.Background(), heldBy{}, "acme/app", func(st *settings.Settings) { st.PlannerDaily = 2 }); err != nil {
		t.Fatal(err)
	}
	if st, _ := app.Settings.Get("acme/app"); st.PlannerDaily != 2 {
		t.Fatalf("planner starts not saved: %d", st.PlannerDaily)
	}
	if m := len(fl.savesMade()); m != n {
		t.Fatalf("%d saves at levels for a setting they don't hold", m-n)
	}
}

// "Only stricter" above: a looser value is refused, a stricter one and
// "use the level above's" are not. A setting a level above locks can't be
// set, but can follow the lock.
func TestHeldAllowed(t *testing.T) {
	t.Parallel()

	server := serverLevelOf(config.Default())
	org := &store.StoredLevel{Level: levels.Level{Ref: levelsOrg, Settings: map[levels.Setting]levels.Entry{
		levels.Agents: {Value: levels.AgentRange{Fewest: 1, Most: 2}, Lock: levels.Stricter},
		levels.Label:  {Value: "ready", Lock: levels.Locked},
	}}}
	chain := store.StoredChain{Org: org, Repo: &store.StoredLevel{Level: levels.Level{Ref: levelsRepo}}}
	for name, tc := range map[string]struct {
		c    store.Change
		want string
	}{
		"looser":           {store.Change{Setting: levels.Agents, Op: store.SetValue, Value: levels.AgentRange{Fewest: 1, Most: 4}}, "This repository may only make agents at the same time stricter (from the workspace)"},
		"stricter":         {store.Change{Setting: levels.Agents, Op: store.SetValue, Value: levels.AgentRange{Fewest: 1, Most: 1}}, ""},
		"follow the floor": {store.Change{Setting: levels.Agents, Op: store.UseParent}, ""},
		"locked":           {store.Change{Setting: levels.Label, Op: store.SetValue, Value: "go"}, "Task label is locked by the workspace"},
		"follow the lock":  {store.Change{Setting: levels.Label, Op: store.UseParent}, ""},
		"open":             {store.Change{Setting: levels.ClaimMinutes, Op: store.SetValue, Value: 90}, ""},
		"invalid":          {store.Change{Setting: levels.ClaimMinutes, Op: store.SetValue, Value: -1}, "must be a whole number of minutes from 10 to 1440"},
	} {
		err := heldAllowed(chain, server, []store.Change{tc.c})
		switch {
		case tc.want == "" && err != nil:
			t.Errorf("%s: refused: %v", name, err)
		case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
	}
}

func TestHeldVersionsText(t *testing.T) {
	t.Parallel()

	l := &store.StoredLevel{Versions: map[levels.Setting]int64{levels.Mode: 2, levels.Agents: 7}}
	text := heldVersions(l)
	if text != "agents:7,mode:2" {
		t.Fatalf("text %q", text)
	}
	if got, ok := parseHeldVersions(text); !ok || !reflect.DeepEqual(got, l.Versions) {
		t.Fatalf("read back %v %v", got, ok)
	}
	if got, ok := parseHeldVersions(heldVersions(nil)); !ok || len(got) != 0 {
		t.Fatalf("none: %v %v", got, ok)
	}
	for _, bad := range []string{"", "mode", "mode:x", "mode:-1", "mode:1,mode:2", ":1"} {
		if _, ok := parseHeldVersions(bad); ok {
			t.Errorf("%q read", bad)
		}
	}
}
