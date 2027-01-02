package wspages

import (
	"slices"
	"testing"

	"github.com/mergepace/mergepace/internal/featurelist"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/web/panels"
	"github.com/mergepace/mergepace/internal/web/ui"
)

func TestDiffers(t *testing.T) {
	t.Parallel()
	sets := []levels.Setting{levels.Agents, levels.Merge}
	for _, tc := range []struct {
		name       string
		names      map[levels.Setting][]string
		seen       int
		text, tone string
	}{
		{"not known", nil, 3, "", ""},
		{"none", map[levels.Setting][]string{}, 3, "Same everywhere", ""},
		{"another setting", map[levels.Setting][]string{levels.Mode: {"a/b"}}, 3, "Same everywhere", ""},
		{"one, twice", map[levels.Setting][]string{levels.Agents: {"a/b"}, levels.Merge: {"A/b"}}, 3, "1 of 3 changed something here", ui.ToneWarn},
		{"two", map[levels.Setting][]string{levels.Agents: {"a/b", "a/c"}}, 2, "2 of 2 changed something here", ui.ToneWarn},
	} {
		if text, tone := Differs(sets, tc.names, tc.seen); text != tc.text || tone != tc.tone {
			t.Errorf("%s: %q %q, want %q %q", tc.name, text, tone, tc.text, tc.tone)
		}
	}
}

// What a repository's row says about each state.
func TestRepoRow(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		r           Repo
		line, value string
	}{
		{Repo{Known: true, Merged: 9}, "9 merged this week.", "All good"},
		{Repo{Known: true, Merged: -1, Agents: 1, Needs: 1}, "1 agent working.", "1 needs you"},
		{Repo{Known: true, Merged: 0, Agents: 2, Needs: 3}, "2 agents working. 0 merged this week.", "3 need you"},
		{Repo{Known: true, Merged: -1, Needs: 3, Red: true, State: "Tests failing on main"}, "", "Tests failing on main"},
		{Repo{Known: true, Merged: -1, State: "No tasks"}, "", "No tasks"},
		{Repo{Merged: -1}, "", "No numbers yet"},
		{Repo{Known: true, Merged: -1, Agents: 1, State: Paused}, "1 agent working.", "Paused"},
		{Repo{Known: true, Merged: 2, Needs: 3, State: StartsPaused}, "2 merged this week. 3 things need you.", "Starts paused"},
		{Repo{Known: true, Merged: -1, Needs: 3, Red: true, State: Paused}, "", "Paused"}, // the caller gives a red one its own words
	} {
		if row := tc.r.Row(); row.Line != tc.line || row.Value != tc.value {
			t.Errorf("%+v: %q, %q; want %q, %q", tc.r, row.Line, row.Value, tc.line, tc.value)
		}
	}
}

// Every value of Defaults leads back to the one row it is under.
func TestHolder(t *testing.T) {
	t.Parallel()
	for id, want := range map[string]string{"level": "defaults", "z_train": "defaults", "atonce": "d4", "broken": "d2", "z_bn": "d7", "addrule": "d5"} {
		if f, ok := Holder(id); !ok || f.ID != want {
			t.Errorf("%s is under %q, want %q", id, f.ID, want)
		}
	}
	if f, ok := Holder("d4"); ok {
		t.Errorf("a row of its own is under %s", f.ID)
	}
	under := map[string]string{}
	for _, s := range featurelist.Sections(featurelist.Defaults) {
		for _, f := range s.Features {
			for _, h := range held(f)[1:] {
				if under[h.ID] != "" {
					t.Errorf("%s is under %s and %s", h.ID, under[h.ID], f.ID)
				}
				under[h.ID] = f.ID
			}
			for _, id := range f.Holds {
				h, ok := featurelist.ByID(id)
				part := slices.ContainsFunc(h.Asks, func(a featurelist.Ask) bool { _, is := panels.SettingOf(a.Key); return is })
				if !ok || len(h.Settings) == 0 && !part {
					t.Errorf("%s holds %q, which saves no setting", f.ID, id)
				}
			}
		}
	}
	if got := PanelOf(levels.Merge); got != "level" {
		t.Errorf("merge is saved in %q", got)
	}
}

// A repository's row has a Setup button that says how many steps are left.
func TestRepoRowSetupButton(t *testing.T) {
	t.Parallel()
	for left, want := range map[int]string{-1: "Setup: checking", 0: "Setup: done", 1: "Setup: 1 left", 4: "Setup: 4 left"} {
		r := Repo{Name: "acme/app", Known: true, Merged: -1, Setup: SetupButton{Page: "/r/acme/app/setup?open=setup", Panel: "/r/acme/app/panel/setup", Left: left}}
		a := r.Row().Action
		if a == nil || a.Label != want || a.Get != "/r/acme/app/panel/setup" || a.Target != "#panel" || a.Href != "/r/acme/app/setup?open=setup" {
			t.Errorf("%d left: %+v, want %q", left, a, want)
		}
	}
	if a := (Repo{Known: true, Merged: -1}).Row().Action; a != nil {
		t.Errorf("a row without a Setup page has a button: %+v", a)
	}
}
