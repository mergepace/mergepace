package mergerule

import (
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"
)

var (
	testsRule  = Rule{Name: "Tests not passing", When: Cond{CI: NotPassing}, Then: never}
	riskyRule  = func(then Outcome) Rule { return Rule{Name: "Risky files", When: Cond{Touches: risky}, Then: then} }
	alertsRule = func(then Outcome) Rule {
		return Rule{Name: "Security alert open", When: Cond{Alerts: HasAlerts}, Then: then}
	}
	smallAgent = Rule{Name: "Small change", When: Cond{MaxLines: 300, MaxFiles: 15}, Then: agent}
	// markerList is "Which files?" as the risky-files list in force.
	markerList = []string{RiskyMarker}
)

// thisRepository is the design's "Example: this repository": risky files and
// security alerts first, then tests, docs and a "Small change" line that
// changes nothing.
func thisRepository() Policy {
	return Policy{Rules: []Rule{riskyRule(agent), alertsRule(agent), testsRule, docsRule, smallAgent}, Default: agent}
}

func texts(cs []Change) []string {
	var out []string
	for _, c := range cs {
		out = append(out, c.Text)
	}
	return out
}

func kinds(cs []Change) []string {
	var out []string
	for _, c := range cs {
		out = append(out, c.Kind)
	}
	return out
}

func sameTexts(t *testing.T, name string, got []Change, want []string) {
	t.Helper()
	if g := texts(got); !slices.Equal(g, want) {
		t.Errorf("%s:\n got  %q\n want %q", name, g, want)
	}
}

// The three bullets of "Start again".
func TestStartAgain(t *testing.T) {
	two := Outcome{Kind: People, People: 2}
	for name, c := range map[string]struct {
		p    Policy
		want Answers
	}{
		"this repository": {thisRepository(), Answers{MergeOnlyDocs, agent, agent, risky}},
		"everything (answer 2 is 1 person)": {Policy{Rules: []Rule{riskyRule(two), smallAgent}, Default: merges},
			Answers{MergeEverything, person1, two, risky}},
		"small changes wins over docs, wherever the lines are": {Policy{Rules: []Rule{docsRule, testsRule, smallRule}, Default: people3},
			Answers{MergeSmall, people3, person1, markerList}},
		"a Small change line that doesn't merge isn't answer 1": {Policy{Rules: []Rule{smallAgent}, Default: agent},
			Answers{MergeNothing, agent, person1, markerList}},
		"nothing fits: 1 person and the default list": {Policy{Rules: []Rule{{Name: "x", When: Cond{Labels: []string{"a"}}, Then: merges}}, Default: never},
			Answers{MergeNothing, person1, person1, markerList}},
		"first risky line can't be an answer: the default list": {Policy{Rules: []Rule{riskyRule(never), {Name: "later", When: Cond{Touches: []string{"x/**"}}, Then: agent}}, Default: agent},
			Answers{MergeNothing, agent, person1, markerList}},
		"a risky line with another condition doesn't count": {Policy{Rules: []Rule{{When: Cond{Touches: risky, MaxLines: 10}, Then: agent}}, Default: agent},
			Answers{MergeNothing, agent, person1, markerList}},
		"more than 1 reviewer agent can't be an answer": {Policy{Rules: []Rule{riskyRule(Outcome{Kind: ReviewerAgent, Reviewers: 2})}, Default: Outcome{Kind: ReviewerAgent, Reviewers: 2}},
			Answers{MergeNothing, person1, person1, markerList}},
		"1 reviewer agent written out": {Policy{Rules: []Rule{riskyRule(Outcome{Kind: ReviewerAgent, Reviewers: 1})}, Default: Outcome{Kind: ReviewerAgent, Reviewers: 1}},
			Answers{MergeNothing, agent, agent, risky}},
	} {
		got := StartAgain(c.p)
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s:\n got  %+v\n want %+v", name, got, c.want)
		}
		if err := got.Validate(); err != nil {
			t.Errorf("%s: filled-in answers don't validate: %v", name, err)
		}
	}
}

// The filled-in risky-files list is a copy.
func TestStartAgainCopiesTheList(t *testing.T) {
	p := thisRepository()
	a := StartAgain(p)
	a.RiskyFiles[0] = "changed"
	if p.Rules[0].When.Touches[0] == "changed" {
		t.Error("StartAgain shares the saved list")
	}
	d := StartAgain(Policy{Default: agent})
	d.RiskyFiles[0] = "changed"
	if Sensitive[0] == "changed" {
		t.Error("StartAgain shares the default list")
	}
}

// The design's "Example: this repository" and the mockup's start_again state.
func TestChangesThisRepository(t *testing.T) {
	saved := thisRepository()
	a := StartAgain(saved)
	got := Changes(saved, a)
	sameTexts(t, "this repository", got, []string{
		`Filled in from your lines: "Only docs", "A reviewer agent", "A reviewer agent".`,
		"Nothing gets looser.",
		`Removed: line 5 "Small change" (at most 300 lines and 15 files: a reviewer agent approves first). It changed nothing: "Everything else" gives the same.`,
		`Moved: "Tests not passing" goes to the top, so failing tests block every pull request.`,
		// Saving the answers again adds the line (#1026): stricter only.
		`Added: "Outside its task's Paths" (changes files outside its task's Paths: a reviewer agent approves first).`,
	})
	if k := kinds(got); !slices.Equal(k, []string{ChangeFilled, ChangeNothingLooser, ChangeRemoved, ChangeMoved, ChangeAdded}) {
		t.Errorf("kinds: %q", k)
	}
	// After Save, the lines are the table's 5.
	if n := len(a.Lines().Rules); n != 5 {
		t.Errorf("%d lines after Save, want 5", n)
	}
}

