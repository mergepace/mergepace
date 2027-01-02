package merging

import (
	"encoding/json"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/web/ui"
)

func rule(name string, touches ...string) mergerule.Rule {
	return mergerule.Rule{Name: name, When: mergerule.Cond{Touches: touches}, Then: mergerule.Outcome{Kind: mergerule.ReviewerAgent}}
}

// Folders are only those the repository's own lines name.
func TestFolders(t *testing.T) {
	t.Parallel()
	if got := Folders(mergerule.Default()); len(got) != 0 {
		t.Errorf("the default rules name folders of their own: %v", got)
	}
	p := mergerule.Policy{Rules: []mergerule.Rule{rule(mergerule.LineRisky, "secrets/**"), rule("a", "deploy/**", "internal/access/**"), rule("b", mergerule.RiskyMarker, "deploy/**", "go.mod")},
		Default: mergerule.Outcome{Kind: mergerule.People, People: 1}}
	if got, want := Folders(p), []string{"deploy/", "internal/access/", "go.mod"}; !slices.Equal(got, want) {
		t.Errorf("folders %v, want %v", got, want)
	}
	row := ui.Row{}
	Facts{Policy: p, Known: true}.Show("folders", &row)
	if row.Value != "3 folders" || row.Line != "deploy/, internal/access/ and 1 more" {
		t.Errorf("row %+v", row)
	}
}

// A row never claims a value while the rules can't be read.
func TestUnreadRulesSayNothing(t *testing.T) {
	t.Parallel()
	for _, id := range []string{"level", "who", "risky", "folders", "speed", "broken", "flaky", "conflict"} {
		was := ui.Row{Line: "As it was.", Value: "V"}
		row := was
		Facts{}.Show(id, &row)
		if row.Line != was.Line || row.Value != was.Value || row.Tone != "" {
			t.Errorf("%s: %+v", id, row)
		}
	}
}

// The row of tests that fail at random never says Off while a task is made
// for each.
func TestFlakyRow(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		f           Facts
		value, line string
	}{
		{Facts{}, "Off", ""},
		{Facts{OnTasks: true}, "A task for each", "They aren't run again."},
		{Facts{OnMain: true}, "Main only", "Run them again on main."},
		{Facts{OnMain: true, OnTasks: true}, "Main only", "Run them again on main. You get a task for each one."},
		{Facts{OnMain: true, OnPulls: true, OnTasks: true}, "Everywhere", "Run them again on main and on pull requests. You get a task for each one."},
	} {
		row := ui.Row{}
		tc.f.Known = true
		if tc.f.Show("flaky", &row); row.Value != tc.value || row.Line != tc.line {
			t.Errorf("%+v: %q, %q; want %q, %q", tc.f, row.Value, row.Line, tc.value, tc.line)
		}
	}
}

// Each switch asks once when it goes on, and nothing when it goes off.
func TestWritesAsks(t *testing.T) {
	t.Parallel()
	all := Switches{true, true, true, true}
	lines := Writes(Switches{}, all, "Codehost")
	if len(lines) != 4 {
		t.Fatalf("%d lines, want 4: %q", len(lines), lines)
	}
	for _, l := range lines {
		if !strings.HasPrefix(l, "Looser: Mergepace ") || !strings.Contains(l, " on Codehost") {
			t.Errorf("the line doesn't say who writes where: %q", l)
		}
	}
	if got := Writes(all, Switches{}, "Codehost"); len(got) != 0 {
		t.Errorf("turning them off asks %q", got)
	}
	if got := Writes(all, all, "Codehost"); len(got) != 0 {
		t.Errorf("nothing changed and it asks %q", got)
	}
}

func TestEnforceOf(t *testing.T) {
	t.Parallel()
	for state, want := range map[string]string{"yes": "On", "no": "Off", "plan": "Not offered", "": "Not known yet", "unpinned": "Needs fixing", "other_app": "Needs fixing"} {
		if got := EnforceOf(state, true, "Codehost"); got.Value != want {
			t.Errorf("%q: %q, want %q", state, got.Value, want)
		}
	}
	if got := EnforceOf("yes", false, "Codehost"); got.Value != "Not offered" {
		t.Errorf("without a check: %q", got.Value)
	}
}

