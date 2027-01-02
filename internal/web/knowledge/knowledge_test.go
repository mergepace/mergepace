package knowledge

import (
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/featurelist"
	"github.com/mergepace/mergepace/internal/principles"
	"github.com/mergepace/mergepace/internal/web/panels"
	"github.com/mergepace/mergepace/internal/web/ui"
)

var (
	names = featurelist.Names{Host: "Codehost", HostKey: "codehost", Trackers: "One or Two"}
	at    = panels.Page{Close: "/k", Panel: func(id string) string { return "/panel/" + id }, Open: func(id string) string { return "/k?open=" + id }}
)

func rows(f Facts, section string) []ui.Row {
	for _, s := range Sections(f, names, at) {
		if s.Title == section {
			return s.Rows
		}
	}
	return nil
}

func rowOf(f Facts, id string) ui.Row {
	for _, s := range Sections(f, names, at) {
		for _, r := range s.Rows {
			if r.ID == "feature-"+id {
				return r
			}
		}
	}
	return ui.Row{}
}

// The page answers its question in one order, and is never an empty card.
func TestKnowledgeSections(t *testing.T) {
	t.Parallel()
	var got []string
	for _, s := range Sections(Facts{}, names, at) {
		got = append(got, s.Title)
		if len(s.Rows) == 0 {
			t.Errorf("%s is empty on the first day", s.Title)
		}
		for _, r := range s.Rows {
			if r.Panel == "" || r.Href == "" || r.Title == "" || r.Line == "" || r.Value == "" {
				t.Errorf("%s: a row needs a name, a line, a value and a panel: %+v", s.Title, r)
			}
		}
	}
	if want := []string{"House rules", "Documents and skills", "Decisions", "Your code"}; !slices.Equal(got, want) {
		t.Fatalf("sections %v, want %v", got, want)
	}
}

func principle(id, title, by, fails string, c *principles.Check) agentrules.Block {
	return agentrules.Block{Title: title, Text: "Say what it means.", Principle: agentrules.Principle{ID: id, CheckedBy: by, WhenFails: fails, Check: c}}
}