// The mockup's start_again_looser state: removing a "do-not-merge" line
// while answer 1 is "Only docs" is named looser.
func TestChangesRemovedNobodyMergesIsLooser(t *testing.T) {
	dnm := Rule{Name: "Do not merge", When: Cond{Labels: []string{"do-not-merge"}}, Then: never}
	saved := Policy{Rules: []Rule{testsRule, riskyRule(agent), alertsRule(agent), dnm, docsRule}, Default: agent}
	got := Changes(saved, StartAgain(saved))
	sameTexts(t, "do-not-merge", got, []string{
		`Filled in from your lines: "Only docs", "A reviewer agent", "A reviewer agent".`,
		`Looser: line 4 "Do not merge" (has the label do-not-merge: nobody merges it) goes; those pull requests can now get: the agent merges it.`,
		`Looser: "Outside its task's Paths" was nobody merges it, now a reviewer agent.`,
	})
	if k := kinds(got); !slices.Equal(k, []string{ChangeFilled, ChangeLooser, ChangeLooser}) {
		t.Errorf("kinds: %q", k)
	}
}

// The mockup's older_set: the old "Agents merge small, safe changes", the
// low_risk preset as it was saved before 2026-10-31 (the frozen copy, since
// Preset("low_risk") moves the tests line first as of #137).
func TestChangesOlderSet(t *testing.T) {
	two := Outcome{Kind: People, People: 2}
	saved, ok := olderSet("low_risk", oldSensitive)
	if !ok {
		t.Fatal("no low_risk preset")
	}
	a := StartAgain(saved)
	if !reflect.DeepEqual(a, Answers{MergeNothing, person1, two, oldSensitive}) {
		t.Fatalf("answers: %+v", a)
	}
	sameTexts(t, "older set", Changes(saved, a), []string{
		`Filled in from your lines: "Nothing", "1 person", "2 people".`,
		"Nothing gets looser.",
		`Removed: line 4 "Small docs or tests" (only changes docs/**, **/*.md, **/*_test.*, **/test/** or **/tests/**, at most 300 lines: the agent merges it). Those pull requests are decided by the questions instead.`,
		`Removed: line 5 "Small change" (at most 300 lines and 15 files: a reviewer agent approves first). Those pull requests are decided by the questions instead.`,
		`Moved: "Tests not passing" goes to the top, so failing tests block every pull request.`,
		`Stricter: "Security alert open" was 1 person, now 2 people (the same as risky files).`,
	})
	// The low_risk name resolved today already has the tests line first.
	now := mustPreset("low_risk")
	if a := StartAgain(now); !reflect.DeepEqual(a, Answers{MergeNothing, person1, two, markerList}) {
		t.Fatalf("answers today: %+v", a)
	}
	sameTexts(t, "older set today", Changes(now, StartAgain(now)), []string{
		`Filled in from your lines: "Nothing", "1 person", "2 people".`,
		"Nothing gets looser.",
		`Removed: line 4 "Small docs or tests" (only changes docs/**, **/*.md, **/*_test.*, **/test/** or **/tests/**, at most 300 lines: the agent merges it). Those pull requests are decided by the questions instead.`,
		`Removed: line 5 "Small change" (at most 300 lines and 15 files: a reviewer agent approves first). Those pull requests are decided by the questions instead.`,
		`Stricter: "Security alert open" was 1 person, now 2 people (the same as risky files).`,
	})
}

// "Looser" for changed outcomes comes first, strictest first, and is never
// repeated under "Removed"; "Nothing gets looser." appears only without it.
func TestChangesLooserOrder(t *testing.T) {
	saved := Policy{Rules: []Rule{
		riskyRule(people3), // 3 people -> a reviewer agent
		{Name: "Frozen", When: Cond{Labels: []string{"frozen", "hold"}}, Then: never},        // removed, nobody -> agent merges
		{Name: "Bot", When: Cond{OpenedBy: ByAgent}, Then: Outcome{Kind: People, People: 2}}, // removed, 2 people -> agent merges
		testsRule,
	}, Default: never} // nobody merges it -> 1 person
	a := Answers{MergeOnlyDocs, person1, agent, risky}
	got := Changes(saved, a)
	sameTexts(t, "looser order", got, []string{
		`Filled in from your lines: "Only docs", "1 person", "A reviewer agent".`,
		`Looser: "Everything else" was nobody merges it, now 1 person.`,
		`Looser: line 2 "Frozen" (has one of the labels frozen or hold: nobody merges it) goes; those pull requests can now get: the agent merges it.`,
		`Looser: "Security alert open" was nobody merges it, now a reviewer agent.`,
		`Looser: "Outside its task's Paths" was nobody merges it, now 1 person.`,
		`Looser: "Docs" was nobody merges it, now the agent merges it.`,
		`Looser: "Risky files" was 3 people, now a reviewer agent.`,
		`Looser: line 3 "Bot" (opened by an agent: 2 people approve) goes; those pull requests can now get: the agent merges it.`,
		`Moved: "Tests not passing" goes to the top, so failing tests block every pull request.`,
	})
	for _, c := range got {
		if c.Kind == ChangeNothingLooser {
			t.Error(`"Nothing gets looser." alongside a "Looser" line`)
		}
		if c.Kind == ChangeRemoved || c.Kind == ChangeAdded {
			t.Errorf("a looser line is repeated as removed or added: %s", c.Text)
		}
	}
}

// A line at the end that gives the same as "Everything else" changed nothing,
// so it isn't looser even when the new lines could give less.
func TestChangesLineThatChangedNothingIsNotLooser(t *testing.T) {
	saved := Policy{Rules: []Rule{testsRule, riskyRule(agent), alertsRule(agent), docsRule,
		{Name: "Hold", When: Cond{Labels: []string{"hold"}}, Then: agent}}, Default: agent}
	sameTexts(t, "changed nothing", Changes(saved, StartAgain(saved)), []string{
		`Filled in from your lines: "Only docs", "A reviewer agent", "A reviewer agent".`,
		"Nothing gets looser.",
		`Removed: line 5 "Hold" (has the label hold: a reviewer agent approves first). It changed nothing: "Everything else" gives the same.`,
		`Added: "Outside its task's Paths" (changes files outside its task's Paths: a reviewer agent approves first).`,
	})
}

