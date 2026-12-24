package mergerule

import (
	"strings"
	"testing"
)

// A pull request whose task came from an error in the team's app needs at
// least one approval, even where the rules let the agent merge it, and a
// stricter outcome the rules ask for stays (docs/design/errors, "An error
// message can be an attack").
func TestDecideErrorFixNeedsAnApproval(t *testing.T) {
	t.Parallel()
	agent := Policy{Default: Outcome{Kind: AgentMerges}}
	base := Facts{Files: []string{"app/handler.go"}, CI: Passing, ByAgent: true}
	for _, c := range []struct {
		name   string
		change func(*Facts)
		why    string
	}{
		{"error task's ref", func(f *Facts) { f.Task = "err-0123456789ab" }, "Its task came from an error in the app"},
		{"ref in another case", func(f *Facts) { f.Task = "ERR-many-0123456789ab" }, "Its task came from an error in the app"},
		{"the caller found it", func(f *Facts) { f.Task = "#12"; f.FromError = true }, "Its task came from an error in the app"},
		{"can't tell", func(f *Facts) { f.Task = "#12"; f.FromErrorUnread = true }, "Mergepace can't tell whether its task came from an error"},
	} {
		f := base
		c.change(&f)
		d := agent.Decide(f)
		if d.Allowed || d.Name != ErrorFixLine || d.Outcome != errorFixOutcome || !strings.Contains(d.Why, c.why) || d.Needs == "" {
			t.Errorf("%s: %+v", c.name, d)
		}
		// One sentence says why, before what is needed and the verdict.
		if why, _, _ := strings.Cut(d.Why, ". "); why != f.errorFixText() || strings.Contains(why, ".") {
			t.Errorf("%s: the reason isn't its first sentence: %q", c.name, d.Why)
		}
		// An approval lets it merge: a reviewer agent's or a person's.
		f.Reviewers = []string{"rev"}
		if d := agent.Decide(f); !d.Allowed {
			t.Errorf("%s, approved: %+v", c.name, d)
		}
	}
	// Without it the same rules let the agent merge: the task's origin is
	// what holds it.
	for _, task := range []string{"", "#12", "feat/12-err-fix", "err-"} {
		f := base
		f.Task = task
		if d := agent.Decide(f); !d.Allowed || d.Name == ErrorFixLine {
			t.Errorf("task %q, not from an error: %+v", task, d)
		}
	}
	// Stricter rules stay as they are.
	for _, o := range []Outcome{{Kind: ReviewerAgent, Reviewers: 2}, {Kind: People, People: 1}, {Kind: People, People: 3}, {Kind: Never}} {
		f := base
		f.Task, f.Reviewers = "err-0123456789ab", []string{"rev"}
		d := Policy{Default: o}.Decide(f)
		if d.Allowed || d.Outcome.Kind != o.Kind || d.Name == ErrorFixLine {
			t.Errorf("%+v rules, error task: %+v", o, d)
		}
	}
	// A reviewer agent rule already asks for an approval: it decides as
	// written.
	f := base
	f.Task = "err-0123456789ab"
	if d := (Policy{Default: Outcome{Kind: ReviewerAgent}}).Decide(f); d.Name == ErrorFixLine || d.Outcome.Kind != ReviewerAgent || d.Allowed {
		t.Errorf("reviewer rules, error task: %+v", d)
	}
	// A preset line that lets the agent merge (docs) is held too.
	f = base
	f.Files, f.Lines, f.Task = []string{"docs/a.md"}, 10, "err-0123456789ab"
	if d := Default().Decide(f); d.Allowed || d.Name != ErrorFixLine {
		t.Errorf("default rules, docs fix for an error: %+v", d)
	}
	// In a chain, every set sees it.
	cd := DecideChain([]Set{{Level: "this server's minimum", Policy: agent, Facts: Facts{Files: []string{"a.go"}, CI: Passing, Task: "err-0123456789ab"}}})
	if cd.Allowed {
		t.Errorf("chain: %+v", cd)
	}
}

// A setup change or a task that needs a person keeps its stricter person
// approval: the error floor never lowers it.
func TestDecideErrorFixKeepsAPerson(t *testing.T) {
	t.Parallel()
	agent := Policy{Default: Outcome{Kind: AgentMerges}}
	for _, f := range []Facts{
		{Files: []string{"a.go"}, CI: Passing, Setup: true, Task: "err-0123456789ab", Reviewers: []string{"rev"}},
		{Files: []string{"AGENTS.md"}, CI: Passing, NeedsPerson: true, NeedsPersonFiles: []string{"AGENTS.md"}, Task: "err-0123456789ab", Reviewers: []string{"rev"}},
	} {
		if d := agent.Decide(f); d.Allowed || d.Outcome != setupOutcome {
			t.Errorf("%+v: %+v", f, d)
		}
	}
}
