package knowledge

import (
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/principles"
	"github.com/mergepace/mergepace/internal/web/panels"
	"github.com/mergepace/mergepace/internal/web/ui"
	"github.com/mergepace/mergepace/internal/wording"
)

// Desk is where a panel's forms go and what they send along.
type Desk struct {
	// At are the panel's addresses; Base is the repository's.
	At   panels.Page
	Base string
	// May: the person may change it. A panel without that shows what is
	// saved, and p.Locked says why.
	May bool
	// Told and Checked are the versions the two addresses house rules save
	// at compare with (toldPath, checkedPath), as they were read: a panel can
	// have a form for each. Version is that of what any other form changes.
	Told, Checked, Version string
	// Tests is what Mergepace knows of the repository's test files, for the
	// check "Code changes and no test does".
	Tests TestsKnown
	// Recent is the files each of the last merged pull requests changed, and
	// Touches whether files is what a rule looks at: for how many reviews a
	// rule asks (reviewsWords). nil Touches: not said.
	Recent  [][]string
	Touches func(p agentrules.Principle, files []string) bool
	// Posted is a form that asked something or was refused, shown again as
	// it was filled in; nil shows what is saved.
	Posted url.Values
	// Reviews: "Add a house rule" was opened from repeated review findings
	// (Today's "Make this a rule?", the Report's suggestion): their files
	// fill in "Only for these files" and their pull requests are linked,
	// each at Pull's address. nil: opened as usual.
	Reviews *FromReviews
	Pull    func(n int) string
	// Connect is the app the address typed in "Paste an address" is in, when
	// it has to be connected first; nil otherwise.
	Connect *ConnectApp
	// Scope is "Who gets it?" (scope.go): the zero one asks nothing.
	// MoveLevel is the version of the workspace's list a move compares with,
	// and MovePrint the fingerprint of the repository's own lists.
	Scope                Scope
	MoveLevel, MovePrint string
}

// TestsKnown is which of a repository's files Mergepace counts as tests.
// Read is false when that isn't known yet: no change was checked and its
// files weren't read. Patterns is empty when none of its languages is known.
type TestsKnown struct {
	Read     bool
	Patterns []string
}

// words says who answers "Code changes and no test does" in this repository:
// Mergepace, by the tests it knows (own are those the rule names itself), or
// a reviewer.
func (k TestsKnown) words(own []principles.Pair) string {
	tests := slices.Clone(k.Patterns)
	for _, p := range own {
		if !slices.Contains(tests, p.Test) {
			tests = append(tests, p.Test)
		}
	}
	switch {
	case len(tests) > 0:
		more := ""
		if n := len(tests) - mostTestsShown; n > 0 {
			tests, more = tests[:mostTestsShown], " and "+strconv.Itoa(n)+" more"
		}
		return "Tests here are " + strings.Join(tests, ", ") + more + ". A change with code in another language goes to a reviewer."
	case k.Read:
		return "Mergepace can't tell the tests in this repository, so a reviewer checks it."
	}
	return "Mergepace looks for this repository's tests when it checks a change. When it can't tell them, a reviewer checks it."
}

// reviewsWords says what a rule p a reviewer checks costs, before it is
// turned on: a reviewer for each change it looks at, and how many of the
// last merged pull requests that is ("" for a rule no reviewer checks).
func (d Desk) reviewsWords(p agentrules.Principle) string {
	if !p.ReviewerChecked() {
		return ""
	}
	out := "With “" + FailsName(agentrules.BlockMerge) + "” or “" + FailsName(agentrules.SendBack) + "”, it starts a reviewer for each change it applies to, whatever your merge rules ask"
	if d.Touches == nil || len(d.Recent) == 0 {
		return out + "."
	}
	n := 0
	for _, files := range d.Recent {
		if d.Touches(p, files) {
			n++
		}
	}
	if len(d.Recent) == 1 {
		return out + ": " + strconv.Itoa(n) + " of the 1 pull request merged here so far."
	}
	return out + ": " + strconv.Itoa(n) + " of the last " + strconv.Itoa(len(d.Recent)) + " merged pull requests."
}

// costs adds s to what p costs.
func costs(p *ui.Panel, s string) { p.Cost = strings.TrimSpace(p.Cost + " " + s) }

// mostTestsShown bounds the test patterns a panel names.
const mostTestsShown = 4

