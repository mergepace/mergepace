package prompts

import (
	"regexp"
	"strings"
	"time"
)

// Scope says which steps of a builder's or planner's role text a start
// gets: the ones for the reason it was started (start_info's why.rule),
// not every reason's (docs/design/launch/README.md, "One setup line for
// every role"). The zero Scope, and a Rule that is empty or that no step
// is written for, give the whole text, as every caller that has no reason
// yet (a worker, a page, the weekly suggestions) gets it.
type Scope struct {
	// Rule is start_info's why.rule.
	Rule string
	// NoNewWork is a builder start that takes no new work (start_info's
	// take_new_work is false): its text leaves "How to take new work" out.
	NoNewWork bool
	// Blocks are the blocks of start_info's data a planner start has. Nil
	// is data not read yet: the text then holds every block's steps.
	Blocks *Blocks
}

// Blocks are the parts of a planner start's data that have their own steps
// in its text: waiting_follow_ups, follow_ups, repeated_findings and
// set_aside or apply_split.
type Blocks struct {
	Waiting, FollowUps, Findings, SetAside bool
}

const (
	roleBuilder = "builder"
	rolePlanner = "planner"
)

// builderSteps maps a builder start's rule to the step it gets.
var builderSteps = map[string]string{
	"merge": "merge", "changes": "changes", "ci_failing": "changes", "conflict": "conflict",
	"checks": "checks", "fix_main": "fix_main", "new_work": "new_work", "test": "test",
}

// plannerSteps maps a planner start's rule to the step it gets.
var plannerSteps = map[string]string{
	"planner": "planner", "plan": "plan", "paths": "paths", "runway": "runway",
	"idea": "idea", "follow_ups": "followups", "design": "design", "test": "test",
}

// Reasons are the rules a role's text has steps for (a start with any
// other rule gets the whole text), in a fixed order.
func Reasons(role string) []string {
	if role == roleBuilder {
		return []string{"merge", "changes", "ci_failing", "conflict", "checks", "fix_main", "new_work", "test"}
	}
	return []string{"planner", "plan", "paths", "runway", "idea", "follow_ups", "design", "test"}
}

// step is the step the scope's rule names; "" when the text holds them all.
func (d data) step() string {
	if d.role == roleBuilder {
		return builderSteps[d.Rule]
	}
	return plannerSteps[d.Rule]
}

// Has reports whether the text holds part: a step by its name (merge,
// changes, conflict, checks, fix_main, test, new_work; planner, plan,
// paths, runway, idea, followups, design, waiting, findings, setaside), or a group
// (take: how to take new work; common: what every reason but a test holds;
// planwrite: the task format and the steps that write tasks). A text with
// no known rule holds all of them.
func (d data) Has(part string) bool {
	step := d.step()
	if step == "" {
		return true
	}
	switch part {
	case "common":
		return step != "test"
	case "take":
		return step != "test" && !d.NoNewWork
	case "planwrite":
		return step == "plan" || step == "idea" || step == "runway" || (step != "test" && d.block("waiting"))
	case "waiting", "findings", "setaside":
		return step != "test" && d.block(part)
	case "followups":
		return step == "followups" || (step != "test" && d.block(part))
	}
	return step == part
}

// block reports whether the planner start's data has the named block
// (nil: not read, so every block).
func (d data) block(name string) bool {
	b := d.Blocks
	if b == nil {
		return true
	}
	switch name {
	case "waiting":
		return b.Waiting
	case "followups":
		return b.FollowUps
	case "findings":
		return b.Findings
	}
	return b.SetAside
}

// Next is what a builder does after a step: take new work, or end the run
// when its text holds no such step.
func (d data) Next() string {
	if d.Has("take") {
		return "take new work"
	}
	return "end your run"
}

// NextCap is Next as the start of a sentence.
func (d data) NextCap() string {
	n := d.Next()
	return strings.ToUpper(n[:1]) + n[1:]
}

// Below is " (below)" where the text points at the steps for new work.
func (d data) Below() string {
	if d.Has("take") {
		return " (below)"
	}
	return ""
}

// blankRuns is a gap of blank lines the steps left out make.
var blankRuns = regexp.MustCompile(`\n{3,}`)

// BuilderScoped is BuilderWith with only the steps sc's rule needs.
func BuilderScoped(repo, questionLabel string, peopleMerge bool, l Limits, sc Scope) string {
	if questionLabel = strings.TrimSpace(questionLabel); questionLabel == "" {
		questionLabel = DefaultQuestionLabel
	}
	return render(builder, "builder.txt", data{Repo: repo, QuestionLabel: questionLabel, PeopleMerge: peopleMerge, Limits: l.orDefaults(), Scope: sc, role: roleBuilder})
}

// PlannerScoped is PlannerFor with only the steps sc's rule needs, and the
// blocks of sc.Blocks.
func PlannerScoped(repo string, l PlannerLabels, awayEnds time.Time, designPaths []string, sc Scope) string {
	return plannerFor(repo, l, awayEnds, designPaths, sc)
}
