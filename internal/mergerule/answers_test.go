package mergerule

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
)

var (
	agent   = Outcome{Kind: ReviewerAgent}
	person1 = Outcome{Kind: People, People: 1}
	people3 = Outcome{Kind: People, People: 3}
	merges  = Outcome{Kind: AgentMerges}
	never   = Outcome{Kind: Never}
	risky   = []string{"**/auth/**", ".github/**"}
)

// head is the table's lines 1 to 3 with answer 3 = then.
func head(then Outcome) []Rule {
	return []Rule{
		{Name: "Tests not passing", When: Cond{CI: NotPassing}, Then: never},
		{Name: "Risky files", When: Cond{Touches: risky}, Then: then},
		{Name: "Security alert open", When: Cond{Alerts: HasAlerts}, Then: then},
	}
}

var (
	docsRule = Rule{Name: "Docs", When: Cond{OnlyIn: []string{"docs/**", "**/README.md", "**/CHANGELOG.md", "**/CONTRIBUTING.md"}, MaxLines: 300}, Then: merges}
	// oldDocsRule is the Docs line as "Only docs" wrote it before #1997.
	oldDocsRule = Rule{Name: "Docs", When: Cond{OnlyIn: []string{"docs/**", "**/*.md"}, MaxLines: 300}, Then: merges}
	smallRule   = Rule{Name: "Small change", When: Cond{MaxLines: 300, MaxFiles: 15}, Then: merges}
)

// outsideRule is the "Outside its task's Paths" line asking then.
func outsideRule(then Outcome) Rule {
	return Rule{Name: "Outside its task's Paths", When: Cond{OutsidePaths: true}, Then: then}
}

