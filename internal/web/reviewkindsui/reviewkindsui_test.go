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
		if g.Other != nil {
			f.Set(g.Other.Name, g.Other.Value)
		}
	}
	for _, x := range p.Fields {
		f.Set(x.Name, x.Value)
		for _, o := range x.Options {
			if o.On {
				f.Set(x.Name, o.Value)
			}
		}
	}
	for i := 0; i < len(set); i += 2 {
		f.Set(set[i], set[i+1])
	}
	return f
}

// Add one lists the kinds Mergepace found files for first (Security, from
// the risky files), then the rest in the design's order, then the two for
// builders; one that is on isn't offered again. Mergepace names no files for
// the rest: it offers to ask one of the team's agents (one run, said first),
// every pull request, or a label.
func TestAddListsFittingKindsFirst(t *testing.T) {
	t.Parallel()
	d := desk()
	d.Tree, d.CanAsk = append(slices.Clone(tree), "go.mod"), true
	p := &ui.Panel{ID: AddID}
	d.Add(p)
	items := p.Groups[0].Items
	if len(items) != 10 || items[0].Title != "Security" || !items[0].On || items[1].Title != "Database" || items[7].Title != reviewkinds.TryItName || items[8].Title != "Bug fix" || items[9].Title != "Clean-up" {
		t.Fatalf("cards = %+v, want Security picked, then Database, Try the app, and the two for builders last, of 10", items)
	}
	if !strings.HasPrefix(items[0].Line, "This repository has 1 file, the files its rules already treat as risky.") {
		t.Errorf("line = %q", items[0].Line)
	}
	for _, c := range items[1:7] {
		if c.Line != "" {
			t.Errorf("%s: %q, want nothing said about its files", c.Title, c.Line)
		}
	}
	calls := p.Groups[1].Items
	if len(calls) != 4 || !calls[0].On || calls[0].Title != "Files that match" || calls[1].Value != byAsk || calls[2].Value != byEvery || calls[3].Value != byLabel {
		t.Errorf("which pull requests = %+v, want the files found picked first", calls)
	}
	p = &ui.Panel{ID: AddID}
	d.Posted = form(kindField, "Database")
	d.Add(p)
	calls = p.Groups[1].Items
	if len(calls) != 3 || calls[0].Value != byAsk || !calls[0].On || !strings.HasPrefix(calls[0].Line, "Uses one run of your agents.") || calls[1].Value != byEvery || calls[2].Value != byLabel {
		t.Fatalf("for a kind with no files found = %+v, want Ask (one run, said first), Every pull request, a label", calls)
	}
	if p.Groups[1].Other != nil || len(p.Fields) != 0 {
		t.Errorf("nothing to type before asking: %+v %+v", p.Groups[1].Other, p.Fields)
	}
	p = &ui.Panel{ID: AddID}
	desk(database("**/*.sql")).Add(p)
	if slices.ContainsFunc(p.Groups[0].Items, func(c ui.Choice) bool { return c.Title == "Database" }) {
		t.Error("Database is on and still offered")
	}
}

// TestNoFileNamesOffered fails when Add one offers files for a kind by a
// language, a framework or a folder name again (owner, 2026-12-27).
func TestNoFileNamesOffered(t *testing.T) {
	t.Parallel()
	d := desk()
	d.Tree = []string{"db/migrations/001.sql", "web/templates/a.html", "src/app.test.ts", "package.json", "api/openapi.yaml"}
	p := &ui.Panel{ID: AddID}
	d.Add(p)
	for _, f := range p.Save.Fields {
		// Security's are the files the repository's rules already treat as
		// risky: no file ending or folder of a language.
		if strings.HasPrefix(f.Name, foundField) && f.Name != foundField+ID("Security") {
			t.Errorf("Add one offers files Mergepace made up: %s = %q", f.Name, f.Value)
		}
	}
}

// With no agent to ask, the files are named by the admin; nothing is said
// before anything is saved.
func TestAddWithNothingSaved(t *testing.T) {
	t.Parallel()
	d := desk()
	d.Tree, d.Pulls = nil, nil
	p := &ui.Panel{ID: AddID}
	d.Add(p)
	for _, c := range p.Groups[0].Items[:7] {
		if c.Line != "" {
			t.Errorf("%s says %q", c.Title, c.Line)
		}
	}
	for _, c := range p.Groups[1].Items {
		if strings.Contains(c.Line, "last") || c.Value == byAsk {
			t.Errorf("%s says %q", c.Title, c.Line)
		}
	}
	if o := p.Groups[1].Other; o == nil || o.Name != filesField || o.Wrong {
		t.Errorf("other = %+v, want the files", o)
	}
	if got := line(database("**/*.sql"), nil); got != "builders not told · review needed" {
		t.Errorf("row = %q, want no count of files", got)
	}
}