// A removed line whose pull requests can only reach stricter or equal
// outcomes isn't looser, because every looser new line contradicts it.
func TestChangesContradictedLineIsNotLooser(t *testing.T) {
	two := Outcome{Kind: People, People: 2}
	saved := Policy{Rules: []Rule{
		testsRule, riskyRule(two), alertsRule(two),
		{Name: "Green", When: Cond{CI: Passing, Alerts: NoAlerts, OpenedBy: ByPerson}, Then: two},
	}, Default: person1}
	nw := Policy{Rules: []Rule{
		testsRule, riskyRule(two), alertsRule(two),
		{Name: "Failing", When: Cond{CI: NotPassing}, Then: merges},
		{Name: "Alerts", When: Cond{Alerts: HasAlerts}, Then: merges},
		{Name: "Agents", When: Cond{OpenedBy: ByAgent}, Then: merges},
	}, Default: two}
	saved.Default = merges // so the added lines aren't looser either
	sameTexts(t, "contradicted", changes(saved, nw, "filled"), []string{
		"filled",
		"Nothing gets looser.",
		`Removed: line 4 "Green" (has tests passing, has no security alert open, opened by a person: 2 people approve). Those pull requests are decided by the questions instead.`,
		`Added: "Failing" (has tests not passing: the agent merges it).`,
		`Added: "Alerts" (has a security alert open: the agent merges it).`,
		`Added: "Agents" (opened by an agent: the agent merges it).`,
		`Stricter: "Everything else" was the agent merges it, now 2 people.`,
	})
	// Without one contradiction (no OpenedBy), "Agents" can be reached: looser.
	saved.Rules[3].When.OpenedBy = ""
	got := changes(saved, nw, "filled")
	if got[1].Kind != ChangeLooser || !strings.HasSuffix(got[1].Text, "can now get: the agent merges it.") {
		t.Errorf("reachable looser line not named: %q", texts(got))
	}
}

func TestContradicts(t *testing.T) {
	for _, c := range []struct {
		a, b Cond
		want bool
	}{
		{Cond{CI: Passing}, Cond{CI: NotPassing}, true},
		{Cond{Alerts: HasAlerts}, Cond{Alerts: NoAlerts}, true},
		{Cond{OpenedBy: ByAgent}, Cond{OpenedBy: ByPerson}, true},
		{Cond{CI: Passing}, Cond{CI: Passing}, false},
		{Cond{CI: Passing}, Cond{}, false},
		{Cond{MaxLines: 10}, Cond{OnlyIn: []string{"docs/**"}}, false}, // leans towards looser
		{Cond{Labels: []string{"a"}}, Cond{Touches: []string{"b"}}, false},
		// Values Match doesn't know hold for every pull request: no contradiction.
		{Cond{CI: "odd"}, Cond{CI: Passing}, false},
		{Cond{Alerts: "odd"}, Cond{Alerts: HasAlerts}, false},
		{Cond{OpenedBy: "odd"}, Cond{OpenedBy: ByPerson}, false},
		{Cond{CI: "odd"}, Cond{CI: "other"}, false},
	} {
		if got := contradicts(c.a, c.b); got != c.want || contradicts(c.b, c.a) != c.want {
			t.Errorf("contradicts(%+v, %+v) = %v, want %v", c.a, c.b, got, c.want)
		}
	}
}

// "Stricter" for changed outcomes, after "Removed", "Moved" and "Added".
func TestChangesStricter(t *testing.T) {
	saved := Policy{Rules: []Rule{testsRule, riskyRule(agent), alertsRule(agent)}, Default: merges}
	a := Answers{MergeNothing, people3, Outcome{Kind: People, People: 2}, risky}
	sameTexts(t, "stricter", Changes(saved, a), []string{
		`Filled in from your lines: "Nothing", "3 people", "2 people".`,
		"Nothing gets looser.",
		`Stricter: "Risky files" was a reviewer agent, now 2 people.`,
		`Stricter: "Security alert open" was a reviewer agent, now 2 people (the same as risky files).`,
		`Stricter: "Everything else" was the agent merges it, now 3 people.`,
	})
	// "Everything" leaves question 2 out of the filled-in line.
	sameTexts(t, "everything", Changes(saved, Answers{MergeEverything, person1, agent, risky}), []string{
		`Filled in from your lines: "Everything", "A reviewer agent".`,
		"Nothing gets looser.",
		`Added: "Outside its task's Paths" (changes files outside its task's Paths: a reviewer agent approves first).`,
	})
}

// Nothing changes: "Nothing gets looser." and nothing else.
func TestChangesNone(t *testing.T) {
	saved := Answers{MergeSmall, agent, person1, risky}.Lines()
	got := Changes(saved, StartAgain(saved))
	sameTexts(t, "none", got, []string{
		`Filled in from your lines: "Small changes", "A reviewer agent", "1 person".`,
		"Nothing gets looser.",
	})
}

// No tests line: it's added at the top.
func TestChangesTestsAdded(t *testing.T) {
	saved := Policy{Rules: []Rule{riskyRule(agent), alertsRule(agent)}, Default: agent}
	got := Changes(saved, StartAgain(saved))
	sameTexts(t, "tests added", got, []string{
		`Filled in from your lines: "Nothing", "A reviewer agent", "A reviewer agent".`,
		"Nothing gets looser.",
		`Added: "Tests not passing" goes at the top, so failing tests block every pull request.`,
	})
}

