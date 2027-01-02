package panels

import (
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/featurelist"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/looser"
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
	list, wrongs := Changes(feature(t, "atonce"), v, url.Values{"agents": {"6"}, "was.agents": {"6"}, "v.agents": {"3"}})
	if len(wrongs) != 0 || len(list) != 0 {
		t.Errorf("6 as it was is a change: %+v %+v", list, wrongs)
	}
	limits := fakeValues{"claim_minutes": {V: 90, Changed: true, Version: "1"}, "run_minutes": {Version: "0"}, "review_rounds": {V: 4, Changed: true, Version: "2"}}
	form := url.Values{"claim_minutes": {"90"}, "was.claim_minutes": {"90"}, "v.claim_minutes": {"1"}, "run_minutes": {"60"}, "was.run_minutes": {"180"}, "v.run_minutes": {"0"},
		"review_rounds": {"4"}, "was.review_rounds": {"4"}, "v.review_rounds": {"2"}}
	list, wrongs = Changes(feature(t, "limits"), limits, form)
	if len(wrongs) != 0 || len(list) != 1 || list[0].Setting != levels.RunMinutes || list[0].Value != 60 || list[0].Stale {
		t.Errorf("changes %+v (%+v), want only the longest run", list, wrongs)
	}
}

// What the person didn't touch is no change, even when somebody else changed
// it meanwhile; what they did touch is then out of date.
func TestOnlyWhatWasTouchedIsStale(t *testing.T) {
	t.Parallel()
	now := fakeValues{"claim_minutes": {V: 120, Version: "1"}, "run_minutes": {V: 180, Version: "1"}, "review_rounds": {V: 5, Version: "9"}}
	form := url.Values{"claim_minutes": {"60"}, "was.claim_minutes": {"120"}, "v.claim_minutes": {"1"}, "review_rounds": {"3"}, "was.review_rounds": {"3"}, "v.review_rounds": {"2"}}
	list, wrongs := Changes(feature(t, "limits"), now, form)
	if len(wrongs) != 0 || len(list) != 1 || list[0].Key != "claim_minutes" || list[0].Stale {
		t.Errorf("%+v (%+v), want claim_minutes alone, not stale", list, wrongs)
	}
	form.Set("review_rounds", "2")
	list, _ = Changes(feature(t, "limits"), now, form)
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
		list, wrongs := Changes(f, on, form)
		if len(wrongs) != 0 || len(list) != 1 || list[0].Text != off || list[0].Stale {
			t.Errorf("%s: Turn off changes %+v (%+v)", f.ID, list, wrongs)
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
		"two accounts":    {"z_trusted", fakeValues{"reviewers": {V: []string{}}}, url.Values{"reviewers": {"rev-bot\nnot a name"}}},
		"a budget's when": {"budget", fakeValues{}, url.Values{"usage_budgets.each": {"day"}, "was.usage_budgets.each": {"week"}}},
	} {
		if list, wrongs := Changes(feature(t, c.id), c.v, c.form); len(wrongs) != 1 || wrongs[0].Key == "" || wrongs[0].Text == "" || len(list) != 0 {
			t.Errorf("%s: %+v, %+v", name, list, wrongs)
		}
	}
}

func TestBudgetAndHours(t *testing.T) {
	t.Parallel()
	list, wrongs := Changes(feature(t, "budget"), fakeValues{}, url.Values{"usage_budgets": {"500M"}, "usage_budgets.each": {"day"}, "usage_budgets.reached": {"notify"}})
	if len(wrongs) != 0 || len(list) != 1 {
		t.Fatalf("%+v %+v", list, wrongs)
	}
	b := list[0].Value.(settings.Budgets)
	if len(b) != 1 || b[0].Amount != 500_000_000 || b[0].Every != settings.EveryDay || b[0].Day != "" || !b[0].Notifies() || b.Validate() != nil {
		t.Errorf("budget %+v", b)
	}
	list, _ = Changes(feature(t, "budget"), fakeValues{"usage_budgets": {V: b}}, url.Values{"usage_budgets": {""}})
	if _, gone := list[0].Value.(Unset); !gone {
		t.Errorf("an empty budget is %+v, want none", list[0].Value)
	}
}

// hoursForm is the panel's form of hours q as a browser sends it, with set
// over it.
func hoursForm(t *testing.T, c Codec, q settings.QuietHours, set url.Values) url.Values {
	t.Helper()
	form := url.Values{}
	for _, a := range feature(t, "hours").Asks {
		text := c.Text(a.Key, q)
		form[a.Key], form[WasField+a.Key] = []string{text}, []string{text}
		if a.Field != nil && a.Field.Kind == featurelist.Days {
			form[a.Key] = append([]string{""}, strings.Fields(text)...)
		}
	}
	for k, v := range set {
		form[k] = v
	}
	return form
}

