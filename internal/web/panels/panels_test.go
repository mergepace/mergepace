package panels

import (
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/featurelist"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/quiethours"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/web/ui"
)

var testCodec = Codec{Clock: quiethours.Clock{Zone: time.UTC, At: time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)},
	Answer: func(p mergerule.Policy) string { return p.Preset },
	Careful: func(name string, p mergerule.Policy) mergerule.Policy {
		next, _ := mergerule.Preset(name)
		next.Review = p.Review
		return next
	}}

// fakeValues are values in force, by key.
type fakeValues map[string]Value

func (f fakeValues) Value(key string) Value { return f[key] }
func (fakeValues) Choices(string) ([]featurelist.Choice, string, bool) {
	return nil, "", false
}
func (fakeValues) Codec() Codec { return testCodec }
func (fakeValues) Names() featurelist.Names {
	return featurelist.Names{Host: "Codehost", HostKey: "codehost", Trackers: "One or Two"}
}

var testPage = Page{Post: "/p", Self: "/p", Close: "/page", Panel: func(id string) string { return "/panel/" + id }, Open: func(id string) string { return "/page?open=" + id }}

func feature(t *testing.T, id string) featurelist.Feature {
	t.Helper()
	f, ok := featurelist.ByID(id)
	if !ok {
		t.Fatalf("no feature %s", id)
	}
	return f
}

// Every choice the list offers is a value its setting may have, reads back as
// itself, and leaves the rest of the setting as it was.
func TestEveryChoiceIsAValue(t *testing.T) {
	t.Parallel()
	start := map[levels.Setting]any{
		levels.Agents:       levels.AgentRange{Fewest: 1, Most: 8},
		levels.UsageBudgets: settings.Budgets{{Amount: 2_000_000, Window: settings.WindowFixed, Every: settings.EveryWeek, Day: "mon", At: "00:00"}},
		levels.BiggestTask:  settings.BiggestTask{Amount: 5_000_000},
	}
	preset, _ := mergerule.Preset("only_docs")
	start[levels.Merge] = preset
	for _, f := range featurelist.All() {
		for _, a := range f.Asks {
			set, ok := SettingOf(a.Key)
			if !ok || set == levels.QuietHours {
				continue
			}
			for _, c := range a.Choices {
				if strings.Contains(c.Value, "{") {
					continue // the page puts the code host's name in
				}
				v, problem := testCodec.Put(a.Key, c.Value, start[set])
				if problem != "" {
					t.Errorf("%s: %s = %q: %s", f.ID, a.Key, c.Value, problem)
					continue
				}
				if !levels.ValidValue(set, v) {
					t.Errorf("%s offers %s = %q (%v), which the setting can't have", f.ID, a.Key, c.Value, v)
				}
				if got := testCodec.Text(a.Key, v); got != c.Value {
					t.Errorf("%s: %s = %q reads back as %q", f.ID, a.Key, c.Value, got)
				}
			}
		}
	}
	v, _ := testCodec.Put("agents", "20", start[levels.Agents])
	if v != (levels.AgentRange{Fewest: 1, Most: 20}) {
		t.Errorf("most agents 20 = %+v, want the fewest kept", v)
	}
	if _, problem := testCodec.Put("agents.fewest", "9", start[levels.Agents]); problem == "" {
		t.Error("the fewest may not pass the most")
	}
}

// A value a panel can't offer is a card of its own, picked, and saving
// another answer of the same panel leaves it alone.
func TestValueOutsideTheChoices(t *testing.T) {
	t.Parallel()
	v := fakeValues{"agents": {V: levels.AgentRange{Fewest: 1, Most: 6}, Changed: true, Version: "3"}}
	p := Build(feature(t, "atonce"), Look{Values: v, Page: testPage})
	items := p.Groups[0].Items
	if last := items[len(items)-1]; len(items) != 4 || last.Value != "6" || last.Title != "6 agents" || !last.On {
		t.Fatalf("cards %+v, want 6 agents picked beside the three", items)
	}
	list, problem, _ := Changes(feature(t, "atonce"), v, url.Values{"agents": {"6"}, "was.agents": {"6"}, "v.agents": {"3"}})
	if problem != "" || len(list) != 0 {
		t.Errorf("6 as it was is a change: %+v %s", list, problem)
	}
	limits := fakeValues{"claim_minutes": {V: 90, Changed: true, Version: "1"}, "run_minutes": {Version: "0"}, "review_rounds": {V: 4, Changed: true, Version: "2"}}
	form := url.Values{"claim_minutes": {"90"}, "was.claim_minutes": {"90"}, "v.claim_minutes": {"1"}, "run_minutes": {"60"}, "was.run_minutes": {"180"}, "v.run_minutes": {"0"},
		"review_rounds": {"4"}, "was.review_rounds": {"4"}, "v.review_rounds": {"2"}}
	list, problem, _ = Changes(feature(t, "limits"), limits, form)
	if problem != "" || len(list) != 1 || list[0].Setting != levels.RunMinutes || list[0].Value != 60 || list[0].Stale {
		t.Errorf("changes %+v (%s), want only the longest run", list, problem)
	}
}