// Turning on takes the pick alone where Mergepace found the files; every pull
// request keeps them, and a label needs no files.
func TestTurnOn(t *testing.T) {
	t.Parallel()
	d := desk()
	d.Tree = append(slices.Clone(tree), "go.mod")
	p := &ui.Panel{ID: AddID}
	d.Add(p)
	got := d.Press(AddID, posted(p))
	if got.Problem != "" || len(got.Own) != 1 || got.Said != "Security is on" {
		t.Fatalf("press = %+v", got)
	}
	if k := got.Own[0]; !k.Needed() || k.Every() || !slices.Contains(k.Files, "go.mod") || k.Builders == nil || !k.Builders.On {
		t.Errorf("saved %+v, want Security, needed, on its files, builders told", k)
	}
	every := d.Press(AddID, posted(p, callsField, byEvery))
	if len(every.Own) != 1 || !slices.Contains(every.Own[0].Files, "**") || !slices.Contains(every.Own[0].Files, "go.mod") {
		t.Errorf("every pull request saved %+v, want ** and its files kept", every.Own)
	}
	label := d.Press(AddID, form(kindField, "Database", callsField, byLabel, labelsField, "db\n"))
	if len(label.Own) != 1 || len(label.Own[0].Files) != 0 || !slices.Equal(label.Own[0].Labels, []string{"db"}) || !label.Own[0].Needed() {
		t.Errorf("by a label = %+v", label)
	}
	if none := d.Press(AddID, form(kindField, "Database", callsField, byLabel)); none.Own != nil || none.Problem == "" {
		t.Errorf("a label left out = %+v", none)
	}
}

// Asking an agent saves nothing and turns nothing on: the press names the
// kind to ask about. Without an agent to ask it is refused in words.
func TestAskAnAgent(t *testing.T) {
	t.Parallel()
	d := desk()
	d.CanAsk = true
	got := d.Press(AddID, form(kindField, "Database", callsField, byAsk))
	if got.Ask != "Database" || got.Own != nil || got.Problem != "" || got.Said != "" {
		t.Fatalf("press = %+v, want Ask Database and nothing saved", got)
	}
	d.CanAsk = false
	if got := d.Press(AddID, form(kindField, "Database", callsField, byAsk)); got.Ask != "" || got.Own != nil || got.Problem != noAsk {
		t.Errorf("with no agent to ask = %+v", got)
	}
}