// hoursValues are fakeValues with the hours q in force, on clock c.
type hoursValues struct {
	fakeValues
	c Codec
}

func (v hoursValues) Codec() Codec { return v.c }

func hoursIn(c Codec, q settings.QuietHours) hoursValues {
	v := fakeValues{}
	for _, key := range []string{"quiet_hours", hoursStart, hoursEnd, hoursDays, hoursZone} {
		v[key] = Value{V: q}
	}
	return hoursValues{v, c}
}

// Every answer about the hours means what it says, on the clock it names.
func TestHoursAreWhenAgentsMayStart(t *testing.T) {
	t.Parallel()
	f, at := feature(t, "hours"), testCodec.Clock.At
	paris, _ := quiethours.ZoneNamed("Europe/Paris")
	own := func(from, to, zone string, days ...string) url.Values {
		return url.Values{"quiet_hours": {Own}, hoursStart: {from}, hoursEnd: {to}, hoursDays: append([]string{""}, days...), hoursZone: {zone}}
	}
	for name, c := range map[string]struct {
		set          url.Values
		works, quiet []string // "tue 9" in UTC
		reads        string
	}{
		"work days":           {url.Values{"quiet_hours": {"workdays"}}, []string{"mon 0", "fri 23"}, []string{"sat 0", "sun 23"}, "workdays"},
		"nights":              {url.Values{"quiet_hours": {"night"}}, []string{"tue 18", "wed 7"}, []string{"tue 8", "sun 17"}, "night"},
		"a day":               {own("09:00", "17:00", "UTC", "tue"), []string{"tue 9", "tue 16"}, []string{"tue 8", "tue 17", "wed 9"}, Own},
		"a night":             {own("22:00", "06:00", "UTC", "fri", "sat"), []string{"fri 22", "sun 5"}, []string{"fri 21", "sun 6", "sun 22"}, Own},
		"on the zone's clock": {own("09:00", "17:00", "Europe/Paris", "tue"), []string{"tue 8", "tue 15"}, []string{"tue 7", "tue 16"}, Own},
		"days alone":          {url.Values{hoursDays: {"", "tue"}}, []string{"tue 8", "tue 17"}, []string{"mon 8", "tue 18"}, Own},
	} {
		v := hoursIn(testCodec, nil)
		list, wrongs := Changes(f, v, hoursForm(t, testCodec, nil, c.set))
		if len(wrongs) != 0 || len(list) != 1 {
			t.Errorf("%s: %+v %+v", name, list, wrongs)
			continue
		}
		q := testCodec.Clock.Flat(list[0].Value.(settings.QuietHours)) // the UTC hours they mean at the test's moment
		for i, hours := range [][]string{c.works, c.quiet} {
			for _, h := range hours {
				day, hour, _ := strings.Cut(h, " ")
				if n, _ := strconv.Atoi(hour); q.Quiet(day, n) != (i == 1) {
					t.Errorf("%s: %s is quiet: %v", name, h, i == 0)
				}
			}
		}
		if got := testCodec.Text("quiet_hours", q); got != c.reads {
			t.Errorf("%s reads back as %q, want %q", name, got, c.reads)
		}
	}
	// Read on the clock they were set on, they are as they were set.
	inParis := testCodec
	inParis.Clock = quiethours.Clock{Zone: paris, At: at}
	list, _ := Changes(f, hoursIn(testCodec, nil), hoursForm(t, testCodec, nil, own("09:00", "17:00", "Europe/Paris", "tue", "thu")))
	q := list[0].Value
	if got := []string{inParis.Text(hoursStart, q), inParis.Text(hoursEnd, q), inParis.Text(hoursDays, q), inParis.Text(hoursZone, q)}; !slices.Equal(got, []string{"09:00", "17:00", "tue thu", "Europe/Paris"}) {
		t.Errorf("read in Paris: %q", got)
	}
}