// Risky-files list changes: back to the default list, or the patterns added
// and removed (the first 5, then "and N more"), compared as sets.
func TestChangesRiskyFiles(t *testing.T) {
	saved := Policy{Rules: []Rule{testsRule, riskyRule(never), alertsRule(agent)}, Default: agent}
	// The first risky line can't be an answer: 1 person and the default list.
	got := Changes(saved, StartAgain(saved))
	sameTexts(t, "back to default", got, []string{
		`Filled in from your lines: "Nothing", "A reviewer agent", "1 person".`,
		`Looser: "Risky files" was nobody merges it, now 1 person.`,
		`Stricter: "Security alert open" was a reviewer agent, now 1 person (the same as risky files).`,
		"Which files? goes back to the default list.",
	})

	var more []string
	for i := 1; i <= 8; i++ {
		more = append(more, fmt.Sprintf("new%d/**", i))
	}
	saved.Rules[1].Then = agent
	a := Answers{MergeNothing, agent, agent, append([]string{".GITHUB/**"}, more...)} // case doesn't matter
	got = Changes(saved, a)
	sameTexts(t, "more than 5", got, []string{
		`Filled in from your lines: "Nothing", "A reviewer agent", "A reviewer agent".`,
		"Nothing gets looser.",
		"Which files? Added: new1/**, new2/**, new3/**, new4/**, new5/** and 3 more. Removed: **/auth/**.",
	})
	if k := got[len(got)-1].Kind; k != ChangeRiskyFiles {
		t.Errorf("kind %q", k)
	}
	// The same list in another order and case: no change.
	a.RiskyFiles = []string{".github/**", "**/AUTH/**"}
	if got := Changes(saved, a); len(got) != 2 {
		t.Errorf("same list reported as changed: %q", texts(got))
	}
}

// A removed line is "looser" only against the loosest outcome its pull
// requests can still reach, and a line that changed nothing is never looser.
func TestChangesRemovedNotLooser(t *testing.T) {
	saved := Policy{Rules: []Rule{
		testsRule, riskyRule(agent), alertsRule(agent),
		{Name: "Big", When: Cond{MaxFiles: 50}, Then: merges}, // looser than what's left
	}, Default: person1}
	got := Changes(saved, StartAgain(saved))
	sameTexts(t, "removed not looser", got, []string{
		`Filled in from your lines: "Nothing", "1 person", "A reviewer agent".`,
		"Nothing gets looser.",
		`Removed: line 4 "Big" (at most 50 files: the agent merges it). Those pull requests are decided by the questions instead.`,
	})
	// Unnamed lines are named by their number only.
	saved.Rules[3].Name = ""
	if got := Changes(saved, StartAgain(saved)); got[2].Text != `Removed: line 4 (at most 50 files: the agent merges it). Those pull requests are decided by the questions instead.` {
		t.Errorf("unnamed: %q", got[2].Text)
	}
}

func TestStrictness(t *testing.T) {
	order := []Outcome{
		{Kind: Never}, {Kind: "unknown"}, {Kind: People, People: 3}, {Kind: People, People: 1},
		{Kind: ReviewerAgent, Reviewers: 2}, {Kind: ReviewerAgent}, {Kind: AgentMerges},
	}
	for i := 1; i < len(order); i++ {
		if strictness(order[i-1]) < strictness(order[i]) {
			t.Errorf("%+v is looser than %+v", order[i-1], order[i])
		}
	}
	if strictness(Outcome{Kind: ReviewerAgent, Reviewers: 1}) != strictness(Outcome{Kind: ReviewerAgent}) {
		t.Error("1 reviewer agent written out differs from the zero value")
	}
}

func TestImplies(t *testing.T) {
	for _, c := range []struct {
		a, b Cond
		want bool
	}{
		{Cond{CI: NotPassing}, Cond{CI: NotPassing}, true},
		{Cond{CI: NotPassing, Labels: []string{"x"}}, Cond{CI: NotPassing}, true},
		{Cond{Touches: []string{"A/**"}}, Cond{Touches: []string{"a/**", "b/**"}}, true},
		{Cond{Touches: []string{"a/**", "c/**"}}, Cond{Touches: []string{"a/**", "b/**"}}, false},
		{Cond{OnlyIn: []string{"docs/**"}, MaxLines: 100}, Cond{OnlyIn: []string{"docs/**", "**/*.md"}, MaxLines: 300}, true},
		{Cond{MaxLines: 400}, Cond{MaxLines: 300}, false},
		{Cond{}, Cond{MaxFiles: 10}, false},
		{Cond{Labels: []string{"hold"}}, Cond{Labels: []string{"hold", "frozen"}}, true},
		{Cond{}, Cond{Labels: []string{"hold"}}, false},
		{Cond{Alerts: HasAlerts}, Cond{CI: NotPassing}, false},
		{Cond{OpenedBy: ByAgent}, Cond{}, true},
	} {
		if got := implies(c.a, c.b); got != c.want {
			t.Errorf("implies(%+v, %+v) = %v, want %v", c.a, c.b, got, c.want)
		}
	}
}

