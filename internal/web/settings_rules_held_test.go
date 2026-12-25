package web

import (
	"context"
	"errors"
	"html"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/mergerule"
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

// The Rules page's one Save writes every setting it changes at the
// repository's level in one save, with the versions the page was shown
// with, as well as repo_settings; the page then shows the new versions.
func TestHeldRulesSave(t *testing.T) {
	t.Parallel()

	site, app := settingsSite(t)
	fl := heldLevels(app)
	c := noFollow()
	v := openRules(t, c, site.URL)
	if v.Get(heldField) != "-" {
		t.Fatalf("the page sends versions %q, want - (none saved)", v.Get(heldField))
	}
	v.Set("label", "go")
	v.Set("claim_minutes", "90")
	sendLines(t, app, v)
	v.Set("default_then", mergerule.Never)
	if resp, body := sendForm(t, c, site.URL, v); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("save: %d\n%s", resp.StatusCode, body)
	}
	saves := fl.savesMade()
	if len(saves) != 1 {
		t.Fatalf("%d saves at levels, want 1 (all or nothing): %+v", len(saves), saves)
	}
	got := heldWritten(fl)
	if got[levels.Label] != "go" || got[levels.ClaimMinutes] != 90 {
		t.Errorf("level got %+v", got)
	}
	if p, ok := got[levels.Merge].(mergerule.Policy); !ok || p.Default.Kind != mergerule.Never {
		t.Errorf("merge rules at the level: %+v", got[levels.Merge])
	}
	if saves[0].who.Login != "someone on the pages" || saves[0].level.ID != "github.com:9" {
		t.Errorf("saved by %+v at %+v", saves[0].who, saves[0].level)
	}
	for _, ch := range saves[0].changes {
		if ch.Version != 0 {
			t.Errorf("%s sent version %d, the page showed none", ch.Setting, ch.Version)
		}
	}
	// repo_settings kept in step: decisions still read it.
	if st, _ := app.Settings.Get("acme/app"); st.Label != "go" || st.ClaimMinutes != 90 || st.Merge == nil || st.Merge.Default.Kind != mergerule.Never {
		t.Fatalf("repo_settings: %+v", st)
	}
	if lv := openRules(t, c, site.URL).Get(heldField); !strings.Contains(lv, "label:") || !strings.Contains(lv, "merge:") {
		t.Errorf("the page now sends %q", lv)
	}
	// A setting that goes back to the server's follows the level above
	// again.
	v = openRules(t, c, site.URL)
	v.Set("label", "agent-ready")
	if resp, body := sendForm(t, c, site.URL, v); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("back to the server's: %d\n%s", resp.StatusCode, body)
	}
	if got, ok := heldWritten(fl)[levels.Label]; !ok || got != nil {
		t.Errorf("label at the level: %v %v, want the level above's", got, ok)
	}
}

// A save over a newer version at the level (made on another server copy)
// saves nothing anywhere, neither part, and says so in the design's words.
func TestHeldRulesSaveConflict(t *testing.T) {
	t.Parallel()

	site, app := settingsSite(t)
	fl := heldLevels(app)
	c := noFollow()
	v := openRules(t, c, site.URL)
	fl.set(&fl.repo, levelsRepo, levels.Label, levels.Entry{Value: "theirs"})
	v.Set("label", "go")
	sendLines(t, app, v)
	v.Set("default_then", mergerule.Never)
	resp, body := sendForm(t, c, site.URL, v)
	if resp.StatusCode != http.StatusConflict || !strings.Contains(body, "Someone else changed this at 14:02. Reload to see their change, then make yours again.") {
		t.Fatalf("conflict: %d\n%s", resp.StatusCode, body)
	}
	if _, ok := app.Settings.Get("acme/app"); ok {
		t.Fatal("repo_settings saved after a conflict")
	}
	if n := len(fl.savesMade()); n != 0 {
		t.Fatalf("%d saves at levels after a conflict", n)
	}
	// Versions a page can't have sent count as out of date (fail closed).
	v = openRules(t, c, site.URL)
	v.Set(heldField, "label:x")
	v.Set("label", "go")
	if resp, _ := sendForm(t, c, site.URL, v); resp.StatusCode != http.StatusConflict {
		t.Fatalf("unreadable versions: %d", resp.StatusCode)
	}
	if _, ok := app.Settings.Get("acme/app"); ok {
		t.Fatal("saved with unreadable versions")
	}
}