// The addresses the house rules save at, under the repository's.
const (
	toldPath    = "/rules/agent-rules"
	checkedPath = "/rules/principles"
)

// Not a form field of today's handlers: the words, who reads it and whether
// it is checked, as "Add a house rule" asks them.
const (
	WordsField = "words"
	RoleField  = "role"
	CheckField = "check"
	// RolesSent says the form asked who reads a checked rule: one that
	// didn't ask keeps what is saved.
	RolesSent = "roles_sent"
	// FromCheck says a checked rule was saved from its engineers' panel.
	FromCheck = "from_check"
)

func (d Desk) was(name, saved string) string {
	if d.Posted.Has(name) {
		return strings.ReplaceAll(d.Posted.Get(name), "\r\n", "\n")
	}
	return saved
}

func hidden(pairs ...string) []ui.Field {
	var out []ui.Field
	for i := 0; i+1 < len(pairs); i += 2 {
		out = append(out, ui.Field{Name: pairs[i], Value: pairs[i+1]})
	}
	return out
}

// readers is "Who reads it?". Roles it can't offer are a choice of their own.
func readers(name, now string) ui.Choices {
	g := ui.Choices{Name: name, Label: "Who reads it?", Items: []ui.Choice{{Value: "", Title: "Everyone"},
		{Value: agentrules.RoleBuilder, Title: "Builders"}, {Value: agentrules.RoleReviewer, Title: "Reviewers"}}}
	return picked(g, now, func() string { return Upper(RolesText(strings.Split(now, ","))) })
}

// picked marks the choice now; a value none offers is a card of its own, so
// it is seen and stays as it is.
func picked(g ui.Choices, now string, say func() string) ui.Choices {
	for i := range g.Items {
		if g.Items[i].Value == now {
			g.Items[i].On = true
			return g
		}
	}
	g.Items = append(g.Items, ui.Choice{Value: now, Title: say(), Line: "What is in force now.", On: true})
	return g
}

// Upper is s with its first letter in upper case.
func Upper(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func lowerFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToLower(s[:1]) + s[1:]
}

// failing is "When the check fails", each choice with what it really does.
func failing(now string) ui.Choices {
	g := ui.Choices{Name: "when_fails", Label: "When the check fails", Items: []ui.Choice{
		{Value: agentrules.BlockMerge, Title: FailsName(agentrules.BlockMerge), Line: "It waits until a newer version passes."},
		{Value: agentrules.SendBack, Title: FailsName(agentrules.SendBack), Line: "It waits, and a builder is sent to fix it."},
		{Value: agentrules.Warn, Title: FailsName(agentrules.Warn), Line: "It says so on the change. The merge goes on."}}}
	return picked(g, now, func() string { return FailsName(now) })
}

// Add is "Add a house rule": the words, who reads it, and whether it is
// checked. With a check, the second step says which one fits and asks what
// happens when it fails.
func (d Desk) Add(p *ui.Panel) {
	if !d.May {
		return
	}
	words, role, check := d.was(WordsField, ""), d.was(RoleField, ""), d.was(CheckField, "yes")
	if d.Posted.Has(WordsField) && check == "yes" && strings.TrimSpace(words) != "" && p.Looser == nil {
		d.addChecked(p, words, role)
		return
	}
	p.Fields = []ui.PanelField{{Name: WordsField, Label: "Say it in your own words", Value: words, Placeholder: "Every change to code comes with a test.",
		Hint: agentrulesSecret, Area: true, First: true, Wrong: p.Problem != ""}}
	p.Groups = []ui.Choices{readers(RoleField, role), {Name: CheckField, Label: "Should Mergepace check it?", Items: []ui.Choice{
		{Value: "yes", Title: "Yes", Line: "Next, you pick what happens when a change breaks it.", On: check == "yes"},
		{Value: "no", Title: "No, only tell them", On: check != "yes"}}}}
	d.Scope.Ask(p, ScopeRule, d.was(ScopeField, ""))
	p.Save = &ui.Action{Label: "Add the rule", Post: d.Base + toldPath, Fields: hidden("action", "add", "v", d.Told)}
	d.fromReviews(p)
}

