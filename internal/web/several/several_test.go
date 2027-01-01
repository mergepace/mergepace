package several_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/web/several"
	"github.com/mergepace/mergepace/internal/web/ui"
)

// A repository is ticked in advance only where nobody is surprised by it, and
// one that needs nothing has no box.
func TestRows(t *testing.T) {
	t.Parallel()
	repos := []several.Repo{
		{Name: "a/on", May: true, Can: true, On: true, Private: true},
		{Name: "a/private", May: true, Can: true, Private: true},
		{Name: "a/public", May: true, Can: true},
		{Name: "a/half", May: true, Can: true, Half: true, Private: true},
		{Name: "a/open", May: true, Can: true, Half: true, PR: 12, Private: true},
		{Name: "a/theirs", Can: true},
		{Name: "a/elsewhere", May: true},
	}
	line := func(l several.List) string {
		var out []string
		for _, r := range l.Rows {
			out = append(out, fmt.Sprintf("%s %v %q %q", r.Value, r.On, r.Have, r.Line))
		}
		return strings.Join(out, "\n")
	}
	for thing, want := range map[several.Thing]string{
		several.SavedWork: `a/private true "" ""
a/public false "" "Public, so anyone can read unfinished edits there."
a/half false "" "Saving is on, but its pull request isn't merged yet."
a/on false "On already" ""
a/open false "Pull request #12 waits for a merge" ""`,
		several.TokenCounts: `a/private true "" ""
a/public true "" ""
a/half false "" "Saving is on, but its pull request isn't merged yet."
a/on false "On already" ""
a/open false "Pull request #12 waits for a merge" ""`,
	} {
		l := several.Rows(thing, repos, 9)
		if got := line(l); got != want {
			t.Errorf("%s:\n%s\nwant\n%s", thing, got, want)
		}
		if l.None || !strings.HasPrefix(l.Left, "4 repositories aren't listed") {
			t.Errorf("%s: None %v, Left %q", thing, l.None, l.Left)
		}
	}
	if l := several.Rows(several.SavedWork, repos[:1], 1); !l.None || l.Left != "" || l.Say != "Nothing is left to turn on here." {
		t.Errorf("all on: %+v", l)
	}
	if l := several.Rows(several.SavedWork, repos[5:6], 1); !l.None || !strings.HasPrefix(l.Say, "There is no repository here") {
		t.Errorf("none to change: %+v", l)
	}
}

// One press never takes more than Most, in the list and in what is sent, nor a
// repository of another workspace.
func TestMost(t *testing.T) {
	t.Parallel()
	var repos []several.Repo
	var names []string
	for i := range several.Most + 3 {
		names = append(names, fmt.Sprintf("a/r%d", i))
		repos = append(repos, several.Repo{Name: names[i], May: true, Can: true, Private: true})
	}
	on := 0
	for _, r := range several.Rows(several.SavedWork, repos, len(repos)).Rows {
		if r.On {
			on++
		}
	}
	if on != several.Most {
		t.Errorf("%d are ticked in advance, want %d", on, several.Most)
	}
	start, left := several.Start(append([]string{"b/else", "A/R0", "a/r0"}, names...), names)
	if len(start) != several.Most || start[0] != "a/r0" || start[1] != "a/r1" || left != 3 {
		t.Errorf("starts %v, %d left", start, left)
	}
	if got := several.LeftOver(left); got != "These are the first 20. Go back for the other 3." || several.LeftOver(0) != "" {
		t.Errorf("says %q", got)
	}
}

func TestDid(t *testing.T) {
	t.Parallel()
	for want, d := range map[string]several.Did{
		"Opened pull request #7. Merge it to start.":               {Number: 7, URL: "https://forge.example/7"},
		"Its pull request #7 was open already. Merge it to start.": {Number: 7, URL: "https://forge.example/7", Updated: true},
		"Everything was there already.":                            {Same: true},
		"No access. Copy the files by hand on its Setup.":          {Why: "No access. Copy the files by hand below.", Setup: "/r/a/b/setup"},
	} {
		d.Repo = "a/b"
		row := d.Row()
		if row.Title != "a/b" || row.Line != want {
			t.Errorf("%+v says %q, want %q", d, row.Line, want)
		}
		if d.Why != "" && (row.Tone != ui.ToneWarn || row.Action.Href != d.Setup) || d.URL != "" && row.Action.Href != d.URL {
			t.Errorf("%q leads to %+v", want, row.Action)
		}
	}
}

func TestPick(t *testing.T) {
	t.Parallel()
	both := []several.Thing{several.SavedWork, several.TokenCounts}
	for v, want := range map[string]several.Thing{"": several.SavedWork, "tokens": several.TokenCounts, "nonsense": several.SavedWork} {
		if got, ok := several.Pick(v, both); !ok || got != want {
			t.Errorf("%q picks %q", v, got)
		}
	}
	if _, ok := several.Pick("save", nil); ok {
		t.Error("picks one where none is offered")
	}
	if c := several.Ask(several.TokenCounts, both); len(c.Items) != 2 || c.Items[0].On || !c.Items[1].On {
		t.Errorf("asks %+v", c)
	}
}