// While the repository or its levels can't be read, a save saves nothing
// (never one place only) and says to try again.
func TestHeldSaveUnreadable(t *testing.T) {
	t.Parallel()

	site, app := settingsSite(t)
	fl := heldLevels(app)
	c := noFollow()
	v := openRules(t, c, site.URL)
	v.Set("label", "go")
	fl.setFail(true)
	resp, body := sendForm(t, c, site.URL, v)
	if resp.StatusCode != http.StatusServiceUnavailable || !strings.Contains(body, "Try again in a minute.") {
		t.Fatalf("levels down: %d\n%s", resp.StatusCode, body)
	}
	if _, ok := app.Settings.Get("acme/app"); ok {
		t.Fatal("repo_settings saved while levels couldn't be read")
	}
	fl.setFail(false)
	app.levelsRepoOf = func(context.Context, string, repoIDRead) (store.Repository, error) {
		return store.Repository{}, errors.New("code host down")
	}
	if resp, _ := sendForm(t, c, site.URL, v); resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("code host down: %d", resp.StatusCode)
	}
	if _, ok := app.Settings.Get("acme/app"); ok || len(fl.savesMade()) != 0 {
		t.Fatal("saved while the repository couldn't be read")
	}
}

// A setting a level above locks is refused with the lock's sentence;
// nothing is saved, the other part included.
func TestHeldRulesSaveLocked(t *testing.T) {
	t.Parallel()

	site, app := settingsSite(t)
	fl := heldLevels(app)
	fl.set(&fl.org, levelsOrg, levels.ClaimMinutes, levels.Entry{Value: 60, Lock: levels.Locked})
	c := noFollow()
	v := openRules(t, c, site.URL)
	v.Set("claim_minutes", "90")
	v.Set("label", "go")
	resp, body := sendForm(t, c, site.URL, v)
	if resp.StatusCode != http.StatusConflict || !strings.Contains(body, "Take a task back after is locked by the workspace, so this repository can&#39;t change it. Only workspace admins can change this.") {
		t.Fatalf("locked: %d\n%s", resp.StatusCode, body)
	}
	if _, ok := app.Settings.Get("acme/app"); ok || len(fl.savesMade()) != 0 {
		t.Fatal("saved over a lock")
	}
}