// Told rules, checked ones and the checklist's lines are one list, and each
// says what it really does: only a checked rule can stop a merge.
func TestHouseRulesAreOneList(t *testing.T) {
	t.Parallel()
	blocks := []agentrules.Block{
		{Title: "Small steps", Text: "One change at a time.", Roles: []string{"builder"}},
		principle("p1", "No secrets", agentrules.ByRule, agentrules.BlockMerge, &principles.Check{Kind: principles.AddsPattern, Pattern: "x"}),
		principle("p2", "Clean code", agentrules.ByReviewer, agentrules.Warn, nil),
		principle("p3", "Outside calls", agentrules.ByRule, agentrules.Advise, &principles.Check{Kind: principles.AddsPattern, Pattern: "y"}),
		principle("p4", "Unreadable", agentrules.ByRule, "sometimes", &principles.Check{Kind: principles.MaxLines, Max: 3}),
	}
	f := Facts{Rules: Own(blocks, ""), Basics: agentrules.Starter(), Starter: true, Lines: Lines(true, false, true, true)}
	var got []string
	for _, r := range rows(f, HouseRules) {
		got = append(got, r.Title+" = "+r.Value)
	}
	want := []string{"Small steps = Told", "No secrets = Stop the merge", "Clean code = Only warn", "Outside calls = Told", "Unreadable = Send it back",
		"Tests with a change = Only reports", "A change note = Only reports", "5 basics = Always on", "Add a house rule = Add"}
	if !slices.Equal(got, want) {
		t.Fatalf("rows:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if r := rowOf(f, "r1.p1"); !strings.HasPrefix(r.Line, "Checked by Mergepace.") {
		t.Errorf("a checked rule doesn't say who checks it: %q", r.Line)
	}
	if r := rowOf(f, "r1.p2"); !strings.HasPrefix(r.Line, "Checked by a reviewer.") {
		t.Errorf("a reviewer's rule: %q", r.Line)
	}
	// With every line off (a change note says nothing until its files are
	// named), one row still leads to them.
	f.Lines = Lines(false, false, true, false)
	if r := rowOf(f, "r2"); r.Value != "Off" {
		t.Errorf("the checklist can't be turned on again: %+v", r)
	}
}

func TestRulesFromAbove(t *testing.T) {
	t.Parallel()
	from := func(agentrules.From) string { return "the workspace" }
	above := []agentrules.Rule{{Title: "Be kind", Text: "Kind.", From: agentrules.From{Level: agentrules.LevelOrganization}},
		{Title: "No secrets", Text: "Never.", Principle: agentrules.Principle{ID: "org:p1", CheckedBy: agentrules.ByReviewer, WhenFails: agentrules.Warn}, From: agentrules.From{Level: agentrules.LevelOrganization}}}
	rules := Above(above, []agentrules.Override{{Principle: "org:p1", WhenFails: agentrules.BlockMerge}}, from)
	if v, _ := rules[1].Value(); v != "Stop the merge" || rules[1].Above != agentrules.Warn {
		t.Fatalf("a stricter answer here: %q %q", v, rules[1].Above)
	}
	d := Desk{At: at, Base: "/r/a/b", May: true, Told: "v1", Checked: "v2"}
	p := &ui.Panel{}
	d.Show(p, rules[1])
	if len(p.Groups) != 1 || p.Second != nil || len(p.Fields) != 0 {
		t.Fatalf("a rule from above can only get stricter: %+v", p)
	}
	var offered []string
	for _, c := range p.Groups[0].Items {
		offered = append(offered, c.Value)
	}
	if !slices.Equal(offered, []string{"", agentrules.BlockMerge, agentrules.SendBack}) {
		t.Errorf("offered %q", offered)
	}
	p = &ui.Panel{}
	if d.Show(p, rules[0]); p.Save != nil || p.Second != nil || !strings.Contains(p.Cost, "the workspace") {
		t.Errorf("a told rule from above can be changed here: %+v", p)
	}
}

// Who may not change a rule sees all of it and no form.
func TestMemberSeesValues(t *testing.T) {
	t.Parallel()
	d := Desk{At: at, Base: "/r/a/b"}
	for _, r := range Own([]agentrules.Block{{Title: "Small steps", Text: "One."}, principle("p1", "Clean code", agentrules.ByReviewer, agentrules.Warn, nil)}, "") {
		p := &ui.Panel{}
		if d.Show(p, r); p.Save != nil || p.Second != nil || len(p.Groups)+len(p.Fields) > 0 || p.Now == "" || p.About == "" {
			t.Errorf("%s: %+v", r.Title, p)
		}
	}
	p := &ui.Panel{}
	if d.Add(p); p.Save != nil {
		t.Errorf("a member can add: %+v", p)
	}
}

// The panel of "code changes and no test does" says who answers it in this
// repository: Mergepace, by the tests it knows, or a reviewer.
func TestTestsRuleSaysWhoAnswers(t *testing.T) {
	t.Parallel()
	const asks = "Mergepace can't tell the tests in this repository, so a reviewer checks it."
	tests := func(pairs ...principles.Pair) *principles.Check {
		return &principles.Check{Kind: principles.CodeWithoutTests, Pairs: pairs}
	}
	for name, c := range map[string]struct {
		known TestsKnown
		check *principles.Check
		want  string
	}{
		"known":            {TestsKnown{Read: true, Patterns: []string{"**/*_test.go"}}, tests(), "Tests here are **/*_test.go. A change with code in another language goes to a reviewer."},
		"many":             {TestsKnown{Read: true, Patterns: []string{"a", "b", "c", "d", "e", "f"}}, tests(), "Tests here are a, b, c, d and 2 more."},
		"not known":        {TestsKnown{Read: true}, tests(), asks},
		"the rule's own":   {TestsKnown{Read: true}, tests(principles.Pair{Code: "**/*.rs", Test: "tests/**"}), "Tests here are tests/**."},
		"not read yet":     {TestsKnown{}, tests(), "When it can't tell them, a reviewer checks it."},
		"another check":    {TestsKnown{Read: true}, &principles.Check{Kind: principles.OutsidePaths}, ""},
		"no check to read": {TestsKnown{Read: true}, nil, ""},
	} {
		r := Own([]agentrules.Block{principle("p1", "Tests with code", agentrules.ByRule, agentrules.BlockMerge, c.check)}, "")[0]
		above := r
		above.From = "the workspace"
		for _, r := range []Rule{r, above} {
			p := &ui.Panel{}
			Desk{At: at, Base: "/r/a/b", May: true, Tests: c.known}.Show(p, r)
			if c.want == "" && strings.Contains(p.Now, "reviewer") || !strings.Contains(p.Now, c.want) {
				t.Errorf("%s (from %q): %q, want %q", name, r.From, p.Now, c.want)
			}
		}
	}
}

func field(p *ui.Panel, name string) string {
	for _, f := range p.Save.Fields {
		if f.Name == name {
			return f.Value
		}
	}
	return ""
}

// Add asks for the words first; with a check, the second step offers the one
// that fits, in words, and never shows its pattern.
func TestAddOffersTheCheckThatFits(t *testing.T) {
	t.Parallel()
	d := Desk{At: at, Base: "/r/a/b", May: true, Told: "v1", Checked: "v2"}
	p := &ui.Panel{}
	if d.Add(p); p.Save.Post != "/r/a/b/rules/agent-rules" || field(p, "action") != "add" || len(p.Groups) != 2 {
		t.Fatalf("first step: %+v", p)
	}
	d.Posted = url.Values{WordsField: {"Never put a password in the code."}, CheckField: {"yes"}, RoleField: {"builder"}}
	p = &ui.Panel{}
	if d.Add(p); p.Save.Post != "/r/a/b/rules/principles" || field(p, "kind") != string(principles.AddsPattern) || field(p, "checked_by") != agentrules.ByRule ||
		field(p, "title") != "Never put a password in the code" || field(p, "role") != "builder" || !p.Groups[0].Items[0].On {
		t.Fatalf("second step: %+v", p)
	}
	if strings.Contains(p.About, field(p, "pattern")) || p.Second == nil {
		t.Errorf("the pattern is on screen, or there is no way to only tell: %q", p.About)
	}
	d.Posted.Set(WordsField, "Be kind in reviews.")
	p = &ui.Panel{}
	if d.Add(p); field(p, "checked_by") != agentrules.ByReviewer || field(p, "kind") != "" || !strings.Contains(p.About, "a reviewer checks it") {
		t.Fatalf("no match: %+v", p)
	}
}

func TestTitles(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"Be kind.":                  "Be kind",
		"  One. Two.\nThree":        "One",
		"First line\nsecond line":   "First line",
		strings.Repeat("word ", 40): strings.TrimSpace(strings.Repeat("word ", 16))[:74] + "…",
	} {
		if got := Title(in); !strings.HasPrefix(got, want[:min(len(want), 20)]) || len([]rune(got)) > 81 || strings.HasSuffix(got, ".") {
			t.Errorf("Title(%q) = %q, want like %q", in, got, want)
		}
	}
	for in, want := range map[string]string{
		"https://docs.example.com/guide/handbook?x=1": "handbook",
		"https://docs.example.com":                    "docs.example.com",
		"acme/handbook:docs/rules.md@main":            "rules.md",
		"acme/handbook.wiki":                          "handbook.wiki",
	} {
		if got := DocTitle(in); got != want {
			t.Errorf("DocTitle(%q) = %q, want %q", in, got, want)
		}
	}
}