// What the person didn't touch is no change, even when somebody else changed
// it meanwhile; what they did touch is then out of date.
func TestOnlyWhatWasTouchedIsStale(t *testing.T) {
	t.Parallel()
	now := fakeValues{"claim_minutes": {V: 120, Version: "1"}, "run_minutes": {V: 180, Version: "1"}, "review_rounds": {V: 5, Version: "9"}}
	form := url.Values{"claim_minutes": {"60"}, "was.claim_minutes": {"120"}, "v.claim_minutes": {"1"}, "review_rounds": {"3"}, "was.review_rounds": {"3"}, "v.review_rounds": {"2"}}
	list, problem, _ := Changes(feature(t, "limits"), now, form)
	if problem != "" || len(list) != 1 || list[0].Key != "claim_minutes" || list[0].Stale {
		t.Errorf("%+v (%s), want claim_minutes alone, not stale", list, problem)
	}
	form.Set("review_rounds", "2")
	list, _, _ = Changes(feature(t, "limits"), now, form)
	if len(list) != 2 || !list[1].Stale {
		t.Errorf("%+v, want the rounds stale", list)
	}
}

// A panel says a default as a number, never "Not set".
func TestDefaultsAreSaid(t *testing.T) {
	t.Parallel()
	for id, want := range map[string]string{"z_mw": "100", "z_plim": "95%", "z_rruns": "5", "z_truns": "3", "speed": "30", "reviewers": "2", "z_skip": "5 times", "z_fresh": "Yes", "z_carry": "No"} {
		if got := Now(feature(t, id), fakeValues{}); got != want {
			t.Errorf("%s says %q with nothing set, want %q", id, got, want)
		}
	}
	if got := Now(feature(t, "limits"), fakeValues{}); got != "Default" {
		t.Errorf("limits says %q", got)
	}
}

// A feature that is off offers Turn on with its strictest choice picked, and
// one that is on can be turned off in the same panel.
func TestTurnOnAndOff(t *testing.T) {
	t.Parallel()
	n := 0
	for _, f := range featurelist.All() {
		if f.Switch == "" {
			continue
		}
		n++
		value := func(text string) Value {
			if set, ok := SettingOf(f.Switch); ok {
				v, problem := testCodec.Put(f.Switch, text, nil)
				if problem != "" {
					t.Fatalf("%s: %s", set, problem)
				}
				return Value{V: v, Version: "1"}
			}
			return Value{Text: text, Version: "1"}
		}
		var a featurelist.Ask
		for _, x := range f.Asks {
			if x.Key == f.Switch {
				a = x
			}
		}
		p := Build(f, Look{Values: fakeValues{f.Switch: value(off)}, Page: testPage})
		if p.Save == nil || p.Save.Label != "Turn on" || p.Second != nil || !p.Groups[0].Items[0].On || Now(f, fakeValues{f.Switch: value(off)}) != "Off" {
			t.Errorf("%s off: %+v", f.ID, p)
		}
		on := fakeValues{f.Switch: value(a.Choices[0].Value)}
		p = Build(f, Look{Values: on, Page: testPage})
		if p.Save.Label != "Save" || p.Second == nil || p.Second.Label != "Turn off" {
			t.Fatalf("%s on: no Turn off", f.ID)
		}
		form := url.Values{}
		for _, x := range p.Second.Fields {
			form.Set(x.Name, x.Value)
		}
		list, problem, _ := Changes(f, on, form)
		if problem != "" || len(list) != 1 || list[0].Text != off || list[0].Stale {
			t.Errorf("%s: Turn off changes %+v (%s)", f.ID, list, problem)
		}
	}
	if n < 7 {
		t.Errorf("only %d features turn on", n)
	}
}

