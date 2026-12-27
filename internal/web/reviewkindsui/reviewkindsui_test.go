package reviewkindsui

import (
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/reviewkinds"
	"github.com/mergepace/mergepace/internal/web/panels"
	"github.com/mergepace/mergepace/internal/web/ui"
)

var (
	tree  = []string{"db/migrations/001.sql", "db/migrations/002.sql", "main.go", "web/templates/a.html"}
	pulls = Pulls{{"main.go"}, {"db/migrations/003.sql", "main.go"}, {"web/templates/b.html"}, {"README.md"}}
)

func desk(own ...reviewkinds.Kind) Desk {
	at := func(id string) string { return "/panel/" + id }
	return Desk{Kinds: own, Own: own, Tree: tree, Pulls: pulls, Version: "7", At: panels.Page{Post: "/post", Self: "/self", Panel: at, Open: at}}
}

func database(files ...string) reviewkinds.Kind {
	return reviewkinds.Kind{Name: "Database", Files: files, Text: "Locks", Size: reviewkinds.SizeStrong}
}

func form(kv ...string) url.Values {
	f := url.Values{panels.VersionField + setting: {"7"}}
	for i := 0; i < len(kv); i += 2 {
		f.Set(kv[i], kv[i+1])
	}
	return f
}

// posted is what p's Save sends as it is drawn: the hidden fields, the cards
// that are picked and what is typed, with set over them.
func posted(p *ui.Panel, set ...string) url.Values {
	f := url.Values{}
	for _, x := range p.Save.Fields {
		f.Set(x.Name, x.Value)
	}
	for _, g := range p.Groups {
		for _, c := range g.Items {
			if c.On {
				f.Set(g.Name, c.Value)
			}
		}
	}
	for _, x := range p.Fields {
		f.Set(x.Name, x.Value)
	}
	for i := 0; i < len(set); i += 2 {
		f.Set(set[i], set[i+1])
	}
	return f
}

// Add one lists the kinds that fit first, with why and how many pull requests
// each would have read; one that is on isn't offered again.
func TestAddListsFittingKindsFirst(t *testing.T) {
	t.Parallel()
	p := &ui.Panel{ID: AddID}
	desk().Add(p)
	items := p.Groups[0].Items
	if len(items) != 7 || items[0].Title != "Database" || !items[0].On || items[1].Title != "Design" {
		t.Fatalf("cards = %+v, want Database picked, then Design, of 7", items)
	}
	if want := "This repository has 2 migration and SQL files. It would have read 1 of the last 4 pull requests."; items[0].Line != want {
		t.Errorf("line = %q, want %q", items[0].Line, want)
	}
	for _, c := range items[2:] {
		if c.Line != "Mergepace found no files for it here." {
			t.Errorf("%s: %q", c.Title, c.Line)
		}
	}
	calls := p.Groups[1].Items
	if !calls[0].On || calls[0].Title != "Files that match" || calls[1].Line != "It would have read 4 of the last 4 pull requests." {
		t.Errorf("which pull requests = %+v, want files picked first", calls)
	}
	if len(p.Fields) != 0 {
		t.Errorf("Add one asks to type %+v", p.Fields)
	}
	p = &ui.Panel{ID: AddID}
	desk(database("**/*.sql")).Add(p)
	if slices.ContainsFunc(p.Groups[0].Items, func(c ui.Choice) bool { return c.Title == "Database" }) {
		t.Error("Database is on and still offered")
	}
}

// With nothing saved yet no number is said, no kind is said not to fit, and
// the files are asked for at once.
func TestAddWithNothingSaved(t *testing.T) {
	t.Parallel()
	d := desk()
	d.Tree, d.Pulls = nil, nil
	p := &ui.Panel{ID: AddID}
	d.Add(p)
	for _, c := range p.Groups[0].Items {
		if c.Line != "" {
			t.Errorf("%s says %q", c.Title, c.Line)
		}
	}
	for _, c := range p.Groups[1].Items {
		if strings.Contains(c.Line, "last") {
			t.Errorf("%s says %q", c.Title, c.Line)
		}
	}
	if len(p.Fields) != 1 || p.Fields[0].Name != filesField || p.Fields[0].Wrong {
		t.Errorf("fields = %+v, want the files", p.Fields)
	}
	if got := line(database("**/*.sql"), nil, nil); got != "needed" {
		t.Errorf("row = %q, want no count of files", got)
	}
}