// "Agents must read this" has its field, starts at today's default (only when
// useful), and one set above has no control and says by whom.
func TestDocumentMustRead(t *testing.T) {
	t.Parallel()
	d := Desk{At: at, Base: "/r/a/b", May: true, Told: "v1", Checked: "v2"}
	group := func(p *ui.Panel, name string) *ui.Choices {
		for i := range p.Groups {
			if p.Groups[i].Name == name {
				return &p.Groups[i]
			}
		}
		return nil
	}
	p := &ui.Panel{}
	d.Address(p, []Source{{"git", "Repository file"}, {"web", "Web page"}, {"a", "App A"}, {"b", "App B"}})
	if g := group(p, MustField); g == nil || g.Label != "Agents must read this" || !g.Items[0].On || g.Items[0].Value != "off" {
		t.Fatalf("add: %+v", p.Groups)
	}
	if g := group(p, WhereField); len(g.Items) != 3 {
		t.Errorf("where: %+v", g.Items)
	}
	own := Doc{ID: "doc.x", At: 2, Ref: agentrules.Reference{Source: "web", Address: "https://a", Title: "Guide"}}
	p = &ui.Panel{}
	if d.Doc(p, own); group(p, "ref_must.2") == nil || !strings.Contains(p.Now, "useful") {
		t.Fatalf("own: %+v", p)
	}
	own.MustFrom = "the workspace"
	p = &ui.Panel{}
	if d.Doc(p, own); group(p, "ref_must.2") != nil || !strings.Contains(p.Now, "Set by the workspace") {
		t.Fatalf("set above: %+v", p)
	}
}