// Review on a0d5634, finding 1: a new risky-files or security-alert line
// with no saved line to pair with is looser when the pull requests it takes
// could get something stricter before.
func TestChangesAddedLineLooser(t *testing.T) {
	two := Outcome{Kind: People, People: 2}
	// No saved security-alert line: alert pull requests got 2 people.
	saved := Policy{Rules: []Rule{testsRule, {Name: "Sensitive", When: Cond{Touches: Sensitive}, Then: agent}}, Default: two}
	got := Changes(saved, StartAgain(saved))
	sameTexts(t, "missing alert line", got, []string{
		`Filled in from your lines: "Nothing", "2 people", "A reviewer agent".`,
		`Looser: "Security alert open" was 2 people, now a reviewer agent.`,
	})
	// No saved risky-files or security-alert line.
	saved = Policy{Rules: []Rule{testsRule}, Default: two}
	got = Changes(saved, StartAgain(saved))
	sameTexts(t, "missing risky line", got, []string{
		`Filled in from your lines: "Nothing", "2 people", "1 person".`,
		`Looser: "Risky files" was 2 people, now 1 person.`,
		`Looser: "Security alert open" was 2 people, now 1 person.`,
	})
	// The same lines with stricter answers: just added.
	// (The line names the first 5 risky-files patterns and counts the rest, so
	// the count follows the list as it grows: 37 in #137, 123 since #1871.)
	got = Changes(saved, Answers{MergeNothing, two, Outcome{Kind: People, People: 3}, Sensitive})
	sameTexts(t, "added, stricter", got, []string{
		`Filled in from your lines: "Nothing", "2 people", "3 people".`,
		"Nothing gets looser.",
		fmt.Sprintf(`Added: "Risky files" (changes **/migrations/**, **/auth/**, **/payments/**, **/billing/**, **/security/** or %d more: 3 people approve).`, len(Sensitive)-5),
		`Added: "Security alert open" (has a security alert open: 3 people approve).`,
	})
}

// Review on a0d5634, finding 3: any answers are safe, not only the filled-in
// ones. A Docs line that merges, added to lines that needed a reviewer
// agent, is looser.
func TestChangesAnyAnswers(t *testing.T) {
	saved := Answers{MergeNothing, agent, person1, risky}.Lines()
	got := Changes(saved, Answers{MergeOnlyDocs, agent, person1, risky})
	sameTexts(t, "docs added", got, []string{
		`Filled in from your lines: "Only docs", "A reviewer agent", "1 person".`,
		`Looser: "Docs" was a reviewer agent, now the agent merges it.`,
		`Added: "Outside its task's Paths" (changes files outside its task's Paths: a reviewer agent approves first).`,
	})
	// A smaller risky-files list under other answers is looser too.
	got = Changes(saved, Answers{MergeNothing, agent, person1, []string{".github/**"}})
	sameTexts(t, "smaller list", got, []string{
		`Filled in from your lines: "Nothing", "A reviewer agent", "1 person".`,
		`Looser: "Risky files" no longer lists **/auth/** (1 person approves); those pull requests can now get: a reviewer agent approves first.`,
		"Which files? Removed: **/auth/**.",
	})
}

// Review on a0d5634, finding 2: patterns that leave the risky-files list
// (here when it goes back to the default list) are checked.
func TestChangesRiskyPatternsGone(t *testing.T) {
	two := Outcome{Kind: ReviewerAgent, Reviewers: 2}
	saved := Policy{Rules: []Rule{testsRule, {Name: "Vendor", When: Cond{Touches: []string{"vendor/**"}}, Then: two}}, Default: agent}
	got := Changes(saved, StartAgain(saved))
	sameTexts(t, "vendor", got, []string{
		`Filled in from your lines: "Nothing", "A reviewer agent", "1 person".`,
		// 2 reviewer agents → 1 person: one person's approval merges it now
		// and didn't before, so looser (#283), in both places.
		`Looser: "Risky files" was 2 reviewer agents, now 1 person.`,
		`Looser: "Risky files" no longer lists vendor/** (2 reviewer agents approve first); those pull requests can now get: a reviewer agent approves first.`,
		`Looser: "Security alert open" was 2 reviewer agents, now 1 person.`,
		"Which files? goes back to the default list.",
	})
}

// Patterns that join the risky-files list take pull requests that the other
// saved lines decided.
func TestChangesRiskyPatternsAdded(t *testing.T) {
	two := Outcome{Kind: People, People: 2}
	saved := Policy{Rules: []Rule{testsRule, {Name: "Risky", When: Cond{Touches: []string{"x/**"}}, Then: person1}}, Default: two}
	got := Changes(saved, Answers{MergeNothing, two, person1, []string{"x/**", "y/**"}})
	sameTexts(t, "added patterns", got, []string{
		`Filled in from your lines: "Nothing", "2 people", "1 person".`,
		`Looser: "Risky files" now also lists y/**; for those pull requests it was 2 people, now 1 person.`,
		`Looser: "Security alert open" was 2 people, now 1 person.`,
		"Which files? Added: y/**.",
	})
	// Not looser when the added patterns already needed as much.
	saved.Default = person1
	got = Changes(saved, Answers{MergeNothing, person1, person1, []string{"x/**", "y/**"}})
	if got[1].Kind != ChangeNothingLooser {
		t.Errorf("not looser, got %q", texts(got))
	}
}

// Review on a0d5634, finding 6: removing lines that changed nothing never
// hides a looser "Everything else".
func TestChangesChangedNothingAndLooserDefault(t *testing.T) {
	saved := Policy{Rules: []Rule{testsRule, riskyRule(agent), alertsRule(agent),
		{Name: "Hold", When: Cond{Labels: []string{"hold"}}, Then: never}}, Default: never}
	got := Changes(saved, StartAgain(saved))
	sameTexts(t, "changed nothing, looser default", got, []string{
		`Filled in from your lines: "Nothing", "1 person", "A reviewer agent".`,
		`Looser: "Everything else" was nobody merges it, now 1 person.`,
		`Removed: line 4 "Hold" (has the label hold: nobody merges it). It changed nothing: "Everything else" gives the same.`,
	})
}