// Every old link to a part of Rules opens the page and panel it is on now.
func TestMoved(t *testing.T) {
	t.Parallel()
	panels := func(id string) bool { return slices.Contains([]string{"level", "stuck", "z_ts"}, id) }
	for in, want := range map[string]string{
		"":                               "/merging",
		"open=no-tests&nt_open=a":        "/merging?nt_open=a&open=notests",
		"open=tasks":                     "/tasks",
		"open=pace":                      "/agents?open=atonce",
		"open=stuck":                     "/merging?open=stuck",
		"open=nothing":                   "/merging",
		"pr=7":                           "/pr/7",
		"required=1&bypass=1":            "/merging?bypass=1&open=enforce&required=1",
		"ci_name=lint&ci_by=bot":         "/merging?ci_by=bot&ci_name=lint&open=z_ts",
		"saved=answer&changed=merge":     "/merging?changed=merge&saved=answer",
		"undo=merge&v=3&open=answers":    "/merging?undo=merge&v=3",
		"resumed=12":                     "/merging?resumed=12",
		"refreshed=1&all=1&open=answers": "/merging?open=level",
	} {
		q, err := url.ParseQuery(in)
		if err != nil {
			t.Fatal(err)
		}
		to := Moved(q, panels)
		got := to.Path
		if len(to.Query) > 0 {
			got += "?" + to.Query.Encode()
		}
		if got != want {
			t.Errorf("%q leads to %s, want %s", in, got, want)
		}
	}
	for _, p := range Parts() {
		if page, _, ok := Part(p); !ok || !strings.HasPrefix(page, "/") {
			t.Errorf("%s leads to %q", p, page)
		}
	}
}

// A link fills in one status to trust, and never two lines.
func TestWithStatus(t *testing.T) {
	t.Parallel()
	q := url.Values{StatusName: {"lint"}, StatusBy: {"build-bot"}}
	for have, want := range map[string]string{"": "lint: build-bot", "a: b": "a: b\nlint: build-bot", "lint: build-bot": "lint: build-bot"} {
		if got := WithStatus(have, q); got != want {
			t.Errorf("%q: %q, want %q", have, got, want)
		}
	}
	if got := WithStatus("a: b", url.Values{StatusName: {"x: y\nlint"}, StatusBy: {"bot"}}); got != "a: b" {
		t.Errorf("a link added two lines: %q", got)
	}
}

// What a row says when Mergepace isn't the one that acts.
func TestWhoActs(t *testing.T) {
	t.Parallel()
	show := func(f Facts, id, value string) string {
		row := ui.Row{Value: value}
		f.Known = true
		f.Show(id, &row)
		return row.Value
	}
	for _, c := range []struct {
		f         Facts
		id, value string
		want      string
	}{
		{Facts{Merges: true}, "who", "Mergepace", "Mergepace"},
		{Facts{}, "who", "Mergepace", "Agents"},
		{Facts{}, "who", "People", "People"},
		{Facts{}, "conflict", "No", "You"},
		{Facts{Updates: true}, "conflict", "No", "Mergepace, then you"},
		{Facts{Updates: true}, "conflict", "Yes", "Mergepace, then a builder"},
		{Facts{}, "conflict", "Yes", "A builder"},
	} {
		if got := show(c.f, c.id, c.value); got != c.want {
			t.Errorf("%s %s with %+v: %q, want %q", c.id, c.value, c.f, got, c.want)
		}
	}
}

// Every part an old link names leads somewhere.
func TestOldParts(t *testing.T) {
	t.Parallel()
	links := PartLinks("/r/a/b", map[string]string{"digest": "/settings"})
	for part, want := range map[string]string{"stuck-work": "/r/a/b/merging?open=stuck", "principles": "/r/a/b/knowledge", "agent-rules": "/r/a/b/knowledge?open=addrule",
		"checklist": "/r/a/b/knowledge?open=r2", "digest": "/settings", "try-it": "/r/a/b/merging/rules#try-it", "row-merge-brake": "/r/a/b/merging?open=speed"} {
		var to map[string]string
		if err := json.Unmarshal([]byte(links), &to); err != nil || to[part] != want {
			t.Errorf("%s leads to %q, want %q (%v)", part, to[part], want, err)
		}
	}
}

func TestNobodyElse(t *testing.T) {
	t.Parallel()
	people, _ := mergerule.Preset("people_approve")
	risky := people
	risky.Rules = slices.Clone(people.Rules)
	for i := range risky.Rules {
		if n := risky.Rules[i].Name; n == mergerule.LineRisky || n == mergerule.LineAlerts {
			risky.Rules[i].Then = mergerule.Outcome{Kind: mergerule.ReviewerAgent}
		}
	}
	for want, got := range map[string]string{
		"Nobody else here can approve, so nothing will merge.":                                               NobodyElse(people),
		"Nobody else can approve in a/b, so nothing will merge there.":                                       NobodyElse(people, "a/b"),
		"Nobody else can approve in 4 repositories (a/1, a/2, a/3 and 1 more), so nothing will merge there.": NobodyElse(people, "a/1", "a/2", "a/3", "a/4"),
		"Nobody else here can approve, so only risky files that a reviewer agent approves will merge.":       NobodyElse(risky),
	} {
		if got != want {
			t.Errorf("got  %q\nwant %q", got, want)
		}
	}
	if !NeedsPeople(people) || !NeedsPeople(risky) {
		t.Error("Only people approve doesn't need people")
	}
	for _, name := range []string{"only_docs", "small_changes", "tests_pass"} {
		if p, _ := mergerule.Preset(name); NeedsPeople(p) {
			t.Errorf("%s needs people for everything", name)
		}
	}
}