// fromReviews is what Add shows when it was opened from repeated review
// findings: what reviewers kept asking about, their pull requests to read,
// and "Only for these files" filled in with their files, which a check
// then looks at. Only the files and the numbers are given: the reviews'
// words stay on the pull requests, and the person writes the rule.
func (d Desk) fromReviews(p *ui.Panel) {
	f := d.Reviews
	if f == nil {
		return
	}
	n := len(f.Pulls)
	p.About = "Reviewers asked for changes on " + f.Files + " in " + wording.Count(n, "pull request", "pull requests") +
		". Read what they asked for, then say the fix in your own words."
	if n == 0 {
		p.About = "Reviewers kept asking for changes on " + f.Files + ". Say the fix they asked for in your own words."
	}
	for _, pr := range f.Pulls {
		row := ui.Row{Title: "Pull request #" + strconv.Itoa(pr), Line: "Its review asked for changes on these files."}
		if d.Pull != nil {
			row.Href = d.Pull(pr)
		}
		p.Rows = append(p.Rows, row)
	}
	// A rule that is only told keeps no files, so app.js hides this field
	// while "No, only tell them" is picked (the field stays in the panel, so
	// picking "Yes" again shows it).
	p.Fields = append(p.Fields, ui.PanelField{Name: AppliesField, Label: "Only for these files", Value: d.was(AppliesField, f.Files),
		Hint: "From the reviews. A check looks only at these. Clear it for every file."})
	p.Save.Fields = append(p.Save.Fields, hidden(FilesField, f.Files, PullsField, pullsText(f.Pulls))...)
}

// pullsText is pull request numbers as PullsField carries them.
func pullsText(prs []int) string {
	out := make([]string, len(prs))
	for i, n := range prs {
		out[i] = strconv.Itoa(n)
	}
	return strings.Join(out, ",")
}

const agentrulesSecret = "Never put a password or a key in a rule: every agent reads it."

// addChecked is the second step of Add: the check that fits the words.
func (d Desk) addChecked(p *ui.Panel, words, role string) {
	if all, _ := d.Scope.ForAll(d.Posted); all {
		d.addForAll(p, words, role)
		return
	}
	offer, ok := Match(words)
	c, fails := offer.Check, offer.Fails
	if only := strings.TrimSpace(d.was(AppliesField, "")); only != "" && len(offer.AppliesTo) == 0 {
		offer.AppliesTo = []string{only}
	}
	fields := hidden("action", "save", "v", d.Checked, WordsField, words, RoleField, role, CheckField, "yes", RolesSent, "1", "title", Title(words), "text", strings.TrimSpace(words))
	if ok {
		p.About = "“" + strings.TrimSpace(words) + "” Mergepace can check this by itself. A change breaks it when " + CheckWords(c) + "."
		fields = append(fields, checkFields(agentrules.Principle{CheckedBy: agentrules.ByRule, Check: c, AppliesTo: offer.AppliesTo})...)
	} else {
		fails = agentrules.Warn
		p.About = "“" + strings.TrimSpace(words) + "” No ready-made check fits these words, so a reviewer checks it when it reads a change."
		by := agentrules.Principle{CheckedBy: agentrules.ByReviewer, AppliesTo: offer.AppliesTo}
		fields = append(fields, checkFields(by)...)
		costs(p, d.reviewsWords(by))
	}
	p.Groups = []ui.Choices{failing(d.was("when_fails", fails))}
	p.Save = &ui.Action{Label: "Add the rule", Post: d.Base + checkedPath, Fields: fields}
	p.Second = &ui.Action{Label: "Only tell agents", Post: d.Base + toldPath, Target: "#panel",
		Fields: hidden("action", "add", "v", d.Told, WordsField, words, RoleField, role, CheckField, "no")}
}

// addForAll is the second step of Add for everyone in the workspace: the
// workspace's own rules are told, and Mergepace checks a rule for one
// repository at a time, so it says so and offers both.
func (d Desk) addForAll(p *ui.Panel, words, role string) {
	p.About = "“" + strings.TrimSpace(words) + "” Every agent of " + d.Scope.Workspace + " it is for will be told it. " +
		"Mergepace checks a rule in one repository at a time, so to have it checked, add it for " + d.Scope.Repo + " only."
	p.Save = &ui.Action{Label: "Tell everyone in " + d.Scope.Workspace, Post: d.Base + toldPath,
		Fields: hidden("action", "add", "v", d.Told, WordsField, words, RoleField, role, CheckField, "no", ScopeField, ScopeAll)}
	p.Second = &ui.Action{Label: "Check it in " + d.Scope.Repo + " only", Post: d.Base + toldPath, Target: "#panel",
		Fields: hidden("action", "add", "v", d.Told, WordsField, words, RoleField, role, CheckField, "yes", ScopeField, ScopeHere)}
}

