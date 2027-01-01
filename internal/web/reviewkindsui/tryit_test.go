package reviewkindsui

import (
	"slices"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/reviewkinds"
	"github.com/mergepace/mergepace/internal/web/ui"
)

// tryIt is Try the app as Add one turns it on for every pull request.
func tryIt(t *testing.T) reviewkinds.Kind {
	t.Helper()
	d := desk()
	got := d.Press(AddID, form(kindField, reviewkinds.TryItName, callsField, byEvery))
	if got.Problem != "" || len(got.Own) != 1 {
		t.Fatalf("turning Try the app on = %+v", got)
	}
	return got.Own[0]
}

// Add one lists Try the app, saying what it uses; turned on, it is advice
// only (docs/design/kinds/tryit.md, "What it is").
func TestAddTryIt(t *testing.T) {
	t.Parallel()
	d := desk()
	p := &ui.Panel{ID: AddID}
	d.Add(p)
	i := slices.IndexFunc(p.Groups[0].Items, func(c ui.Choice) bool { return c.Title == reviewkinds.TryItName })
	if i < 0 {
		t.Fatalf("Add one doesn't list Try the app: %+v", p.Groups[0].Items)
	}
	if line := p.Groups[0].Items[i].Line; !strings.Contains(line, "Start it in docs/qa.md") || !strings.Contains(line, "Advice only") || strings.Contains(line, "no docs/qa.md") {
		t.Errorf("line = %q", line)
	}
	d.TreeWhole = true // the whole list, with no docs/qa.md
	p = &ui.Panel{ID: AddID}
	d.Add(p)
	if line := p.Groups[0].Items[i].Line; !strings.Contains(line, "This repository has no docs/qa.md yet") {
		t.Errorf("with no guide, line = %q", line)
	}
	if k := tryIt(t); k.Needed() || !k.Every() || !k.Advice {
		t.Errorf("saved %+v, want advice only, on every pull request", k)
	}
}

// With no guide on the default branch, Try the app's panel offers one next
// step: make the task that writes it. A guide that is there, or a file list
// that isn't whole or known, offers none (no task from a guess). Review
// needed isn't offered yet.
func TestTryItPanelOffersTheGuideTask(t *testing.T) {
	t.Parallel()
	k := tryIt(t)
	for _, c := range []struct {
		name  string
		tree  []string
		whole bool
		offer bool
	}{
		{"no guide", tree, true, true},
		{"guide there", append(slices.Clone(tree), "docs/qa.md"), true, false},
		{"list cut short", tree, false, false},
		{"list not known", nil, false, false},
	} {
		d := desk(k)
		d.Tree, d.TreeWhole = c.tree, c.whole
		p := &ui.Panel{ID: ID(k.Name)}
		if !d.Show(p) {
			t.Fatalf("%s: no panel", c.name)
		}
		if got := p.Main != nil; got != c.offer {
			t.Fatalf("%s: offers the task %v, want %v (%+v)", c.name, got, c.offer, p.Main)
		}
		for _, g := range p.Groups {
			if g.Name == neededField && slices.ContainsFunc(g.Items, func(i ui.Choice) bool { return i.Value == needed }) {
				t.Errorf("%s: Review needed is offered for Try the app", c.name)
			}
		}
		if !c.offer {
			continue
		}
		if !strings.Contains(p.About, "This repository has no docs/qa.md, so it can't start your app yet.") || p.Main.Label != "Make a task that writes it" {
			t.Errorf("%s: panel says %q, button %q", c.name, p.About, p.Main.Label)
		}
		f := form()
		for _, x := range p.Main.Fields {
			f.Set(x.Name, x.Value)
		}
		got := d.Press(ID(k.Name), f)
		if got.Guide == nil || got.Own != nil || got.Stale || got.Problem != "" {
			t.Fatalf("%s: press = %+v, want the task and nothing saved", c.name, got)
		}
		g := *got.Guide
		if g.Ref != GuideTaskRef || !slices.Equal(g.Paths, []string{"docs/qa.md"}) || !strings.Contains(g.DoneWhen, `a part called "Start it"`) || !strings.Contains(g.DoneWhen, "never a live service") || !strings.Contains(g.DoneWhen, `"Fixes qa-start-it"`) {
			t.Errorf("%s: task = %+v", c.name, g)
		}
	}
	// Another kind's panel never makes it.
	d := desk(database("**/*.sql"))
	if got := d.Press(ID("Database"), form(GuideField, guideTask)); got.Guide != nil || !got.Stale {
		t.Errorf("Database press = %+v", got)
	}
}