// A word that isn't one of the choices, a number that is none, or a locked
// value saves nothing.
func TestWrongAnswers(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		id   string
		v    fakeValues
		form url.Values
	}{
		"not a choice":    {"stuck", fakeValues{"recovery.mode": {V: "tell"}}, url.Values{"recovery.mode": {"always"}}},
		"off, not asked":  {"z_sees", fakeValues{"app_errors.helper_sees": {V: "names"}}, url.Values{"app_errors.helper_sees": {"off"}}},
		"not a number":    {"speed", fakeValues{}, url.Values{"merge.max_per_hour.other": {"many"}}},
		"locked":          {"speed", fakeValues{"merge.max_per_hour": {V: 10, Locked: "Set by the workspace."}}, url.Values{"merge.max_per_hour": {"30"}}},
		"half an hour":    {"hours", fakeValues{}, url.Values{"quiet_hours": {"own"}, "quiet_hours.start": {"18:30"}, "quiet_hours.end": {"8"}, "quiet_hours.days": {"mon"}}},
		"a budget's when": {"budget", fakeValues{}, url.Values{"usage_budgets.each": {"day"}, "was.usage_budgets.each": {"week"}}},
	} {
		if list, problem, wrong := Changes(feature(t, c.id), c.v, c.form); problem == "" || wrong == "" || len(list) != 0 {
			t.Errorf("%s: %+v, %q, %q", name, list, problem, wrong)
		}
	}
}

func TestBudgetAndHours(t *testing.T) {
	t.Parallel()
	list, problem, _ := Changes(feature(t, "budget"), fakeValues{}, url.Values{"usage_budgets": {"500M"}, "usage_budgets.each": {"day"}, "usage_budgets.reached": {"notify"}})
	if problem != "" || len(list) != 1 {
		t.Fatalf("%+v %s", list, problem)
	}
	b := list[0].Value.(settings.Budgets)
	if len(b) != 1 || b[0].Amount != 500_000_000 || b[0].Every != settings.EveryDay || b[0].Day != "" || !b[0].Notifies() || b.Validate() != nil {
		t.Errorf("budget %+v", b)
	}
	list, _, _ = Changes(feature(t, "budget"), fakeValues{"usage_budgets": {V: b}}, url.Values{"usage_budgets": {""}})
	if _, gone := list[0].Value.(Unset); !gone {
		t.Errorf("an empty budget is %+v, want none", list[0].Value)
	}
	for text, want := range map[string]string{"any": "any", "workdays": "workdays", "night": "night"} {
		q, problem := testCodec.putHours(func(string) string { return text })
		if got := testCodec.Text("quiet_hours", q); problem != "" || got != want {
			t.Errorf("hours %s read back as %q (%s)", text, got, problem)
		}
	}
	form := url.Values{"quiet_hours": {"own"}, "quiet_hours.start": {"22:00"}, "quiet_hours.end": {"06:00"}, "quiet_hours.days": {"Friday sat"}}
	list, problem, _ = Changes(feature(t, "hours"), fakeValues{}, form)
	if problem != "" || len(list) != 1 {
		t.Fatalf("hours %+v %s", list, problem)
	}
	q := list[0].Value.(settings.QuietHours)
	if !q.Quiet("fri", 23) || !q.Quiet("sun", 5) || q.Quiet("mon", 23) || testCodec.Text("quiet_hours", q) != "own" || testCodec.Text("quiet_hours.days", q) != "fri sat" {
		t.Errorf("hours %+v", q)
	}
}

// A trusted status that was there keeps its account's ID; a new one has none
// yet, so whoever saves it must find it.
func TestTrustedStatusesKeepTheirID(t *testing.T) {
	t.Parallel()
	was := []config.TrustedStatus{{Name: "ci: build", By: "bot", ByID: 7}}
	v, problem := testCodec.Put("ci.trusted_statuses", "ci: build: bot\nlint: @other", was)
	want := []config.TrustedStatus{was[0], {Name: "lint", By: "other"}}
	if got, _ := v.([]config.TrustedStatus); problem != "" || !slices.Equal(got, want) {
		t.Errorf("%+v (%s), want %+v", v, problem, want)
	}
}