func TestValuesOfTheOtherRows(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		id, want string
		f        Facts
	}{
		{"docs2", "None", Facts{}},
		{"docs2", "3", Facts{Docs: DocFacts{Total: 3}}},
		{"docs2", "1 new version", Facts{Docs: DocFacts{Total: 3, Waiting: 1}}},
		{"docs2", "Not shown", Facts{Docs: DocFacts{Hidden: 2}}},
		{"dec", "None", Facts{}},
		{"dec", "4", Facts{Dec: DecisionFacts{Standing: 4}}},
		{"dec", "1 to confirm", Facts{Dec: DecisionFacts{Standing: 4, Waiting: 1}}},
		{"dec", "Can't be read", Facts{Dec: DecisionFacts{Problem: "no database"}}},
		{"code", "Not sent", Facts{}},
		{"code", "Nothing yet", Facts{Code: CodeFacts{On: true}}},
		{"code", "Sent", Facts{Code: CodeFacts{On: true, Text: "x\n- Mostly Go."}}},
		{"files", "Not checked yet", Facts{}},
		{"files", "2 missing", Facts{Files: FileFacts{Known: true, Looked: 5, Missing: 2}}},
		{"files", "All there", Facts{Files: FileFacts{Known: true, Looked: 5}}},
		{"files", "Off", Facts{Files: FileFacts{Known: true}}},
	} {
		if got := rowOf(c.f, c.id).Value; got != c.want {
			t.Errorf("%s: %q, want %q", c.id, got, c.want)
		}
	}
	if got := rowOf(Facts{Code: CodeFacts{On: true, Text: "About:\n- Mostly Go.\n- Tests sit beside the code they test (`a_test.go`)."}}, "code").Line; got != "Mostly Go. Tests sit beside the code they test (a_test.go)." {
		t.Errorf("code line %q", got)
	}
}

// Each form sends the version its own address compares with.
func TestEachFormHasItsOwnVersion(t *testing.T) {
	t.Parallel()
	d := Desk{At: at, Base: "/r/a/b", May: true, Told: "v1", Checked: "v2", Posted: url.Values{WordsField: {"Tests come with code."}, CheckField: {"yes"}}}
	p := &ui.Panel{}
	d.Add(p)
	version := func(a *ui.Action) string {
		for _, f := range a.Fields {
			if f.Name == "v" {
				return f.Value
			}
		}
		return ""
	}
	if version(p.Save) != "v2" || version(p.Second) != "v1" {
		t.Errorf("save %q, only tell %q", version(p.Save), version(p.Second))
	}
}

// A rule added before the workspace locked them can only be removed, a
// checked one too.
func TestCheckedRuleBeforeALock(t *testing.T) {
	t.Parallel()
	rule := Own([]agentrules.Block{principle("p1", "Few lines", agentrules.ByRule, agentrules.Warn, &principles.Check{Kind: principles.MaxLines, Max: 3})}, "Added before acme locked rules")[0]
	d := Desk{At: at, Base: "/r/a/b", May: true}
	p, check := &ui.Panel{}, &ui.Panel{}
	d.Show(p, rule)
	d.Check(check, rule, nil)
	if p.Save != nil || len(p.Fields) != 0 || p.Second == nil || p.Second.Label != "Remove it" || !strings.Contains(p.Locked, "you can remove it") {
		t.Errorf("its panel: %+v", p)
	}
	if check.Save != nil || check.Locked == "" {
		t.Errorf("the engineers' panel: %+v", check)
	}
}

// Undo is the opposite save of the one thing that changed, and none for more.
func TestUndoOfOneSave(t *testing.T) {
	t.Parallel()
	a, b := agentrules.Block{Title: "A", Text: "a"}, agentrules.Block{Title: "B", Text: "b", Roles: []string{"builder"}}
	doc := agentrules.Reference{Source: "web", Address: "https://a/x", Title: "X", MustRead: true, Files: []string{"a/**"}, Version: "stay"}
	get := func(fields []ui.Field, name string) string {
		for _, f := range fields {
			if f.Name == name {
				return f.Value
			}
		}
		return ""
	}
	said, back := Undo([]agentrules.Block{a}, []agentrules.Block{a, b}, nil, nil, "v")
	if said != "“B” → added" || get(back, "rule_remove.1") != "1" || get(back, "v") != "v" {
		t.Errorf("added: %q %v", said, back)
	}
	said, back = Undo([]agentrules.Block{b, a}, []agentrules.Block{a}, nil, nil, "v")
	if said != "“B” → removed" || get(back, "new_title") != "B" || get(back, "new_role") != "builder" {
		t.Errorf("removed: %q %v", said, back)
	}
	if said, back = Undo([]agentrules.Block{a}, []agentrules.Block{b}, nil, nil, "v"); said != "“B” changed" || get(back, "rule_title.0") != "A" {
		t.Errorf("changed: %q %v", said, back)
	}
	_, back = Undo(nil, nil, []agentrules.Reference{doc}, nil, "v")
	form := url.Values{}
	for _, f := range back {
		form.Set(f.Name, f.Value)
	}
	if got := PostedDoc(form, "acme/app", true); !agentrules.SameReference(got, doc) {
		t.Errorf("a document put back: %+v, want %+v", got, doc)
	}
	if _, back = Undo([]agentrules.Block{a}, []agentrules.Block{b, a}, []agentrules.Reference{doc}, nil, "v"); back != nil {
		t.Errorf("two changes in one save have one Undo: %v", back)
	}
}