// checkFields are how a rule is checked, as today's form sends it: a panel
// that doesn't ask it sends it back unchanged.
func checkFields(b agentrules.Principle) []ui.Field {
	out := hidden("checked_by", b.CheckedBy)
	if c := b.Check; c != nil {
		out = append(out, hidden("kind", string(c.Kind), "paths", strings.Join(c.Paths, "\n"), "pattern", c.Pattern)...)
		if c.Max > 0 {
			out = append(out, hidden("number", strconv.Itoa(c.Max))...)
		}
		if c.Regexp {
			out = append(out, hidden("regexp", "yes")...)
		}
	}
	return append(out, hidden("applies_to", strings.Join(b.AppliesTo, "\n"), "except_in", strings.Join(b.ExceptIn, "\n"))...)
}

// Show is the panel of one rule.
func (d Desk) Show(p *ui.Panel, r Rule) {
	p.ID, p.Title = r.ID, r.Title
	p.About = r.Text
	if r.Hidden {
		p.Title, p.About = "Rules from "+r.From, "Only people who can push to this repository see them."
		p.Locked = ""
		return
	}
	if r.From != "" {
		p.Needs = ""
		p.Cost = "From " + r.From + ". A rule from above can't be changed or hidden here."
	}
	switch {
	case !r.IsPrinciple():
		d.told(p, r)
	case r.From != "":
		d.inherited(p, r)
	default:
		d.checked(p, r)
	}
}

func (d Desk) told(p *ui.Panel, r Rule) {
	p.Now = Told + ". Nothing checks it, and " + RolesText(r.Roles) + " read it."
	if len(r.Roles) == 0 {
		p.Now = Told + ". Nothing checks it, and every agent reads it."
	}
	if r.From != "" {
		p.Locked = ""
		return
	}
	at := "." + strconv.Itoa(r.At)
	remove := &ui.Action{Label: "Remove it", Danger: true, Aria: "Remove " + r.Title, Post: d.Base + toldPath, Target: "#panel",
		Fields: hidden("action", "save", "v", d.Told, "rule_remove"+at, "1", WasField+at, Print(r.Block), NameField+at, r.Title)}
	switch {
	case !d.May:
		return
	case r.BeforeLock != "":
		p.Locked = r.BeforeLock + ": you can remove it, not change it."
		p.Second = remove
		return
	}
	p.About = "Every agent it is for reads it before each task."
	p.Fields = []ui.PanelField{{Name: "rule_title" + at, Label: "Short name", Value: d.was("rule_title"+at, r.Title), First: true},
		{Name: "rule_text" + at, Label: "What it says", Value: d.was("rule_text"+at, r.Text), Area: true, First: true}}
	if was := d.Posted.Get(WasField + at); was != "" && was != Print(r.Block) { // what was typed was for an older version
		p.About = "This rule changed while you had it open. It says now: “" + wording.Shorten(strings.Join(strings.Fields(r.Text), " "), 200) + "” What you typed is in the boxes: save it to keep it, or close this."
	}
	p.Groups = []ui.Choices{readers("rule_role"+at, d.was("rule_role"+at, strings.Join(r.Roles, ",")))}
	p.Save = &ui.Action{Label: "Save", Post: d.Base + toldPath, Fields: hidden("action", "save", "v", d.Told, "rule_roles"+at, "1", WasField+at, Print(r.Block), NameField+at, r.Title)}
	p.Second = remove
	if mv := d.Scope.Move(r.Title, d.Base+MovePath, MoveFields(ScopeRule, Print(r.Block), d.MovePrint, d.MoveLevel)...); mv != nil {
		p.Ways = append(p.Ways, mv)
	}
}

