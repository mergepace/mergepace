package agentspage

import (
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