// Every row of "From answers to lines".
func TestLines(t *testing.T) {
	for name, c := range map[string]struct {
		a    Answers
		want Policy
	}{
		"nothing": {Answers{MergeNothing, agent, person1, risky},
			Policy{Rules: head(person1), Default: agent}},
		"only docs": {Answers{MergeOnlyDocs, agent, person1, risky},
			Policy{Rules: append(head(person1), outsideRule(agent), docsRule), Default: agent}},
		// The outside line asks what "Anything else" asks: never looser.
		"small changes": {Answers{MergeSmall, people3, agent, risky},
			Policy{Rules: append(head(agent), outsideRule(people3), smallRule), Default: people3}},
		"everything (answer 2 ignored)": {Answers{MergeEverything, people3, person1, risky},
			Policy{Rules: append(head(person1), outsideRule(agent)), Default: merges}},
		"one reviewer agent written as the zero value": {Answers{MergeNothing, Outcome{Kind: ReviewerAgent, Reviewers: 1}, Outcome{Kind: ReviewerAgent, Reviewers: 1}, risky},
			Policy{Rules: head(agent), Default: agent}},
	} {
		got := c.a.Lines()
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s:\n got  %+v\n want %+v", name, got, c.want)
		}
		if err := got.Validate(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// The risky-files list is copied, not shared.
func TestLinesCopiesRiskyFiles(t *testing.T) {
	files := []string{"a/**"}
	p := Answers{MergeNothing, agent, agent, files}.Lines()
	files[0] = "b/**"
	if p.Rules[1].When.Touches[0] != "a/**" {
		t.Error("the lines share the answers' list")
	}
}

func TestReadBackSteps(t *testing.T) {
	type res struct {
		a    Answers
		same []int
		ok   bool
	}
	no := res{}
	mod := func(f func(p *Policy)) Policy {
		p := Policy{Rules: append(head(person1), docsRule), Default: agent}
		f(&p)
		return p
	}
	for name, c := range map[string]struct {
		p    Policy
		want res
	}{
		"only docs": {mod(func(*Policy) {}), res{Answers{MergeOnlyDocs, agent, person1, risky}, nil, true}},
		"names and reviewers ignored": {mod(func(p *Policy) {
			p.Rules[0].Name, p.Rules[1].Name, p.Rules[3].Name = "", "Danger", "x"
			p.Reviewers = []string{"coderabbitai[bot]"}
		}), res{Answers{MergeOnlyDocs, agent, person1, risky}, nil, true}},
		"lists compared as sets": {mod(func(p *Policy) {
			p.Rules[3].When.OnlyIn = []string{"**/*.MD", "docs/**", "docs/**"}
		}), res{Answers{MergeOnlyDocs, agent, person1, risky}, nil, true}},
		"too few lines": {Policy{Rules: head(person1)[:2], Default: agent}, no},
		"tests line not first": {mod(func(p *Policy) {
			p.Rules[0], p.Rules[1] = p.Rules[1], p.Rules[0]
		}), no},
		"tests line with another outcome":    {mod(func(p *Policy) { p.Rules[0].Then = person1 }), no},
		"tests line with another field":      {mod(func(p *Policy) { p.Rules[0].When.OpenedBy = ByAgent }), no},
		"risky line with no files":           {mod(func(p *Policy) { p.Rules[1].When.Touches = nil }), no},
		"risky line with another field":      {mod(func(p *Policy) { p.Rules[1].When.MaxLines = 10 }), no},
		"risky line never":                   {mod(func(p *Policy) { p.Rules[1].Then, p.Rules[2].Then = never, never }), no},
		"risky line merges":                  {mod(func(p *Policy) { p.Rules[1].Then, p.Rules[2].Then = merges, merges }), no},
		"line 3 outcome differs from line 2": {mod(func(p *Policy) { p.Rules[2].Then = people3 }), no},
		"line 3 another condition":           {mod(func(p *Policy) { p.Rules[2].When.Alerts = NoAlerts }), no},
		"line 3 with an extra label":         {mod(func(p *Policy) { p.Rules[2].When.Labels = []string{"security"} }), no},
		"anything else is never":             {mod(func(p *Policy) { p.Default = never }), no},
		"2 reviewer agents don't fit":        {mod(func(p *Policy) { p.Default = Outcome{Kind: ReviewerAgent, Reviewers: 2} }), no},
		"2 reviewer agents on risky files don't fit": {mod(func(p *Policy) {
			p.Rules[1].Then = Outcome{Kind: ReviewerAgent, Reviewers: 2}
			p.Rules[2].Then = p.Rules[1].Then
		}), no},
		"11 people don't fit": {mod(func(p *Policy) { p.Default = Outcome{Kind: People, People: 11} }), no},
		"docs line left after everything changes nothing": {mod(func(p *Policy) { p.Default = merges }),
			res{Answers{MergeEverything, Outcome{}, person1, risky}, []int{3}, true}},
		"small change line": {Policy{Rules: append(head(agent), smallRule), Default: people3},
			res{Answers{MergeSmall, people3, agent, risky}, nil, true}},
		"docs line with an extra label isn't the Docs line": {mod(func(p *Policy) { p.Rules[3].When.Labels = []string{"docs"} }), no},
		"docs line opened by an agent isn't the Docs line":  {mod(func(p *Policy) { p.Rules[3].When.OpenedBy = ByAgent }), no},
		"docs line with a reviewer agent changes nothing": {mod(func(p *Policy) { p.Rules[3].Then = agent }),
			res{Answers{MergeNothing, agent, person1, risky}, []int{3}, true}},
		"rest lines with the same outcome change nothing": {mod(func(p *Policy) {
			p.Rules = append(p.Rules,
				Rule{Name: "Big", When: Cond{Labels: []string{"big"}}, Then: Outcome{Kind: ReviewerAgent, Reviewers: 1}},
				Rule{Name: "Small change", When: smallRule.When, Then: agent})
		}), res{Answers{MergeOnlyDocs, agent, person1, risky}, []int{4, 5}, true}},
		"rest line with a different outcome": {mod(func(p *Policy) {
			p.Rules = append(p.Rules, Rule{Name: "Label", When: Cond{Labels: []string{"x"}}, Then: never})
		}), no},
		"rest line with a different number of people": {Policy{Rules: append(head(agent), Rule{When: Cond{MaxFiles: 2}, Then: person1}), Default: people3}, no},
	} {
		a, same, ok := ReadBack(c.p)
		if ok != c.want.ok || !reflect.DeepEqual(a, c.want.a) || !slices.Equal(same, c.want.same) {
			t.Errorf("%s: got %+v %v %v, want %+v %v %v", name, a, same, ok, c.want.a, c.want.same, c.want.ok)
		}
	}
}

// Every combination of answers comes back as it went in.
func TestReadBackRoundTrip(t *testing.T) {
	outcomes := []Outcome{agent, person1, people3}
	for _, one := range []string{MergeNothing, MergeOnlyDocs, MergeSmall, MergeEverything} {
		for _, three := range outcomes {
			twos := outcomes
			if one == MergeEverything {
				twos = []Outcome{{}} // not asked
			}
			for _, two := range twos {
				a := Answers{one, two, three, risky}
				got, same, ok := ReadBack(a.Lines())
				if !ok || len(same) != 0 || !reflect.DeepEqual(got, a) {
					t.Errorf("%+v read back as %+v %v %v", a, got, same, ok)
				}
			}
		}
	}
}

// "Only people approve", saved (normalized and written as JSON) then read
// back, gives the same answers.
func TestReadBackOnlyPeopleMergeSaved(t *testing.T) {
	a := Answers{MergeNothing, person1, person1, slices.Clone(Sensitive)}
	b, err := json.Marshal(a.Lines().Normalize())
	if err != nil {
		t.Fatal(err)
	}
	var saved Policy
	if err := json.Unmarshal(b, &saved); err != nil {
		t.Fatal(err)
	}
	got, same, ok := ReadBack(saved)
	if !ok || len(same) != 0 || !reflect.DeepEqual(got, a) {
		t.Errorf("read back as %+v %v %v", got, same, ok)
	}
}

// This repository's lines ("Example: this repository") are its own rules:
// line 1 is risky files, not tests.
func TestReadBackThisRepository(t *testing.T) {
	p := Policy{Rules: []Rule{
		{Name: "Risky files", When: Cond{Touches: Sensitive}, Then: agent},
		{Name: "Security alert open", When: Cond{Alerts: HasAlerts}, Then: agent},
		{Name: "Tests not passing", When: Cond{CI: NotPassing}, Then: never},
		docsRule,
		{Name: "Small change", When: Cond{MaxLines: 300, MaxFiles: 15}, Then: agent},
	}, Default: agent}
	if a, same, ok := ReadBack(p); ok {
		t.Errorf("read back as %+v %v", a, same)
	}
}

// Validate: answer 1 is one of the four, answers 2 and 3 are answerable,
// and the risky-files list isn't empty and can be saved.
func TestAnswersValidate(t *testing.T) {
	ok := Answers{MergeOnlyDocs, agent, person1, risky}
	if err := ok.Validate(); err != nil {
		t.Fatalf("valid answers: %v", err)
	}
	if err := (Answers{MergeEverything, Outcome{}, agent, Sensitive}).Validate(); err != nil {
		t.Errorf("answer 2 isn't asked after Everything: %v", err)
	}
	long := strings.Repeat("a", MaxPattern+1)
	tooMany := make([]string, MaxPatterns+1)
	for i := range tooMany {
		tooMany[i] = fmt.Sprintf("p%d/**", i)
	}
	for name, c := range map[string]struct {
		mod  func(*Answers)
		want AnswerProblems
	}{
		"empty list (it would match every pull request)": {func(a *Answers) { a.RiskyFiles = nil },
			AnswerProblems{RiskyFiles: `Add at least one file pattern, or choose "Back to the default list".`}},
		"risky files merged by the agent": {func(a *Answers) { a.Risky = merges },
			AnswerProblems{Risky: `Choose "A reviewer agent" or "People".`}},
		"risky files never merged": {func(a *Answers) { a.Risky = never },
			AnswerProblems{Risky: `Choose "A reviewer agent" or "People".`}},
		"unknown answer 1": {func(a *Answers) { a.AgentsMerge = "tests" },
			AnswerProblems{AgentsMerge: "Choose what agents may merge on their own: Nothing, Only docs, Small changes or Everything."}},
		"empty answer 1": {func(a *Answers) { a.AgentsMerge = "" },
			AnswerProblems{AgentsMerge: "Choose what agents may merge on their own: Nothing, Only docs, Small changes or Everything."}},
		"0 people": {func(a *Answers) { a.Rest = Outcome{Kind: People} },
			AnswerProblems{Rest: "Choose a number from 1 to 10."}},
		"11 people": {func(a *Answers) { a.Risky = Outcome{Kind: People, People: 11} },
			AnswerProblems{Risky: "Choose a number from 1 to 10."}},
		"2 reviewer agents": {func(a *Answers) { a.Rest = Outcome{Kind: ReviewerAgent, Reviewers: 2} },
			AnswerProblems{Rest: `Choose "A reviewer agent" or "People".`}},
		"answer 2 empty": {func(a *Answers) { a.Rest = Outcome{} },
			AnswerProblems{Rest: `Choose "A reviewer agent" or "People".`}},
		"too many patterns": {func(a *Answers) { a.RiskyFiles = tooMany },
			AnswerProblems{RiskyFiles: `Keep to 150 patterns or fewer (this list has 151). Remove some, or choose "Back to the default list".`}},
		"long pattern": {func(a *Answers) { a.RiskyFiles = []string{long} },
			AnswerProblems{RiskyFiles: `A pattern can be at most 200 characters. Shorten the one starting "aaaaaaaaaaaaaaaaaaaa…".`}},
		"hidden characters": {func(a *Answers) { a.RiskyFiles = []string{"auth\u200b/**"} },
			AnswerProblems{RiskyFiles: `Remove the hidden characters from the pattern starting "auth\u200b/**".`}},
		"pattern that can't be read": {func(a *Answers) { a.RiskyFiles = []string{"src/[a-/**"} },
			AnswerProblems{RiskyFiles: `This pattern can't be read: "src/[a-/**". Check its [ ] brackets and \ characters, or remove it.`}},
		"blank pattern": {func(a *Answers) { a.RiskyFiles = []string{"a/**", ""} },
			AnswerProblems{RiskyFiles: "Write a file pattern on each line, or remove the empty one."}},
		"several patterns in one": {func(a *Answers) { a.RiskyFiles = []string{"a/** b/**"} },
			AnswerProblems{RiskyFiles: `Write one file pattern at a time: "a/** b/**" reads as several. Put commas or new lines between them, or list them one by one in the settings file.`}},
		"several at once": {func(a *Answers) { a.Rest, a.RiskyFiles = Outcome{Kind: People}, nil },
			AnswerProblems{Rest: "Choose a number from 1 to 10.", RiskyFiles: `Add at least one file pattern, or choose "Back to the default list".`}},
	} {
		a := ok
		a.RiskyFiles = slices.Clone(risky)
		c.mod(&a)
		err := a.Validate()
		var got *AnswerProblems
		if !errors.As(err, &got) {
			t.Errorf("%s: got %v, want problems", name, err)
			continue
		}
		if *got != c.want {
			t.Errorf("%s:\n got  %+v\n want %+v", name, *got, c.want)
		}
		if got.Error() == "" || got.Count() == 0 {
			t.Errorf("%s: empty error", name)
		}
	}
}

// Every answer that validates makes lines that validate, and the default
// risky-files list is valid.
func TestAnswersValidateMakesValidLines(t *testing.T) {
	for _, m := range []string{MergeNothing, MergeOnlyDocs, MergeSmall, MergeEverything} {
		a := Answers{m, people3, agent, Sensitive}
		if err := a.Validate(); err != nil {
			t.Errorf("%s: %v", m, err)
		}
		if err := a.Lines().Validate(); err != nil {
			t.Errorf("%s lines: %v", m, err)
		}
	}
}

// riskyFilesProblem and Policy.Validate read file patterns with the same
// check (#1672).
func TestReadablePattern(t *testing.T) {
	t.Parallel()
	for g, want := range map[string]bool{
		"migrations/**": true, "*.sql": true, "[a-z]*.go": true, "docs/**/*.md": true, `a\*b`: true,
		"secrets/[x": false, "a/[": false, `a\`: false, `dir/x\`: false, "src/[a-/**": false,
	} {
		if got := readablePattern(g); got != want {
			t.Errorf("readablePattern(%q) = %v, want %v", g, got, want)
		}
		problem := riskyFilesProblem([]string{g})
		if want != (problem == "") {
			t.Errorf("riskyFilesProblem(%q) = %q", g, problem)
		}
		if !want && problem != fmt.Sprintf("This pattern can't be read: %q. Check its [ ] brackets and \\ characters, or remove it.", g) {
			t.Errorf("riskyFilesProblem(%q) = %q", g, problem)
		}
	}
}

// Rules from the three questions write @risky for the list in force, and
// read it back as the list in force; a list of the repository's own is
// written and read back as it is (#204).
func TestAnswersWithRiskyMarker(t *testing.T) {
	t.Parallel()
	a := Answers{MergeOnlyDocs, agent, person1, []string{RiskyMarker}}
	if err := a.Validate(); err != nil {
		t.Fatal(err)
	}
	p := a.Lines()
	if !slices.Equal(p.Rules[1].When.Touches, []string{RiskyMarker}) {
		t.Fatalf("Risky files line touches %v", p.Rules[1].When.Touches)
	}
	got, same, ok := ReadBack(p)
	if !ok || len(same) != 0 || !reflect.DeepEqual(got, a) {
		t.Errorf("read back %+v %v %v", got, same, ok)
	}
	own := Answers{MergeOnlyDocs, agent, person1, []string{"ledger/**"}}
	if got, _, ok := ReadBack(own.Lines()); !ok || !reflect.DeepEqual(got, own) {
		t.Errorf("own list read back %+v %v", got, ok)
	}
	for name, c := range map[string]struct {
		list []string
		want string
	}{
		"marker and patterns": {[]string{RiskyMarker, "ledger/**"}, ""},
		"another marker":      {[]string{"@secret"}, `Patterns can't start with @: remove the @ from "@secret".`},
		"marker in caps":      {[]string{"@RISKY"}, `Patterns can't start with @: remove the @ from "@RISKY".`},
	} {
		if got := riskyFilesProblem(c.list); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

// A copy of the default risky-files list reads as one, with the default
// patterns it lacks; a short hand-written list, a list with the marker and
// a full copy don't.
func TestRiskyCopy(t *testing.T) {
	t.Parallel()

	old := slices.Clone(Sensitive[:len(Sensitive)-3])
	missing, ok := RiskyCopy(append(old, "deploy/**"))
	if !ok || !slices.Equal(missing, Sensitive[len(Sensitive)-3:]) {
		t.Errorf("old copy: %v %v", missing, ok)
	}
	// Patterns removed by hand look the same: noted, never changed here.
	trimmed := slices.Clone(Sensitive[1:])
	if missing, ok := RiskyCopy(trimmed); !ok || !slices.Equal(missing, Sensitive[:1]) {
		t.Errorf("trimmed copy: %v %v", missing, ok)
	}
	upper := make([]string, len(old))
	for i, g := range old {
		upper[i] = strings.ToUpper(g)
	}
	if missing, ok := RiskyCopy(upper); !ok || len(missing) != 3 {
		t.Errorf("copy in other case: %v %v", missing, ok)
	}
	for name, list := range map[string][]string{
		"hand-written": {"**/migrations/**", "deploy/**", "internal/auth/**"},
		"few defaults": Sensitive[:minCopied-1],
		"marker":       append([]string{RiskyMarker}, old...),
		"full copy":    slices.Clone(Sensitive),
		"empty":        nil,
	} {
		if missing, ok := RiskyCopy(list); ok || missing != nil {
			t.Errorf("%s: read as a copy lacking %v", name, missing)
		}
	}
}

// Switching a list to follow the risky-files list keeps every pattern it
// had (so it only gets stricter, whatever list is in force), and the line
// then sees patterns the list gains later.
func TestFollowRisky(t *testing.T) {
	t.Parallel()

	old := append(slices.Clone(Sensitive[:30]), "deploy/**", "DEPLOY/**")
	got := FollowRisky(old)
	if got[0] != RiskyMarker || len(lacking(got, old)) != 0 || len(got) != 32 {
		t.Fatalf("FollowRisky = %v", got)
	}
	if again := FollowRisky(got); !slices.Equal(again, got) {
		t.Errorf("with the marker already: %v", again)
	}
	p := Policy{Rules: []Rule{{When: Cond{Touches: got}, Then: Outcome{Kind: Never}}}, Default: Outcome{Kind: AgentMerges}}
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	// A pattern added to the list in force after the line was saved.
	later := append(slices.Clone(Sensitive), "**/newly-risky/**")
	f := Facts{Files: []string{"app/newly-risky/x.go"}, CI: Passing, RiskyFiles: later}
	if d := p.Decide(f); d.Rule != 1 {
		t.Errorf("a pattern added later isn't followed: %+v", d)
	}
	// The copy itself never sees it.
	p.Rules[0].When.Touches = old
	if d := p.Decide(f); d.Rule == 1 {
		t.Errorf("the copy followed the list: %+v", d)
	}
}