func (d Desk) checked(p *ui.Panel, r Rule) {
	p.Now = d.howChecked(r)
	remove := &ui.Action{Label: "Remove it", Danger: true, Aria: "Remove " + r.Title, Post: d.Base + checkedPath, Target: "#panel",
		Fields: hidden("action", "remove", "v", d.Checked, "id", r.Key)}
	engineers := ui.Row{ID: "feature-" + Of(CheckID, r.Key), Title: "For engineers", Line: "How it is checked, and in which folders.", Href: d.At.Open(Of(CheckID, r.Key)), Panel: d.At.Panel(Of(CheckID, r.Key))}
	p.Rare = append(p.Rare, engineers)
	costs(p, d.reviewsWords(r.Principle))
	switch {
	case !d.May:
		return
	case r.BeforeLock != "":
		p.Locked, p.Second = r.BeforeLock+": you can remove it, not change it.", remove
		return
	}
	p.About = ""
	p.Fields = []ui.PanelField{{Name: "title", Label: "Short name", Value: d.was("title", r.Title), First: true},
		{Name: "text", Label: "What it says", Value: d.was("text", r.Text), Area: true, First: true}}
	p.Groups = []ui.Choices{readers(RoleField, d.was(RoleField, strings.Join(r.Roles, ","))), failing(d.was("when_fails", r.Fails()))}
	p.Save = &ui.Action{Label: "Save", Post: d.Base + checkedPath,
		Fields: append(hidden("action", "save", "v", d.Checked, "id", r.Key, RolesSent, "1"), checkFields(r.Principle)...)}
	p.Second = remove
	d.number(p, r, remove)
}

// NumberChoiceField is sent by either answer to "Check 50 too?".
const NumberChoiceField = "number_choice"

// number handles a rule whose check has a number (lines or files). When the
// words typed now give one other number, the save asked about it: the panel
// offers "Check 50" and "Only change the words". Otherwise, when the words
// give none or several, it says what is checked and lets the number change
// right there.
func (d Desk) number(p *ui.Panel, r Rule, remove *ui.Action) {
	c := r.Check
	if c == nil || principles.Unit(c.Kind, c.Max) == "" {
		return
	}
	if n, ask := principles.NumberAsk(c, r.Text, d.was("text", r.Text), c.Max); ask && d.Posted.Has("text") && p.Problem != "" {
		p.Problem = principles.NumberAskWords(c, n)
		base := hidden("action", "save", "v", d.Checked, "id", r.Key, RolesSent, "1",
			"title", d.was("title", r.Title), "text", d.was("text", r.Text), RoleField, d.was(RoleField, strings.Join(r.Roles, ",")), "when_fails", d.was("when_fails", r.Fails()))
		pick := func(choice string, number int) []ui.Field {
			return append(slices.Clone(base), hidden(append([]string{NumberChoiceField, choice, "number", strconv.Itoa(number)}, checkRest(r.Principle)...)...)...)
		}
		p.Save = &ui.Action{Label: "Check " + strconv.Itoa(n), Post: d.Base + checkedPath, Fields: pick("check", n)}
		p.Second = &ui.Action{Label: "Only change the words", Post: d.Base + checkedPath, Fields: pick("words", c.Max)}
		return
	}
	_, found := principles.NumberIn(d.was("text", r.Text), c.Kind)
	if found == principles.OneNumber {
		return
	}
	// Words with no number or several: the number is changed here.
	p.Now = strings.TrimSpace(p.Now + " Checked: " + principles.Unit(c.Kind, c.Max) + ".")
	p.Fields = append(p.Fields, ui.PanelField{Name: "number", Label: "Checked: " + principles.Unit(c.Kind, c.Max) + ". Number to check", Value: d.was("number", strconv.Itoa(c.Max))})
	p.Save.Fields = slices.DeleteFunc(slices.Clone(p.Save.Fields), func(f ui.Field) bool { return f.Name == "number" })
}

// checkRest is checkFields without the number, as hidden pairs.
func checkRest(b agentrules.Principle) []string {
	out := []string{"checked_by", b.CheckedBy}
	if c := b.Check; c != nil {
		out = append(out, "kind", string(c.Kind), "paths", strings.Join(c.Paths, "\n"), "pattern", c.Pattern)
		if c.Regexp {
			out = append(out, "regexp", "yes")
		}
	}
	return append(out, "applies_to", strings.Join(b.AppliesTo, "\n"), "except_in", strings.Join(b.ExceptIn, "\n"))
}