// Turning on takes the pick alone: the files are those Mergepace found, and
// the approval is needed.
func TestTurnOn(t *testing.T) {
	t.Parallel()
	d := desk()
	p := &ui.Panel{ID: AddID}
	d.Add(p)
	got := d.Press(AddID, posted(p))
	if got.Problem != "" || len(got.Own) != 1 || got.Said != "Database is on" {
		t.Fatalf("press = %+v", got)
	}
	if k := got.Own[0]; !k.Needed() || k.Every() || !slices.Contains(k.Files, "**/*.sql") || k.Builders == nil || !k.Builders.On {
		t.Errorf("saved %+v, want Database, needed, on its files, builders told", k)
	}
	every := d.Press(AddID, posted(p, callsField, byEvery))
	if len(every.Own) != 1 || !slices.Contains(every.Own[0].Files, "**") || !slices.Contains(every.Own[0].Files, "**/*.sql") {
		t.Errorf("every pull request saved %+v, want ** and its files kept", every.Own)
	}
}

// A kind Mergepace finds no files for is never turned on for nothing, nor on
// every pull request by itself: its files are asked for.
func TestTurnOnAsksForFilesItCantFind(t *testing.T) {
	t.Parallel()
	d := desk()
	f := form(kindField, "Speed", callsField, byFiles)
	got := d.Press(AddID, f)
	if got.Own != nil || got.Problem != "Name the files Speed reads, one a line, or pick Every pull request." {
		t.Fatalf("press = %+v", got)
	}
	d.Posted = f
	p := &ui.Panel{ID: AddID, Problem: got.Problem}
	d.Add(p)
	if len(p.Fields) != 1 || p.Fields[0].Name != filesField || !p.Fields[0].Wrong {
		t.Fatalf("fields = %+v, want its files", p.Fields)
	}
	if got = d.Press(AddID, posted(p, filesField, " internal/report/** \n\ninternal/report/**")); len(got.Own) != 1 || !slices.Equal(got.Own[0].Files, []string{"internal/report/**"}) {
		t.Errorf("press = %+v", got)
	}
	if got = d.Press(AddID, form(kindField, "Speed", callsField, byEvery)); len(got.Own) != 1 || !slices.Equal(got.Own[0].Files, []string{"**"}) {
		t.Errorf("every = %+v", got)
	}
	if got = d.Press(AddID, form(kindField, "Nope", callsField, byEvery)); got.Own != nil || got.Problem == "" {
		t.Errorf("a kind that isn't listed: %+v", got)
	}
}