// Answers that fail Validate (the mockup's invalid state: "People, 0" and an
// empty risky-files list) get no changes at all, never "Nothing gets
// looser.", even though they would loosen merging (review on 0d6fa83).
func TestChangesInvalidAnswersSayNothing(t *testing.T) {
	saved := Policy{Rules: []Rule{
		testsRule,
		{Name: "Risky files", When: Cond{Touches: []string{"**/auth/**"}}, Then: agent},
		alertsRule(agent),
	}, Default: people3}
	for name, a := range map[string]Answers{
		// A 0-people risky line merges an auth pull request at 0 approvals.
		"people 0": {MergeNothing, people3, Outcome{Kind: People, People: 0}, []string{"**/auth/**"}},
		// An empty list makes the risky line match every pull request:
		// src/x.go goes from 3 people to a reviewer agent.
		"empty risky files": {MergeNothing, people3, agent, nil},
	} {
		if a.Validate() == nil {
			t.Fatalf("%s: answers pass Validate", name)
		}
		if got := Changes(saved, a); got != nil {
			t.Errorf("%s: got %q, want nothing", name, texts(got))
		}
	}
}

// #1931: "People, 0" (only Validate refuses it) reads as 1 person
// everywhere: strictness ranks it with 1 person, so a saved 0-people line
// going to the agent merging it is reported looser, and its texts say
// "1 person".
func TestChangesPeopleZeroIsOnePerson(t *testing.T) {
	t.Parallel()
	zero := Outcome{Kind: People, People: 0}
	if s, p := strictness(zero), strictness(person1); s != p {
		t.Errorf("People 0 ranks %d, 1 person %d", s, p)
	}
	if looserThan(zero, agent) || !stricterThan(zero, agent) {
		t.Errorf("People 0 should be stricter than a reviewer agent, as 1 person is")
	}
	if !looserThan(zero, Outcome{Kind: ReviewerAgent, Reviewers: 2}) {
		t.Errorf("People 0 should be looser than 2 reviewer agents, as 1 person is")
	}
	for name, got := range map[string]string{
		"answerText":   answerText(zero),
		"outcomeNoun":  outcomeNoun(zero),
		"outcomeShort": outcomeShort(zero),
	} {
		if !strings.Contains(got, "1 person") {
			t.Errorf("%s: %q, want 1 person", name, got)
		}
	}
	saved := Policy{Rules: []Rule{
		testsRule,
		{Name: "Risky files", When: Cond{Touches: []string{"**/auth/**"}}, Then: zero},
		alertsRule(zero),
	}, Default: people3}
	a := Answers{MergeNothing, people3, merges, []string{"**/auth/**"}}
	got := changes(saved, a.Lines(), "filled")
	if slices.Contains(kinds(got), ChangeNothingLooser) || !slices.Contains(kinds(got), ChangeLooser) {
		t.Errorf("0-people risky line to the agent merging it: %q", texts(got))
	}
	for _, c := range texts(got) {
		if strings.Contains(c, "0 people") {
			t.Errorf("reads as 0 people: %q", c)
		}
	}
}

// Review on 470e859, finding 1: a saved list the questions can't save (a
// pattern path.Match can't read) isn't carried over, so the filled-in answers
// pass Validate and the do-not-merge line going is reported as looser.
func TestStartAgainUnreadableList(t *testing.T) {
	two := Outcome{Kind: People, People: 2}
	saved := Policy{Rules: []Rule{
		testsRule,
		{Name: "Source", When: Cond{Touches: []string{"src/[a-/**"}}, Then: two},
		{Name: "Hold", When: Cond{Labels: []string{"do-not-merge"}}, Then: never},
	}, Default: merges}
	// Saved before such patterns were refused (#1672): kept as saved.
	if err := saved.ValidateSaved(); err != nil {
		t.Fatalf("saved lines don't validate: %v", err)
	}
	a := StartAgain(saved)
	if want := (Answers{MergeEverything, person1, two, markerList}); !reflect.DeepEqual(a, want) {
		t.Errorf("got %+v, want %+v", a, want)
	}
	if err := a.Validate(); err != nil {
		t.Fatalf("filled-in answers don't validate: %v", err)
	}
	got := Changes(saved, a)
	if !slices.Contains(texts(got), `Looser: line 3 "Hold" (has the label do-not-merge: nobody merges it) goes; those pull requests can now get: the agent merges it.`) {
		t.Errorf("do-not-merge line going isn't looser: %q", texts(got))
	}
	if !slices.Contains(texts(got), "Which files? goes back to the default list.") {
		t.Errorf("list change missing: %q", texts(got))
	}
}