// howChecked says who checks a rule, when a change breaks it, and what
// happens then; for tests, also whether Mergepace knows them here.
func (d Desk) howChecked(r Rule) string {
	if !r.Checked() {
		return "Only told to agents. Its check is off."
	}
	out := r.CheckedBy()
	if r.RuleChecked() {
		out += " A change breaks it when " + CheckWords(r.Check) + "."
	}
	out += " Then: " + strings.ToLower(FailsName(r.Fails())) + "."
	if r.RuleChecked() && r.Check != nil && r.Check.Kind == principles.CodeWithoutTests {
		out += " " + d.Tests.words(r.Check.Pairs)
	}
	return out
}

// inherited is a checked rule from above: here it can only be made stricter.
func (d Desk) inherited(p *ui.Panel, r Rule) {
	p.Now = d.howChecked(r)
	costs(p, d.reviewsWords(r.Principle))
	base := r.Fails()
	if r.Above != "" {
		base = r.Above
	}
	g := ui.Choices{Name: "when_fails", Label: "When the check fails here", Items: []ui.Choice{
		{Value: "", Title: FailsName(base), Line: "As set by " + r.From + ".", On: r.Above == ""}}}
	for _, v := range []string{agentrules.Warn, agentrules.BlockMerge, agentrules.SendBack} {
		if agentrules.Strictness(v) > agentrules.Strictness(base) {
			g.Items = append(g.Items, ui.Choice{Value: v, Title: FailsName(v), On: r.Above != "" && r.Fails() == v})
		}
	}
	if len(g.Items) == 1 || !d.May {
		return
	}
	p.Groups = []ui.Choices{g}
	p.Save = &ui.Action{Label: "Save", Post: d.Base + checkedPath, Fields: hidden("action", "stricter", "v", d.Checked, "id", r.Key)}
}

// Folder is one of the repository's top folders a check can be about.
type Folder struct{ Name, Value string }

// kinds are the checks a person can pick, in plain words, with the field
// each takes.
var kinds = []struct {
	Kind principles.Kind
	Text string
}{
	{principles.CodeWithoutTests, "Code changes and no test does"},
	{principles.CodeWithoutDocs, "Files change and nothing in the paths below does"},
	{principles.OutsidePaths, "A file outside its task changes"},
	{principles.MaxLines, "More lines change than the number below"},
	{principles.MaxFiles, "More files change than the number below"},
	{principles.Touches, "A file in the paths below changes"},
	{principles.OnlyIn, "A file outside the paths below changes"},
	{principles.AddsPattern, "A line with the text below is added"},
}

// Check is the engineers' panel of a checked rule: who checks it, what breaks
// it, and in which folders.
func (d Desk) Check(p *ui.Panel, r Rule, folders []Folder) {
	p.ID, p.Title = Of(CheckID, r.Key), "For engineers"
	p.About = "How “" + r.Title + "” is checked."
	p.Back = &ui.Action{Label: "Back", Href: d.At.Open(r.ID), Get: d.At.Panel(r.ID)}
	if d.May && r.BeforeLock != "" {
		d.May, p.Locked = false, r.BeforeLock+": you can remove it, not change it."
	}
	c := r.Check
	if c == nil {
		c = &principles.Check{}
	}
	by := picked(ui.Choices{Name: "checked_by", Label: "Who checks it?", Items: []ui.Choice{{Value: agentrules.ByRule, Title: "Mergepace"},
		{Value: agentrules.ByReviewer, Title: "A reviewer"}, {Value: agentrules.ByBoth, Title: "Both"}}}, d.was("checked_by", r.Block.CheckedBy), func() string { return "Both" })
	number := ""
	if c.Max > 0 {
		number = strconv.Itoa(c.Max)
	}
	what := ui.PanelField{Name: "kind", Label: "A change breaks it when"}
	now := d.was("kind", string(c.Kind))
	if now == "" {
		what.Options = append(what.Options, ui.PanelOption{Text: "Pick one", On: true})
	}
	for _, k := range kinds {
		what.Options = append(what.Options, ui.PanelOption{Value: string(k.Kind), Text: k.Text, On: string(k.Kind) == now})
	}
	regexpOn := c.Regexp
	if d.Posted != nil {
		regexpOn = d.Posted.Get("regexp") == "yes"
	}
	p.Groups = []ui.Choices{by}
	// What a reviewer costs, also while Mergepace alone checks it: this is
	// where that changes.
	ask := r.Principle
	ask.CheckedBy = agentrules.ByReviewer
	costs(p, "When a reviewer checks it: "+lowerFirst(d.reviewsWords(ask)))
	p.Fields = []ui.PanelField{what,
		{Name: "number", Label: "Number", Value: d.was("number", number), Number: true, Min: "1"},
		{Name: "paths", Label: "Paths, one a line", Value: d.was("paths", strings.Join(c.Paths, "\n")), Area: true},
		{Name: "pattern", Label: "Text to look for", Value: d.was("pattern", c.Pattern)},
		{Name: "regexp", Label: "How to read that text", Multi: true, Options: []ui.PanelOption{{Value: "yes", Text: "It is a regular expression", On: regexpOn}}},
	}
	p.Fields = append(p.Fields, d.folders("applies_to", "Looks only in these folders", "None means every file.", r.AppliesTo, folders)...)
	p.Fields = append(p.Fields, d.folders("except_in", "Never looks in these folders", "", r.ExceptIn, folders)...)
	if !d.May {
		for i := range p.Fields {
			p.Fields[i].Disabled = true
		}
		for i := range p.Groups[0].Items {
			p.Groups[0].Items[i].Disabled = true
		}
		return
	}
	p.Save = &ui.Action{Label: "Save", Post: d.Base + checkedPath,
		Fields: hidden("action", "save", "v", d.Checked, "id", r.Key, "title", r.Title, "text", r.Text, "when_fails", r.Fails(), FromCheck, "1")}
}