// Hours saved before the form asked when agents may start stay as they are:
// they show in words where no answer says them, and a form nobody changed, or
// whose zone alone changed, changes nothing.
func TestHoursSavedBeforeStay(t *testing.T) {
	t.Parallel()
	f := feature(t, "hours")
	week := settings.Weekdays[:5]
	for name, c := range map[string]struct {
		pick quiethours.Pick
		text string
	}{
		"quiet nights":        {quiethours.Pick{Start: 22, End: 6, Days: settings.Weekdays}, Own},
		"quiet weekends":      {quiethours.Pick{Days: []string{"sat", "sun"}}, "workdays"},
		"quiet days":          {quiethours.Pick{Start: 8, End: 18, Days: settings.Weekdays}, "night"},
		"quiet by day, weeks": {quiethours.Pick{Start: 8, End: 18, Days: week}, "kept:08:00 to 18:00, Mon–Fri"},
	} {
		q, _ := testCodec.Clock.UTC(c.pick)
		v := hoursIn(testCodec, q)
		if got := testCodec.Text("quiet_hours", q); got != c.text {
			t.Errorf("%s reads %q, want %q", name, got, c.text)
		}
		if list, wrongs := Changes(f, v, hoursForm(t, testCodec, q, nil)); len(list) != 0 || len(wrongs) != 0 {
			t.Errorf("%s: an untouched form changes %+v %+v", name, list, wrongs)
		}
		if !strings.HasPrefix(c.text, hoursKept) {
			continue
		}
		if list, wrongs := Changes(f, v, hoursForm(t, testCodec, q, url.Values{hoursZone: {"Asia/Tokyo"}})); len(list) != 0 || len(wrongs) != 0 {
			t.Errorf("%s: another zone alone changes %+v %+v", name, list, wrongs)
		}
		p := Build(f, Look{Values: v, Page: testPage})
		if last := p.Groups[0].Items[len(p.Groups[0].Items)-1]; !last.On || last.Title != "No new work 08:00 to 18:00, Mon–Fri" {
			t.Errorf("%s: card %+v", name, last)
		}
	}
}

// The days are seven buttons, the hours are lists, and the time zone says its
// name; every mistake is said beside its own field, with what was sent kept.
func TestHoursForm(t *testing.T) {
	t.Parallel()
	f, v := feature(t, "hours"), hoursIn(testCodec, nil)
	p := Build(f, Look{Values: v, Page: testPage})
	if len(p.Fields) != 4 {
		t.Fatalf("fields %+v", p.Fields)
	}
	days, zone := p.Fields[2], p.Fields[3]
	if !days.Buttons || len(days.Options) != 7 || days.Options[0].Text != "Mon" || !days.Options[4].On || days.Options[5].On || len(p.Fields[0].Options) != 24 {
		t.Errorf("days %+v", days)
	}
	if on := zone.Options[slices.IndexFunc(zone.Options, func(o ui.PanelOption) bool { return o.On })]; zone.Label != "Time zone" || on.Text != "Universal time (UTC)" {
		t.Errorf("zone %+v", on)
	}
	sent := hoursForm(t, testCodec, nil, url.Values{"quiet_hours": {Own}, hoursStart: {"8:30"}, hoursEnd: {"25:00"}, hoursDays: {""}, hoursZone: {"Mars/Base"}})
	list, wrongs := Changes(f, v, sent)
	var keys []string
	for _, w := range wrongs {
		keys = append(keys, w.Key)
	}
	if slices.Sort(keys); len(list) != 0 || !slices.Equal(keys, []string{hoursDays, hoursEnd, hoursStart, hoursZone}) {
		t.Fatalf("refused %q, saved %+v", keys, list)
	}
	p = Build(f, Look{Values: v, Page: testPage, Result: Result{Wrongs: wrongs, Posted: sent}})
	for _, x := range p.Fields {
		if !x.Wrong || x.Why == "" {
			t.Errorf("%s doesn't say what is wrong: %+v", x.Name, x)
		}
	}
	if slices.ContainsFunc(p.Fields[2].Options, func(o ui.PanelOption) bool { return o.On }) {
		t.Error("a day is ticked that wasn't sent")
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
	if p.Looser.Use.Label != looser.Unnamed.Do {
		t.Errorf("the yes button says %q, want the safe words", p.Looser.Use.Label)
	}
	named := Build(f, Look{Values: fakeValues{}, Page: testPage, Result: Result{Ask: []string{"More."}, Confirm: "key", Say: looser.Question{Says: "It may read this.", Do: "Let it read this document", Keep: "Keep it"}}})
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

func TestOneReadsInTheSingular(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ n, unit, want string }{
		{"1", "agents", "1 agent"}, {"3", "agents", "3 agents"}, {"1", "merges", "1 merge"},
		{"1", "runs", "1 run"}, {"1", "changes", "1 change"}, {"1", "minutes", "1 minute"},
		{"1", "percent", "1 percent"}, {"1", "reviewers", "1 reviewer"}, {"0", "agents", "0 agents"},
	} {
		a := featurelist.Ask{Field: &featurelist.Field{Kind: featurelist.Number, Unit: c.unit}}
		if got := Say(a, c.n); got != c.want {
			t.Errorf("Say(%s %s) = %q, want %q", c.n, c.unit, got, c.want)
		}
	}
}