// The hand-out form's own address, a "Set for you" control, a found file
// turned off, an answer, the rule lines' own address and Customize each
// write what they change at the repository's level.
func TestHeldOtherSaves(t *testing.T) {
	t.Parallel()

	t.Run("hand-out form", func(t *testing.T) {
		t.Parallel()
		site, app := settingsSite(t)
		fl := heldLevels(app)
		if resp, body := sendForm(t, noFollow(), site.URL, goodForm()); resp.StatusCode != http.StatusSeeOther {
			t.Fatalf("save: %d\n%s", resp.StatusCode, body)
		}
		if got := heldWritten(fl)[levels.Label]; got != "ready" {
			t.Fatalf("label at the level: %v", got)
		}
	})
	t.Run("set for you", func(t *testing.T) {
		t.Parallel()
		site, app := settingsSite(t)
		fl := heldLevels(app)
		if resp, body := sendSet(t, noFollow(), site.URL, app, setAgents, "max_agents", "1", false); resp.StatusCode != http.StatusSeeOther {
			t.Fatalf("most agents: %d\n%s", resp.StatusCode, body)
		}
		if got, ok := heldWritten(fl)[levels.Agents].(levels.AgentRange); !ok || got.Most != 1 {
			t.Fatalf("agents at the level: %+v", heldWritten(fl)[levels.Agents])
		}
	})
	t.Run("found file off", func(t *testing.T) {
		t.Parallel()
		site, app, _ := pickerSite(t, &pickerFake{head: "c1", paths: foundPaths})
		fl := heldLevels(app)
		get(t, noFollow(), site+"/r/acme/app/rules?open=more")
		if resp, body := sendFound(t, site, setFoundOff, "db/migrate/**", foundVersion(nil), true); resp.StatusCode != http.StatusSeeOther {
			t.Fatalf("found off: %d\n%s", resp.StatusCode, body)
		}
		if got, _ := heldWritten(fl)[levels.RiskyFoundOff].([]string); !reflect.DeepEqual(got, []string{"db/migrate/**"}) {
			t.Fatalf("found off at the level: %v", heldWritten(fl)[levels.RiskyFoundOff])
		}
	})
	t.Run("answer", func(t *testing.T) {
		t.Parallel()
		srv, app, _ := mergeSite(t)
		fl := heldLevels(app)
		b := getPage(t, srv.URL)
		if !strings.Contains(b, `name="lv" value="-"`) {
			t.Fatal("the answers don't send the versions they were shown with")
		}
		if resp, body := pick(t, srv.URL, "people_approve", rulesVersionOn(t, b), heldField, "-"); resp.StatusCode != http.StatusSeeOther {
			t.Fatalf("answer: %d\n%s", resp.StatusCode, body)
		}
		if _, ok := heldWritten(fl)[levels.Merge].(mergerule.Policy); !ok || savedMerge(app) == nil {
			t.Fatalf("merge rules at the level: %+v", heldWritten(fl))
		}
	})
	t.Run("rule lines reset", func(t *testing.T) {
		t.Parallel()
		srv, app, _ := mergeSite(t)
		p := mergerule.Default()
		p.Default = mergerule.Outcome{Kind: mergerule.Never}
		saveLines(t, app, p)
		fl := heldLevels(app)
		fl.set(&fl.repo, levelsRepo, levels.Merge, levels.Entry{Value: p})
		lv := heldVersions(fl.repo)
		resp, body := sendMerge(t, noFollow(), srv.URL, url.Values{"action": {"reset"}, heldField: {lv}, "confirm": {"1"}})
		if resp.StatusCode != http.StatusSeeOther && resp.StatusCode != http.StatusConflict {
			t.Fatalf("reset: %d\n%s", resp.StatusCode, body)
		}
		if resp.StatusCode == http.StatusConflict {
			// Looser: confirmed with the lines shown.
			m := regexp.MustCompile(`name="confirm" value="([^"]*)">\s*<input type="hidden" name="looser_action"`).FindStringSubmatch(body)
			if m == nil {
				t.Fatalf("no confirm:\n%s", body)
			}
			if resp, body = sendMerge(t, noFollow(), srv.URL, url.Values{"action": {"confirm_looser"}, "looser_action": {"reset"}, heldField: {lv}, "confirm": {html.UnescapeString(m[1])}}); resp.StatusCode != http.StatusSeeOther {
				t.Fatalf("reset confirmed: %d\n%s", resp.StatusCode, body)
			}
		}
		if got, ok := heldWritten(fl)[levels.Merge]; !ok || got != nil {
			t.Fatalf("merge rules at the level after reset: %v %v", got, ok)
		}
	})
	t.Run("customize", func(t *testing.T) {
		t.Parallel()
		srv, app, _ := mergeSite(t)
		p := mergerule.Default()
		p.Rules = append(slices.Clone(p.Rules[1:]), p.Rules[0]) // tests line last
		p.Preset = ""
		saveLines(t, app, p)
		fl := heldLevels(app)
		c := noFollow()
		b := customizePage(t, c, srv.URL)
		if !strings.Contains(b, `name="lv" value="-"`) {
			t.Fatal("Customize doesn't send the versions it was shown with")
		}
		if resp, body := postCustomize(t, c, srv.URL, customizeFields(t, b), "save"); resp.StatusCode != http.StatusSeeOther {
			t.Fatalf("save: %d\n%s", resp.StatusCode, body)
		}
		if got, ok := heldWritten(fl)[levels.Merge].(mergerule.Policy); !ok || !mergerule.TestsLineFirst(got) {
			t.Fatalf("merge rules at the level: %+v", heldWritten(fl)[levels.Merge])
		}
	})
}

// Agent starts a day is held at levels now (#3673): its save writes the
// repository's level as well as repo_settings, while the switch is off.
// Settings levels don't hold (the planner's starts a day here) are saved
// to repo_settings alone, as before.
func TestHeldOnlyLevelSettings(t *testing.T) {
	t.Parallel()

	site, app := settingsSite(t)
	fl := heldLevels(app)
	if resp, body := sendSet(t, noFollow(), site.URL, app, setBudget, "daily_starts", "5", false); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("budget: %d\n%s", resp.StatusCode, body)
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