// StartAgain's answers pass Validate for every saved lines that pass
// Policy.ValidateSaved, and for lines built by hand that wouldn't.
func TestStartAgainAlwaysValid(t *testing.T) {
	ps := map[string]Policy{"this repository": thisRepository()}
	for _, n := range PresetNames {
		p, ok := Preset(n)
		if !ok {
			t.Fatalf("no preset %q", n)
		}
		ps[n] = p
	}
	// Saved before such patterns were refused (#1672): ValidateSaved keeps it.
	ps["unreadable pattern"] = Policy{Rules: []Rule{{Name: "x", When: Cond{Touches: []string{`a/\`}}, Then: agent}}, Default: agent}
	for name, p := range ps {
		if err := p.ValidateSaved(); err != nil {
			t.Errorf("%s: saved lines don't validate: %v", name, err)
			continue
		}
		if err := StartAgain(p).Validate(); err != nil {
			t.Errorf("%s: filled-in answers don't validate: %v", name, err)
		}
	}
	// By hand: more patterns than the questions keep, and a tab in a pattern.
	long := make([]string, MaxPatterns+1)
	for i := range long {
		long[i] = fmt.Sprintf("dir%d/**", i)
	}
	for name, list := range map[string][]string{"too many": long, "tab": {"a\tb/**"}} {
		p := Policy{Rules: []Rule{{Name: "x", When: Cond{Touches: list}, Then: agent}}, Default: agent}
		a := StartAgain(p)
		if err := a.Validate(); err != nil {
			t.Errorf("%s: filled-in answers don't validate: %v", name, err)
		}
		if !slices.Equal(a.RiskyFiles, markerList) {
			t.Errorf("%s: list carried over: %q", name, firstFew(a.RiskyFiles))
		}
	}
}

// Review on 470e859, finding 2: a line's name with a quote or backslash is
// shown as written, not with Go escapes.
func TestChangesNamesAsWritten(t *testing.T) {
	saved := Policy{Rules: []Rule{testsRule, {Name: `Say "no" \ wait`, When: Cond{Labels: []string{"hold"}}, Then: never}}, Default: merges}
	got := Changes(saved, StartAgain(saved))
	want := `Looser: line 2 "Say "no" \ wait" (has the label hold: nobody merges it) goes; those pull requests can now get: the agent merges it.`
	if !slices.Contains(texts(got), want) {
		t.Errorf("got %q, want a line %q", texts(got), want)
	}
}

// Polish #180: a limit of 1 is "1 line" and "1 file".
func TestCondTextOne(t *testing.T) {
	for c, want := range map[*Cond]string{
		{MaxLines: 1, MaxFiles: 1}:  "at most 1 line and 1 file",
		{MaxFiles: 1}:               "at most 1 file",
		{MaxLines: 1}:               "at most 1 line",
		{MaxLines: 2, MaxFiles: 15}: "at most 2 lines and 15 files",
	} {
		if got := condText(*c); got != want {
			t.Errorf("%+v: got %q, want %q", *c, got, want)
		}
	}
}

// Polish #180: labels match ignoring case, so a "Looser" sentence shows them
// as a set, spelt as first written.
func TestChangesLabelsAsASet(t *testing.T) {
	for labels, want := range map[string]string{
		"hold,HOLD":         "has the label hold",
		"Hold,ok,HOLD,OK,x": "has one of the labels Hold, ok or x",
	} {
		saved := Policy{Rules: []Rule{testsRule, {Name: "Hold", When: Cond{Labels: strings.Split(labels, ",")}, Then: never}}, Default: merges}
		line := `Looser: line 2 "Hold" (` + want + `: nobody merges it) goes; those pull requests can now get: the agent merges it.`
		if got := Changes(saved, StartAgain(saved)); !slices.Contains(texts(got), line) {
			t.Errorf("%s: got %q, want a line %q", labels, texts(got), line)
		}
	}
}

// Every pull request Decide treats more loosely under the new lines than
// under the saved ones is reported: Changes then says "Looser: …", never
// "Nothing gets looser.". Random saved lines (often close to the table's, so
// the pairing is tried) against random answers, each checked on random pull
// requests, with one fixed seed.
func TestChangesReportsEveryLoosening(t *testing.T) {
	rng := rand.New(rand.NewPCG(180, 1))
	pick := func(s []string) string { return s[rng.IntN(len(s))] }
	some := func(s []string, most int) []string {
		var out []string
		for range 1 + rng.IntN(most) {
			out = append(out, pick(s))
		}
		return out
	}
	patterns := []string{"docs/**", "**/*.md", "**/auth/**", ".github/**", "**/*.sql", "src/**", "DOCS/**", "**/*_test.go", "**/README.MD"}
	files := []string{"docs/a.md", "Docs/B.MD", "README.md", "src/x.go", "src/x_test.go", "src/auth/login.go", ".github/ci.yml", "db/1.sql", "main.go"}
	labels := []string{"hold", "HOLD", "ok", "risk"}
	answerOutcome := func() Outcome {
		if rng.IntN(3) == 0 {
			return Outcome{Kind: ReviewerAgent}
		}
		return Outcome{Kind: People, People: 1 + rng.IntN(3)}
	}
	outcome := func() Outcome {
		switch rng.IntN(5) {
		case 0:
			return Outcome{Kind: AgentMerges}
		case 1:
			return Outcome{Kind: Never}
		case 2:
			return Outcome{Kind: ReviewerAgent, Reviewers: rng.IntN(3)}
		}
		return answerOutcome()
	}
	answers := func() Answers {
		return Answers{
			AgentsMerge: pick([]string{MergeNothing, MergeOnlyDocs, MergeSmall, MergeEverything}),
			Rest:        answerOutcome(),
			Risky:       answerOutcome(),
			RiskyFiles:  some(patterns, 4),
		}
	}
	cond := func() Cond {
		var c Cond
		for c.Describe() == "Any pull request" || rng.IntN(3) == 0 {
			switch rng.IntN(8) {
			case 0:
				c.Touches = some(patterns, 3)
			case 1:
				c.OnlyIn = some(patterns, 3)
			case 2:
				c.MaxLines = []int{1, 50, 300}[rng.IntN(3)]
			case 3:
				c.MaxFiles = []int{1, 2, 15}[rng.IntN(3)]
			case 4:
				c.Labels = some(labels, 2)
			case 5:
				c.CI = pick([]string{Passing, NotPassing})
			case 6:
				c.Alerts = pick([]string{NoAlerts, HasAlerts})
			case 7:
				c.OpenedBy = pick([]string{ByAgent, ByPerson})
			}
		}
		return c
	}
	// The saved lines start from the new answers' own lines, other answers'
	// lines or nothing, and are then changed a little: lines swapped, other
	// outcomes and a few lines of their own.
	savedLines := func(a Answers) Policy {
		var p Policy
		switch rng.IntN(3) {
		case 0:
			p = a.Lines()
		case 1:
			p = answers().Lines()
		default:
			p.Default = outcome()
		}
		if rng.IntN(3) == 0 {
			rng.Shuffle(len(p.Rules), func(i, j int) { p.Rules[i], p.Rules[j] = p.Rules[j], p.Rules[i] })
		}
		for i := range p.Rules {
			if rng.IntN(6) == 0 {
				p.Rules[i].Then = outcome()
			}
		}
		if rng.IntN(6) == 0 {
			p.Default = outcome()
		}
		// The saved risky-files list differs from the answers' too: a few
		// patterns removed and a few added.
		if i := riskyLine(p); i >= 0 && rng.IntN(2) == 0 {
			list := slices.Clone(p.Rules[i].When.Touches)
			for range rng.IntN(3) {
				if len(list) > 1 {
					j := rng.IntN(len(list))
					list = slices.Delete(list, j, j+1)
				}
			}
			for range rng.IntN(3) {
				list = append(list, pick(patterns))
			}
			p.Rules[i].When.Touches = list
		}
		for range rng.IntN(3) {
			r := Rule{Name: "x", When: cond(), Then: outcome()}
			at := rng.IntN(len(p.Rules) + 1)
			p.Rules = slices.Insert(p.Rules, at, r)
		}
		return p
	}
	facts := func() Facts {
		f := Facts{
			Files:   some(files, 3),
			Partial: rng.IntN(10) == 0,
			Lines:   []int{0, 1, 2, 40, 299, 300, 301, 5000}[rng.IntN(8)],
			CI:      pick([]string{Passing, NotPassing, ""}),
			Alerts:  []int{0, 0, 1, -1}[rng.IntN(4)],
			ByAgent: rng.IntN(2) == 0,
		}
		if rng.IntN(2) == 0 {
			f.Labels = some(labels, 2)
		}
		return f
	}
	reported := 0
	for n := range 2_000 {
		a := answers()
		saved := savedLines(a)
		if err := saved.Validate(); err != nil {
			t.Fatalf("pair %d: saved lines don't validate: %v", n, err)
		}
		got := Changes(saved, a)
		if slices.Contains(kinds(got), ChangeLooser) {
			reported++
			continue // Changes may lean towards "Looser": only a miss is wrong
		}
		nw := a.Lines()
		for range 40 {
			f := facts()
			was, now := saved.Decide(f).Outcome, nw.Decide(f).Outcome
			if strictness(now) < strictness(was) {
				t.Fatalf("pair %d: a pull request goes from %q to %q, but Changes says %q\nsaved: %+v\nanswers: %+v\npull request: %+v",
					n, outcomeShort(was), outcomeShort(now), texts(got), saved, a, f)
			}
		}
	}
	// The pairs aren't all trivially "Looser".
	if reported < 200 || reported > 1_800 {
		t.Errorf("%d of 2000 pairs reported looser: the random lines need a better mix", reported)
	}
}

// Changes compares new lines as ChangesLines does (strictestSaved): a new
// line whose pull requests all stopped at a saved line with the same
// outcome isn't called looser because of saved lines after it.
func TestChangesNewLineSameOutcomeNotLooser(t *testing.T) {
	broadDocs := Rule{Name: "All docs", When: Cond{OnlyIn: append([]string{"**/*.md"}, docsRule.When.OnlyIn...)}, Then: merges}
	saved := Policy{Rules: []Rule{testsRule, riskyRule(person1), alertsRule(person1), broadDocs,
		{Name: "Hold", When: Cond{OnlyIn: []string{"docs/**"}}, Then: never}}, Default: agent}
	for _, c := range Changes(saved, Answers{MergeOnlyDocs, agent, person1, risky}) {
		if c.Kind == ChangeLooser && strings.Contains(c.Text, `"Docs"`) {
			t.Errorf("the Docs line got the agent merging before too: %q", c.Text)
		}
	}
}

// Start again and its changes take the risky-files list in force (#204): a
// saved list that is exactly that list becomes @risky, a list of the
// repository's own is kept, and going from one to the other is a change
// only when the patterns differ.
func TestStartAgainWithRiskyMarker(t *testing.T) {
	t.Parallel()
	inForce := []string{"ledger/**", "db/**"}
	saved := Answers{MergeOnlyDocs, agent, person1, []string{"DB/**", "ledger/**"}}.Lines()
	if a := StartAgainWith(saved, inForce); !slices.Equal(a.RiskyFiles, markerList) {
		t.Errorf("the list in force, saved as patterns: %v, want the marker", a.RiskyFiles)
	}
	if a := StartAgain(saved); !slices.Equal(a.RiskyFiles, []string{"DB/**", "ledger/**"}) {
		t.Errorf("a list of its own: %v, want it kept", a.RiskyFiles)
	}
	marked := Default()
	if a := StartAgainWith(marked, inForce); !slices.Equal(a.RiskyFiles, markerList) {
		t.Errorf("marker: %v", a.RiskyFiles)
	}
	// Saved patterns to the marker: nothing changes when they are the list
	// in force.
	a := StartAgainWith(saved, inForce)
	for _, c := range ChangesWith(saved, a, inForce) {
		if c.Kind == ChangeRiskyFiles || c.Kind == ChangeLooser {
			t.Errorf("unexpected change: %q", c.Text)
		}
	}
	// The marker against a shorter list in force: the pattern that leaves is
	// named, and what that loosens.
	got := texts(ChangesWith(saved, a, []string{"ledger/**"}))
	if !slices.Contains(got, "Which files? Removed: DB/**.") {
		t.Errorf("shorter list in force: %q", got)
	}
	if !slices.ContainsFunc(got, func(s string) bool { return strings.HasPrefix(s, `Looser: "Risky files" no longer lists DB/**`) }) {
		t.Errorf("shorter list in force isn't looser: %q", got)
	}
	// With no list given the marker is the presets' list.
	saved = mustPreset("only_docs").WithRiskyFiles(nil)
	if a := StartAgain(saved); !slices.Equal(a.RiskyFiles, markerList) {
		t.Errorf("presets' patterns: %v, want the marker", a.RiskyFiles)
	}
	for _, c := range Changes(saved, StartAgain(saved)) {
		if c.Kind == ChangeRiskyFiles || c.Kind == ChangeLooser {
			t.Errorf("presets' patterns to the marker: %q", c.Text)
		}
	}
}
