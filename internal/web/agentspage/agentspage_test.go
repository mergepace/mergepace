package agentspage

import (
	"encoding/json"
	"testing"

	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/web/ui"
)

// "Who runs it" lists only the connections of this repository that may take
// the job, the one that has it first.
func TestMayTake(t *testing.T) {
	t.Parallel()
	conn := func(name string, change func(*launcher.Launcher)) launcher.Launcher {
		l := launcher.Launcher{Repo: "acme/app", ID: name, Kind: "webhook", RunsAs: "bot", Roles: []launcher.Role{launcher.RoleBuilder}}
		if change != nil {
			change(&l)
		}
		return l
	}
	got := MayTake([]launcher.Launcher{
		conn("builds", nil),
		conn("paused", func(l *launcher.Launcher) { l.Paused = true }),
		conn("stopped", func(l *launcher.Launcher) { l.Broken = "key refused" }),
		conn("elsewhere", func(l *launcher.Launcher) { l.Repo = "acme/other" }),
		conn("no account", func(l *launcher.Launcher) { l.RunsAs = " " }),
		conn("computer", func(l *launcher.Launcher) { l.Kind = launcher.KindWorker }),
		conn("sorter", func(l *launcher.Launcher) { l.Roles = []launcher.Role{launcher.RoleTriage} }),
		conn("tests", func(l *launcher.Launcher) { l.Roles = []launcher.Role{launcher.RoleQA} }),
	}, "Acme/App", launcher.RoleQA)
	var names []string
	for _, l := range got {
		names = append(names, l.ID)
	}
	if len(names) != 2 || names[0] != "tests" || names[1] != "builds" {
		t.Errorf("offered %q, want tests then builds", names)
	}
}

// The issue sorter's job never goes beside another, nor to a connection that
// had another.
func TestAlone(t *testing.T) {
	t.Parallel()
	b, s := launcher.RoleBuilder, launcher.RoleTriage
	for _, c := range []struct {
		name      string
		had, next []launcher.Role
		refused   bool
	}{
		{"added to a builder", []launcher.Role{b}, []launcher.Role{b, s}, true},
		{"a builder turned sorter", []launcher.Role{b}, []launcher.Role{s}, true},
		{"a sorter given building", []launcher.Role{s}, []launcher.Role{s, b}, true},
		{"a sorter that also built", []launcher.Role{s, b}, []launcher.Role{s}, true},
		{"stays the sorter", []launcher.Role{s}, []launcher.Role{s}, false},
		{"no sorter", []launcher.Role{b}, []launcher.Role{b, launcher.RoleQA}, false},
	} {
		if got := Alone(c.had, c.next); (got != "") != c.refused {
			t.Errorf("%s: %q", c.name, got)
		}
	}
}

// A job that is on with nobody to do it says so.
func TestSayNobodyDoesIt(t *testing.T) {
	t.Parallel()
	on, off := ui.Row{Value: "On"}, ui.Row{Value: "Off"}
	f := Facts{Read: true}
	f.Say("qa", &on)
	f.Say("qa", &off)
	if on.Pill == nil || off.Pill != nil {
		t.Errorf("on: %v, off: %v", on.Pill, off.Pill)
	}
}

// The rows say how many connections are paused, and how many agents have a
// task but no news (#1646).
func TestSayCountsPausedAndNoNews(t *testing.T) {
	t.Parallel()
	b := launcher.RoleBuilder
	for _, c := range []struct {
		id, want string
		f        Facts
	}{
		{Connections, "3 connections, 1 paused", Facts{Connected: 3, Paused: 1}},
		{Connections, "1 connection", Facts{Connected: 1}},
		{Builders, "3 working, 1 with no news", Facts{Working: map[launcher.Role]int{b: 3}, NoNews: map[launcher.Role]int{b: 1}}},
		{Builders, "2 with no news", Facts{NoNews: map[launcher.Role]int{b: 2}}},
		{Builders, "3 working", Facts{Working: map[launcher.Role]int{b: 3}}},
	} {
		c.f.Read = true
		var row ui.Row
		if c.f.Say(c.id, &row); row.Value != c.want {
			t.Errorf("%s of %+v says %q, want %q", c.id, c.f, row.Value, c.want)
		}
	}
}

// An old link's #part leads to the panel that holds it, a connection's own
// to the list of connections.
func TestPartLinks(t *testing.T) {
	t.Parallel()
	var got map[string]string
	if err := json.Unmarshal([]byte(PartLinks("/r/acme/app/agents", []launcher.Launcher{{ID: "l-a"}})), &got); err != nil {
		t.Fatal(err)
	}
	for part, want := range map[string]string{"add": "?open=addagent", "how-much": "?open=atonce", "team": "?open=z_team", "launcher-l-a": "?open=connections#launcher-l-a"} {
		if got[part] != "/r/acme/app/agents"+want {
			t.Errorf("#%s leads to %q, want %s", part, got[part], want)
		}
	}
}