// A kind Mergepace finds no files for is never turned on for nothing, nor on
// every pull request by itself: its files are asked for.
func TestTurnOnAsksForFilesItCantFind(t *testing.T) {
	t.Parallel()
	d := desk()
	f := form(kindField, "Speed", callsField, byFiles)
	got := d.Press(AddID, f)
	if got.Own != nil || got.Problem != "Name the files Speed reads, one a line, or pick another way." {
		t.Fatalf("press = %+v", got)
	}
	d.Posted = f
	p := &ui.Panel{ID: AddID, Problem: got.Problem}
	d.Add(p)
	if o := p.Groups[1].Other; o == nil || o.Name != filesField || !o.Wrong {
		t.Fatalf("other = %+v, want its files", p.Groups[1].Other)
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

func TestBlock(t *testing.T) {
	t.Parallel()
	bug := reviewkinds.Kind{Name: "Bug fix", Labels: []string{"bug"}, NoReview: true, Builders: &reviewkinds.Builders{On: true, Text: "x"}}
	both, soft, every, quiet := database("**/*.sql"), database("**/*.sql"), database("**/*.sql", "**"), database("**/*.sql")
	both.Builders = bug.Builders
	soft.Name, soft.Advice, soft.Labels = "Soft", true, []string{"db"}
	every.Name = "All"
	quiet.Name, quiet.NoReview, quiet.Builders = "Quiet", true, bug.Builders
	b := desk(both, bug, soft, every, quiet).Block(true)
	var got []string
	for _, r := range b.Rows {
		got = append(got, r.Title+" · "+r.Line)
	}
	want := []string{
		"Database · 2 files · builders told · review needed",
		"Bug fix · 1 label · builders told",
		"Soft · 2 files · 1 label · builders not told · review is advice only",
		"All · every pull request · builders not told · review needed",
		"Quiet · 2 files · builders told · no review",
		"Add one · Security, database, design, tests and more.",
	}
	if b.Title != "Kinds of work" || !slices.Equal(got, want) {
		t.Errorf("%s:\n%s\nwant\n%s", b.Title, strings.Join(got, "\n"), strings.Join(want, "\n"))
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

// Each half goes off and on again alone and keeps its words. With both off
// the form says so, and Turn off removes the kind.
func TestEachHalfAlone(t *testing.T) {
	t.Parallel()
	k := database("a")
	k.Builders = &reviewkinds.Builders{On: true, Text: "mine"}
	press := func(k reviewkinds.Kind, set ...string) Press {
		t.Helper()
		d, p := desk(k), &ui.Panel{ID: ID("Database")}
		if !d.Show(p) {
			t.Fatal("no panel")
		}
		return d.Press(p.ID, posted(p, set...))
	}
	untold := press(k, toldField, off)
	if len(untold.Own) != 1 || untold.Own[0].Builders.On || untold.Own[0].Builders.Text != "mine" || !untold.Own[0].Needed() {
		t.Fatalf("builders off = %+v", untold)
	}
	if back := press(untold.Own[0], toldField, on); !back.Own[0].Builders.On || back.Own[0].Builders.Text != "mine" {
		t.Errorf("builders on again = %+v", back.Own[0].Builders)
	}
	unread := press(k, neededField, off)
	if len(unread.Own) != 1 || !unread.Own[0].NoReview || !unread.Own[0].Builders.On || unread.Own[0].Text != "Locks" {
		t.Fatalf("review off = %+v", unread)
	}
	if back := press(unread.Own[0], neededField, needed); !back.Own[0].Needed() || back.Own[0].Text != "Locks" || back.Own[0].Size != reviewkinds.SizeStrong {
		t.Errorf("review on again = %+v", back.Own[0])
	}
	if got := press(k, toldField, off, neededField, off); got.Own != nil || !strings.Contains(got.Problem, "press Turn off") {
		t.Errorf("both off = %+v", got)
	}
	if got := desk(k).Press(ID("Database"), form(panels.TurnField, off)); got.Problem != "" || len(got.Own) != 0 || got.Said != "Database is off" {
		t.Errorf("turned off = %+v", got)
	}
}

// A kind from before builders were told anything starts that half with the
// ready-made words, and saving it as it is adds nothing.
func TestTurnOnTheMissingHalf(t *testing.T) {
	t.Parallel()
	d, p := desk(database("a")), &ui.Panel{ID: ID("Database")}
	d.Show(p)
	if got := d.Press(p.ID, posted(p)); got.Own[0].Builders != nil {
		t.Errorf("saved as it is: %+v", got.Own[0].Builders)
	}
	got := d.Press(p.ID, posted(p, toldField, on))
	if b := got.Own[0].Builders; b == nil || !b.On || !strings.HasPrefix(b.Text, "The old version still runs beside a migration") {
		t.Errorf("builders told: %+v", b)
	}
}

// Bug fix needs nothing typed; Clean-up asks for the team's own label. Both
// show the builders' half alone.
func TestKindsForBuildersOnly(t *testing.T) {
	t.Parallel()
	d := desk()
	got := d.Press(AddID, form(kindField, "Bug fix", callsField, byEvery))
	if len(got.Own) != 1 || !got.Own[0].NoReview || !got.Own[0].Builders.On || !slices.Equal(got.Own[0].Labels, []string{"bug"}) || len(got.Own[0].Files) != 0 {
		t.Fatalf("Bug fix = %+v", got)
	}
	d.Posted = form(kindField, "Clean-up", callsField, byFiles)
	refused := d.Press(AddID, d.Posted)
	if refused.Own != nil || refused.Problem != "Name the label your team gives Clean-up tasks." {
		t.Fatalf("Clean-up = %+v", refused)
	}
	p := &ui.Panel{ID: AddID, Problem: refused.Problem}
	d.Add(p)
	if len(p.Fields) != 1 || p.Fields[0].Name != labelsField || !p.Fields[0].Wrong {
		t.Fatalf("fields = %+v, want its label", p.Fields)
	}
	clean := d.Press(AddID, posted(p, labelsField, "tidy"))
	if len(clean.Own) != 1 || !slices.Equal(clean.Own[0].Labels, []string{"tidy"}) {
		t.Fatalf("Clean-up = %+v", clean)
	}
	d = desk(clean.Own...)
	p = &ui.Panel{ID: ID("Clean-up")}
	if !d.Show(p) || len(p.Groups) != 0 {
		t.Fatalf("groups = %+v, want none", p.Groups)
	}
	var names []string
	for _, f := range p.Fields {
		names = append(names, f.Name)
	}
	if !slices.Equal(names, []string{labelsField, tellField, leastField}) {
		t.Errorf("fields = %v, want its label, the builders' words and their size", names)
	}
	k := d.Press(p.ID, posted(p, tellField, "Only move lines.", leastField, reviewkinds.SizeStrong)).Own[0]
	if !k.NoReview || !k.Builders.On || k.Builders.Text != "Only move lines." || k.Builders.Size != reviewkinds.SizeStrong || !slices.Equal(k.Labels, []string{"tidy"}) {
		t.Errorf("saved %+v, %+v", k, k.Builders)
	}
	if got := d.Press(p.ID, posted(p, labelsField, "")); got.Own != nil || !strings.HasPrefix(got.Problem, "Name the label") {
		t.Errorf("no label = %+v", got)
	}
}

// "These agents first" shows once there is something to pick between, and a
// connection that is gone stays until somebody picks another.
func TestTheseAgentsFirst(t *testing.T) {
	t.Parallel()
	k := database("a")
	k.Builders = &reviewkinds.Builders{On: true, Text: "x"}
	first := func(d Desk) (*ui.Panel, *ui.PanelField) {
		p := &ui.Panel{ID: ID("Database")}
		d.Show(p)
		for i := range p.Fields {
			if p.Fields[i].Name == firstField {
				return p, &p.Fields[i]
			}
		}
		return p, nil
	}
	d := desk(k)
	d.Connections = []Connection{{ID: "l-1", Name: "Builder · strong"}}
	if _, f := first(d); f != nil {
		t.Errorf("one connection is asked about: %+v", f)
	}
	d.Connections = append(d.Connections, Connection{ID: "l-2", Name: "Builder · standard"})
	p, f := first(d)
	if f == nil || len(f.Options) != 3 || !f.Options[0].On {
		t.Fatalf("field = %+v, want no one first and the two", f)
	}
	got := d.Press(p.ID, posted(p, firstField, "l-2"))
	if got.Own[0].Builders.Connection != "l-2" || got.Own[0].Builders.Size != "" {
		t.Fatalf("saved %+v", got.Own[0].Builders)
	}
	d = desk(got.Own...)
	if p, f = first(d); f == nil || !f.Options[len(f.Options)-1].On || strings.Contains(f.Options[len(f.Options)-1].Text, "l-2") {
		t.Fatalf("field = %+v, want the one that is gone, without its ID", f)
	}
	if again := d.Press(p.ID, posted(p)); again.Own[0].Builders.Connection != "l-2" {
		t.Errorf("saving as it is took it away: %+v", again.Own[0].Builders)
	}
}

// A kind set above can't be changed here, and a form shown before somebody
// else's save changes nothing.
func TestPressRefuses(t *testing.T) {
	t.Parallel()
	d := desk()
	d.Kinds, d.Above = []reviewkinds.Kind{database("a")}, []reviewkinds.Kind{database("a")}
	p := &ui.Panel{ID: ID("Database")}
	if !d.Show(p) || p.Save != nil || p.Second != nil || !strings.Contains(p.Locked, "set above this repository") || !p.Fields[0].Disabled || !p.Groups[1].Other.Disabled {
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

// Accepting an agent's files: a kind that is on reads them in place of its
// own (one on every pull request stays so); a ready-made kind that is off is
// turned on with them by the admin's press; one set above can't be changed.
func TestAccept(t *testing.T) {
	t.Parallel()
	on := []reviewkinds.Kind{database("db/**"), {Name: "Speed", Files: []string{"hot/**", reviewkinds.EveryPull}, Text: "x", Size: reviewkinds.SizeStandard}}
	got, was, err := Accept(on, nil, "database", []string{"schema/**", "db/**"})
	if err != nil || !was || !slices.Equal(got[0].Files, []string{"schema/**", "db/**"}) || !slices.Equal(on[0].Files, []string{"db/**"}) {
		t.Fatalf("on: %+v %v %v (the list given stays as it was)", got, was, err)
	}
	if got, _, _ := Accept(on, nil, "Speed", []string{"cpu/**"}); !got[1].Every() {
		t.Errorf("a kind on every pull request stays so: %+v", got[1])
	}
	got, was, err = Accept(on, nil, "Design", []string{"ui/**"})
	if err != nil || was || len(got) != 3 || got[2].Name != "Design" || !slices.Equal(got[2].Files, []string{"ui/**"}) || !got[2].Needed() {
		t.Fatalf("off: %+v %v %v", got, was, err)
	}
	if _, _, err := Accept(nil, []reviewkinds.Kind{database("db/**")}, "Database", []string{"x/**"}); err != ErrSetAbove {
		t.Errorf("set above: %v", err)
	}
	for _, name := range []string{"Clean-up", "Nope"} {
		if _, _, err := Accept(nil, nil, name, []string{"x/**"}); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