// folders are the fields of a list of paths: the repository's top folders to
// tick, and the rest typed.
func (d Desk) folders(name, label, hint string, saved []string, offered []Folder) []ui.PanelField {
	now := slices.Clone(saved)
	if d.Posted != nil {
		now = append(slices.Clone(d.Posted[name+"_pick"]), strings.Fields(d.Posted.Get(name))...)
	}
	pick := ui.PanelField{Name: name + "_pick", Label: label, Hint: hint, Multi: true}
	var typed []string
	for _, f := range offered {
		pick.Options = append(pick.Options, ui.PanelOption{Value: f.Value, Text: f.Name, On: slices.Contains(now, f.Value)})
	}
	for _, v := range now {
		if !slices.ContainsFunc(offered, func(f Folder) bool { return f.Value == v }) {
			typed = append(typed, v)
		}
	}
	rest := ui.PanelField{Name: name, Label: label + ", one a line", Hint: hint, Value: strings.Join(typed, "\n"), Area: true}
	if len(offered) == 0 {
		return []ui.PanelField{rest}
	}
	rest.Label, rest.Hint = "Another path, one a line", ""
	return []ui.PanelField{pick, rest}
}

// plainBasics are the starter rules in plain words, in agentrules.Starter's
// order; what agents get, word for word, is under For engineers.
var plainBasics = []string{
	"Change only the files of its own task",
	"Never push to the main branch",
	"Never put secrets in code, logs or messages",
	"Read the repository's instructions before building",
	"Ask when something is unclear",
}

// Basics is the panel of the server's own rules.
func Basics(p *ui.Panel, blocks []agentrules.Block, starter bool) {
	p.Now = "Always on"
	var exact []string
	for i, b := range blocks {
		exact = append(exact, b.Title+": "+b.Text)
		if starter && len(blocks) == len(plainBasics) {
			p.Rows = append(p.Rows, ui.Row{Title: plainBasics[i]})
			continue
		}
		p.Rows = append(p.Rows, ui.Row{Title: b.Title, Line: b.Text})
	}
	if starter && len(exact) > 0 {
		p.Texts = []ui.PanelText{{Title: "The words agents get:", Text: strings.Join(exact, "\n"), Folded: true}}
	}
	if len(blocks) == 0 {
		p.Now, p.About = "None", "This server gives agents no rules of its own."
	}
}

// Packs is the panel of the ready-made sets, each added in one press.
func (d Desk) Packs(p *ui.Panel, blocks []agentrules.Block) { p.Rows = d.packRows(blocks) }