// The row says the files, if it is needed, and how many pull requests.
func TestBlock(t *testing.T) {
	t.Parallel()
	told := reviewkinds.Kind{Name: "Bug fix", Labels: []string{"bug"}, NoReview: true, Builders: &reviewkinds.Builders{On: true, Text: "x"}}
	soft, every := database("**/*.sql"), database("**/*.sql", "**")
	soft.Name, soft.Advice, soft.Labels = "Soft", true, []string{"db"}
	every.Name = "All"
	b := desk(database("**/*.sql"), told, soft, every).Block(true)
	var got []string
	for _, r := range b.Rows {
		got = append(got, r.Title+": "+r.Line)
	}
	want := []string{
		"Database: 2 files · needed · 1 of the last 4 pull requests",
		"Soft: 2 files · 1 label · advice only · 1 of the last 4 pull requests",
		"All: every pull request · needed · 4 of the last 4 pull requests",
		"Add one: Security, database, design, tests and more.",
	}
	if !slices.Equal(got, want) {
		t.Errorf("rows:\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if b = desk().Block(false); len(b.Rows) != 0 {
		t.Errorf("someone who may not change it is offered %+v", b.Rows)
	}
}

// A kind's own panel holds everything it is, and saves each part.
func TestShowSavesEachPart(t *testing.T) {
	t.Parallel()
	d := desk(database("**/*.sql", "db/**"))
	p := &ui.Panel{ID: ID("Database")}
	if !d.Show(p) || p.Title != "Database" || p.Second == nil {
		t.Fatalf("panel = %+v", p)
	}
	if line := p.Groups[0].Items[0].Line; line != "It would have read 1 of the last 4 pull requests." {
		t.Errorf("files that match says %q", line)
	}
	same := d.Press(p.ID, posted(p))
	if len(same.Own) != 1 || !slices.Equal(same.Own[0].Files, d.Own[0].Files) || same.Own[0].Advice || same.Own[0].Text != "Locks" {
		t.Errorf("saving as it is changed it: %+v", same)
	}
	got := d.Press(p.ID, posted(p, callsField, byEvery, neededField, advice, sizeField, reviewkinds.SizeStandard, textField, "New", filesField, "a/**"))
	if k := got.Own[0]; !k.Every() || !slices.Equal(ownFiles(k), []string{"a/**"}) || !k.Advice || k.Size != reviewkinds.SizeStandard || k.Text != "New" {
		t.Errorf("saved %+v", k)
	}
	if d.Own[0].Every() || d.Own[0].Text != "Locks" {
		t.Error("the list in force changed")
	}
	for name, c := range map[string]struct {
		set  []string
		want string
	}{
		"no files": {[]string{filesField, " "}, "Name the files Database reads"},
		"no text":  {[]string{textField, ""}, "needs a text"},
	} {
		if got := d.Press(p.ID, posted(p, c.set...)); got.Own != nil || !strings.Contains(got.Problem, c.want) {
			t.Errorf("%s: %+v", name, got)
		}
	}
	// Going back from every pull request finds the files it had.
	d = desk(database("**/*.sql", "**"))
	p = &ui.Panel{ID: ID("Database")}
	d.Show(p)
	if got := d.Press(p.ID, posted(p, callsField, byFiles)); !slices.Equal(got.Own[0].Files, []string{"**/*.sql"}) {
		t.Errorf("back to its files = %+v", got)
	}
}

// Turning one off removes it; what it tells builders stays, and turning it on
// again keeps that.
func TestTurnOffKeepsWhatBuildersAreTold(t *testing.T) {
	t.Parallel()
	alone, both := database("a"), database("b")
	both.Name, both.Builders = "Tests", &reviewkinds.Builders{On: true, Text: "mine"}
	d := desk(alone, both)
	turn := form(panels.TurnField, off)
	if got := d.Press(ID("Database"), turn); len(got.Own) != 1 || got.Own[0].Name != "Tests" {
		t.Errorf("off = %+v", got)
	}
	got := d.Press(ID("Tests"), turn)
	if len(got.Own) != 2 || !got.Own[1].NoReview || got.Own[1].Builders.Text != "mine" {
		t.Fatalf("off = %+v", got)
	}
	if err := reviewkinds.ValidateList(got.Own); err != nil {
		t.Error(err)
	}
	again := desk(got.Own...).Press(AddID, form(kindField, "Tests", callsField, byFiles, foundField+ID("Tests"), "x"))
	if k := again.Own[1]; len(again.Own) != 2 || k.NoReview || !k.Needed() || k.Builders.Text != "mine" || !slices.Equal(k.Files, []string{"b"}) {
		t.Errorf("on again = %+v", again)
	}
}

// A kind set above can't be changed here, and a form shown before somebody
// else's save changes nothing.
func TestPressRefuses(t *testing.T) {
	t.Parallel()
	d := desk()
	d.Kinds, d.Above = []reviewkinds.Kind{database("a")}, []reviewkinds.Kind{database("a")}
	p := &ui.Panel{ID: ID("Database")}
	if !d.Show(p) || p.Save != nil || p.Second != nil || !strings.Contains(p.Locked, "set above this repository") || !p.Fields[0].Disabled {
		t.Errorf("panel = %+v", p)
	}
	if got := d.Press(p.ID, form(panels.TurnField, off)); !got.Stale || got.Own != nil {
		t.Errorf("turned off from below: %+v", got)
	}
	old := form(panels.TurnField, off)
	old.Set(panels.VersionField+setting, "6")
	if got := desk(database("a")).Press(p.ID, old); !got.Stale || got.Own != nil {
		t.Errorf("an old form: %+v", got)
	}
	if desk().Show(&ui.Panel{ID: ID("Gone")}) {
		t.Error("a kind that isn't on has a panel")
	}
}

// At the most kinds a repository may have, nothing is offered.
func TestAddSaysWhenFull(t *testing.T) {
	t.Parallel()
	var ks []reviewkinds.Kind
	for i := range reviewkinds.MaxKinds {
		k := database("a")
		k.Name = "Own " + string(rune('a'+i))
		ks = append(ks, k)
	}
	p := &ui.Panel{ID: AddID}
	desk(ks...).Add(p)
	if p.Save != nil || !strings.HasPrefix(p.About, "8 kinds is the most") {
		t.Errorf("panel = %+v", p)
	}
}
