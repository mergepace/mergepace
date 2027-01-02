package mergerule

import (
	"strconv"
	"testing"
)

// #1807: a decision that waits for a review says why in one sentence,
// naming the file outside its task or the risky files (at most three and
// "N more"), and who must look: from the decision's own facts, so a page
// shows it as saved.
func TestHeldWhyNamesTheFileOrRule(t *testing.T) {
	t.Parallel()
	p := Policy{
		Rules: []Rule{
			{Name: "Risky files", When: Cond{Touches: []string{RiskyMarker}}, Then: Outcome{Kind: ReviewerAgent}},
			{Name: LineOutside, When: Cond{OutsidePaths: true}, Then: Outcome{Kind: ReviewerAgent}},
		},
		Default: Outcome{Kind: AgentMerges},
	}
	many := []string{".github/workflows/a.yml", ".github/workflows/b.yml", ".github/workflows/c.yml", ".github/workflows/d.yml", ".github/workflows/e.yml"}
	for _, tc := range []struct {
		name string
		p    Policy
		f    Facts
		want string
	}{
		{"outside, one file", p, Facts{Task: "#7", Files: []string{"src/app.py"}, Outside: []string{"src/app.py"}, CI: Passing},
			"It also changes src/app.py, which isn't in its task. A reviewer must say that's fine."},
		{"outside, five files", p, Facts{Task: "#7", Files: []string{"a", "b", "c", "d", "e"}, Outside: []string{"a", "b", "c", "d", "e"}, CI: Passing},
			"It also changes a, b, c and 2 more files, which aren't in its task. A reviewer must say that's fine."},
		{"outside, not all read", p, Facts{Task: "#7", Files: []string{"a"}, OutsideUnread: true, CI: Passing},
			"Not every file it changes could be read, so some may be outside its task. A reviewer must say that's fine."},
		{"one risky file", p, Facts{Task: "#7", Files: []string{".github/workflows/ci.yml", "src/app.py"}, CI: Passing},
			"It changes .github/workflows/ci.yml, a risky file. A reviewer must approve it."},
		{"many risky files", p, Facts{Task: "#7", Files: many, CI: Passing},
			"It changes risky files: .github/workflows/a.yml, .github/workflows/b.yml, .github/workflows/c.yml and 2 more. A reviewer must approve it."},
		{"risky, two people", Policy{Rules: []Rule{{Name: "Risky files", When: Cond{Touches: []string{"go.mod"}}, Then: Outcome{Kind: People, People: 2}}}, Default: Outcome{Kind: AgentMerges}},
			Facts{Files: []string{"go.mod"}, CI: Passing}, "It changes go.mod, a risky file. 2 people must approve it."},
		{"inside its task: merges", p, Facts{Task: "#7", Files: []string{"src/app.py"}, CI: Passing}, ""},
		{"approved", p, Facts{Task: "#7", Files: []string{"src/app.py"}, Outside: []string{"src/app.py"}, CI: Passing, Reviewers: []string{"rev"}}, ""},
		{"draft", p, Facts{Task: "#7", Files: []string{"src/app.py"}, Outside: []string{"src/app.py"}, CI: Passing, Draft: true}, ""},
		{"default line", Policy{Default: Outcome{Kind: ReviewerAgent}}, Facts{Files: []string{"a"}, CI: Passing}, ""},
	} {
		d := tc.p.Decide(tc.f)
		if got := HeldWhy(tc.p, tc.f, d); got != tc.want {
			t.Errorf("%s: %q, want %q (decision %+v)", tc.name, got, tc.want, d)
		}
	}
}

// Who must look follows what the line asks.
func TestHeldWho(t *testing.T) {
	t.Parallel()
	for i, tc := range []struct {
		o    Outcome
		want string
	}{
		{Outcome{Kind: ReviewerAgent}, "A reviewer"},
		{Outcome{Kind: ReviewerAgent, Reviewers: 2}, "2 reviewer agents"},
		{Outcome{Kind: People}, "A person"},
		{Outcome{Kind: People, People: 3}, "3 people"},
		{Outcome{Kind: AgentMerges}, ""},
		{Outcome{Kind: Never}, ""},
	} {
		if got := heldWho(tc.o); got != tc.want {
			t.Errorf(strconv.Itoa(i)+": %q, want %q", got, tc.want)
		}
	}
}