// Choices kept with a repository read back as saved, and follow the server's
// again when they say the same.
func TestKeysReadBack(t *testing.T) {
	t.Parallel()
	base := config.Default()
	for key, texts := range map[string][]string{"conflicts": {"off", "on"}, "branch_updates": {"on", "off"}, "docs.watch": {"src/", ""}, "release_notes": {"weekly", "20", "off"},
		"focus": {"bug\nui", ""}, "urgent_label": {"now", base.Tasks.UrgentLabel}, "planner_follow_up_tasks": {"on", "off"}, "mergepace_merges": {"off", "on"}, "merging.land": {"on", "off"}, "planner_daily": {"10"}} {
		st := settings.From("acme/app", base)
		for _, text := range texts {
			if problem := SetKey(&st, base, key, text); problem != "" {
				t.Errorf("%s = %q: %s", key, text, problem)
			}
			if got, ok := KeyText(key, st, base); !ok || got != text {
				t.Errorf("%s = %q reads back as %q", key, text, got)
			}
			if err := st.Validate(); err != nil {
				t.Errorf("%s = %q can't be saved: %v", key, text, err)
			}
		}
	}
	st := settings.From("acme/app", base)
	SetKey(&st, base, "docs_tasks", "on")
	if Unfinished("docs_tasks", st, base) == "" {
		t.Error("the docs writer turns on with no folder to watch, and does nothing")
	}
	SetKey(&st, base, "docs.watch", "src/")
	if got, _ := KeyText("docs_tasks", st, base); got != "on" || Unfinished("docs_tasks", st, base) != "" {
		t.Errorf("docs_tasks %q with a folder", got)
	}
	if SetKey(&st, base, "conflicts", "maybe") == "" || SetKey(&st, base, "nothing", "on") == "" {
		t.Error("a wrong value or key was taken")
	}
}

// SetSetting changes one setting of a repository's saved settings and nothing
// else, and says so when they can't hold it.
func TestSetSettingChangesOne(t *testing.T) {
	t.Parallel()
	base := config.Default()
	st := settings.From("acme/app", base)
	st.Mode, st.Planner = settings.ModeWatch, config.PlannerAll
	out, ok := SetSetting(st, base, levels.ReviewParallel, 3)
	moved := levels.MovedBetween(st, out, base)
	if !ok || len(moved) != 1 || moved[0].Setting != levels.ReviewParallel || out.Mode != settings.ModeWatch || out.Planner != config.PlannerAll {
		t.Errorf("%v: %+v", ok, moved)
	}
	if _, ok := SetSetting(st, base, levels.QuietHours, settings.QuietHours{"mon": {1}}); ok {
		t.Error("quiet hours are kept at levels only, and were taken")
	}
}

// A panel nobody here can change has no button and says why; the "Looser:"
// question sends the same answers again with the key of its lines.
func TestLockedAndAsked(t *testing.T) {
	t.Parallel()
	f := feature(t, "speed")
	p := Build(f, Look{Values: fakeValues{}, Page: testPage, Locked: "Only admins."})
	if p.Save != nil && p.Save.Post != "" || p.Locked != "Only admins." || !p.Groups[0].Items[0].Disabled || p.Groups[0].Other != nil {
		t.Errorf("locked: %+v", p)
	}
	form := url.Values{"merge.max_per_hour": {"60"}, "v.merge.max_per_hour": {"4"}, "confirm": {"old"}}
	p = Build(f, Look{Values: fakeValues{}, Page: testPage, Result: Result{Ask: []string{"More."}, Confirm: "key", Posted: form}})
	want := []ui.Field{{Name: "merge.max_per_hour", Value: "60"}, {Name: "v.merge.max_per_hour", Value: "4"}, {Name: "confirm", Value: "key"}}
	if p.Looser == nil || !slices.Equal(p.Looser.Use.Fields, want) || p.Looser.Keep.Href != "/page?open=speed" {
		t.Errorf("asked: %+v", p.Looser)
	}
	if p.Looser.Use.Label != "Use it" {
		t.Errorf("the yes button says %q, want Use it", p.Looser.Use.Label)
	}
	named := Build(f, Look{Values: fakeValues{}, Page: testPage, Result: Result{Ask: []string{"More."}, Confirm: "key", UseLabel: "Let it read this document"}})
	if named.Looser == nil || named.Looser.Use.Label != "Let it read this document" {
		t.Errorf("a question with its own yes button: %+v", named.Looser)
	}
	final := feature(t, "ws5")
	if p := Build(final, Look{Values: fakeValues{}, Page: testPage, Result: Result{Saved: "x", Undo: "k"}}); p.Saved.Undo != nil || !p.Final {
		t.Error("something that can't be undone offers Undo")
	}
	rare := Build(feature(t, "z_train"), Look{Values: fakeValues{"merge.train": {V: "auto"}}, Page: testPage})
	if rare.Back == nil || rare.Back.Get != "/panel/speed" || rare.Back.Href != "/page?open=speed" {
		t.Errorf("no way back from a rare value: %+v", rare.Back)
	}
}