// packRows is a row for each ready-made set, beside blocks: the rules there
// are. What each set checks is folded under it.
func (d Desk) packRows(blocks []agentrules.Block) (rows []ui.Row) {
	for _, pk := range agentrules.Packs() {
		row := ui.Row{Title: pk.Title, Line: pk.Asks}
		all := true
		for _, l := range pk.Lines {
			row.Details = append(row.Details, l.Says)
			all = all && slices.ContainsFunc(blocks, func(b agentrules.Block) bool { return b.Title == l.Block.Title })
		}
		switch {
		case all:
			row.Pill = &ui.Pill{Text: "Added", Tone: ui.ToneOK}
		case d.May:
			row.Action = &ui.Action{Label: "Add", Aria: "Add " + pk.Title, Post: d.Base + checkedPath, Target: "#panel",
				Fields: hidden("action", "pack", "v", d.Checked, "pack", pk.ID)}
		}
		rows = append(rows, row)
	}
	return rows
}

// First are the ready-made sets as the page offers them while a repository
// has no rule yet; the zero value draws nothing but its place.
type First struct {
	Rows []ui.Row
	// Swap puts it in the place of the one on the page.
	Swap bool
}

// First offers the sets to someone who may add one, beside rules.
func (d Desk) First(rules []Rule) First {
	if !d.May || len(rules) > 0 {
		return First{}
	}
	return First{Rows: d.packRows(nil)}
}

// The checklist's panels save where they always did, with every field of its
// form: a line or a list left as it is in force stays inherited.
const checklistPath = "/settings/merge"

// Checklist is what the checklist's form holds: the lines, and the files that
// count as what, one a line.
type Checklist struct {
	Tests, Docs, Note          bool
	Code, TestFiles, DocsFiles string
	NoteFiles, Held            string
	Own                        bool
}

func (c Checklist) fields(version string) []ui.Field {
	out := hidden("action", "checklist_save", "v", version)
	if c.Held != "" {
		out = append(out, hidden("lv", c.Held)...)
	}
	return out
}

func oneZero(b bool) string {
	if b {
		return "1"
	}
	return "0"
}

// Lines asks which lines of the checklist are on.
func (d Desk) Lines(p *ui.Panel, c Checklist) {
	p.Groups, p.Fields, p.Save, p.Second = nil, nil, nil, nil
	if c.NoteFiles == "" && p.Cost == "" {
		p.Cost = "Change notes: nothing is said until you name their files, under Which files count as what."
	}
	for _, l := range []struct {
		name, ask string
		on        bool
	}{{"tests", "Say if tests are missing?", c.Tests}, {"docs", "Say if docs are missing?", c.Docs}, {"change_note", "Say if a change note is missing?", c.Note}} {
		on := d.was(l.name, oneZero(l.on)) == "1"
		p.Groups = append(p.Groups, ui.Choices{Name: l.name, Label: l.ask, Items: []ui.Choice{{Value: "1", Title: "Yes", On: on, Disabled: !d.May}, {Value: "0", Title: "No", On: !on, Disabled: !d.May}}})
	}
	if !d.May {
		return
	}
	p.Save = &ui.Action{Label: "Save", Post: d.Base + checklistPath, Fields: append(c.fields(d.Version),
		hidden("code_files", c.Code, "test_files", c.TestFiles, "docs_files", c.DocsFiles, "change_note_files", c.NoteFiles)...)}
	if c.Own {
		f := c.fields(d.Version)
		f[0].Value = "checklist_reset"
		p.Second = &ui.Action{Label: "Use what is set above", Post: d.Base + checklistPath, Target: "#panel", Fields: f}
	}
}

// Files asks which files count as what.
func (d Desk) Files(p *ui.Panel, c Checklist) {
	p.Groups, p.Fields, p.Save, p.Second = nil, nil, nil, nil
	for _, l := range []struct{ name, label, saved string }{{"code_files", "Code, one a line", c.Code}, {"test_files", "Tests, one a line", c.TestFiles},
		{"docs_files", "Docs, one a line", c.DocsFiles}, {"change_note_files", "Change notes, one a line", c.NoteFiles}} {
		p.Fields = append(p.Fields, ui.PanelField{Name: l.name, Label: l.label, Value: d.was(l.name, l.saved), Area: true, Disabled: !d.May})
	}
	if d.May {
		p.Save = &ui.Action{Label: "Save", Post: d.Base + checklistPath, Fields: append(c.fields(d.Version),
			hidden("tests", oneZero(c.Tests), "docs", oneZero(c.Docs), "change_note", oneZero(c.Note), "from_files", "1")...)}
	}
}