func TestPanelOf(t *testing.T) {
	t.Parallel()
	rules := []agentrules.Block{{Title: "A", Text: "a"}}
	refs := []agentrules.Reference{{Source: "web", Address: "https://a"}}
	for _, c := range []struct {
		form  url.Values
		saved bool
		want  string
	}{
		{url.Values{"action": {"add"}}, false, "addrule"},
		{url.Values{"action": {"save"}, "rule_title.0": {"x"}}, false, Of(ToldID, Print(rules[0]))},
		{url.Values{"action": {"save"}, "rule_remove.0": {"1"}}, false, Of(ToldID, Print(rules[0]))},
		{url.Values{"action": {"save"}, "rule_remove.0": {"1"}}, true, "addrule"},
		{url.Values{"action": {"save"}, "rule_title.9": {"x"}}, false, "addrule"},
		{url.Values{"action": {"save"}, "ref_must.0": {"on"}}, true, DocKey(refs[0])},
		{url.Values{"action": {"save"}, "ref_remove.0": {"1"}}, true, "docs2"},
		{url.Values{"accept": {"7:v2"}, "doc_at": {"0"}}, true, DocKey(refs[0])},
		{url.Values{"accept": {"7:v2"}}, false, "docs2"},
		{url.Values{"action": {"suggest-apply"}}, false, SuggestedID},
	} {
		if got := PanelOf(c.form, rules, refs, c.saved); got != c.want {
			t.Errorf("%v saved %v: %s, want %s", c.form, c.saved, got, c.want)
		}
	}
}

// Before a rule a reviewer checks is turned on, its panel says that it starts
// a reviewer for each change it applies to, and how many of the last pull
// requests that is.
func TestRuleSaysHowManyReviewsItAsks(t *testing.T) {
	t.Parallel()
	d := Desk{At: at, Base: "/r/a/b", May: true, Recent: [][]string{{"web/a.go"}, {"docs/a.md"}, {"web/b.go", "docs/b.md"}},
		Touches: func(p agentrules.Principle, files []string) bool {
			return len(p.AppliesTo) == 0 || slices.ContainsFunc(files, func(f string) bool { return strings.HasPrefix(f, "docs/") })
		}}
	const starts = "it starts a reviewer for each change it applies to, whatever your merge rules ask"
	show := func(d Desk, by string, applies ...string) string {
		r := principle("p1", "Clean code", by, agentrules.Warn, nil)
		r.Principle.AppliesTo = applies
		p := &ui.Panel{}
		d.Show(p, Own([]agentrules.Block{r}, "")[0])
		return p.Cost
	}
	if got := show(d, agentrules.ByReviewer); !strings.Contains(got, starts+": 3 of the last 3 merged pull requests.") {
		t.Errorf("a rule for every file: %q", got)
	}
	if got := show(d, agentrules.ByReviewer, "docs/**"); !strings.Contains(got, starts+": 2 of the last 3 merged pull requests.") {
		t.Errorf("a rule for docs: %q", got)
	}
	d.Recent = nil
	if got := show(d, agentrules.ByReviewer); !strings.Contains(got, starts+".") || strings.Contains(got, " 0 of") {
		t.Errorf("no merge kept: %q", got)
	}
	if got := show(d, agentrules.ByRule); strings.Contains(got, "reviewer for each change") {
		t.Errorf("a rule Mergepace checks: %q", got)
	}
}

// A long fact line is cut at the end of a whole word (#1819).
func TestCodeFactsLineCutsAtAWord(t *testing.T) {
	t.Parallel()
	c := CodeFacts{Text: "- " + strings.Repeat("alphabet ", 30)}
	got := c.line()
	if !strings.HasSuffix(got, "alphabet…") || len([]rune(got)) > 160 {
		t.Errorf("line %q", got)
	}
}
