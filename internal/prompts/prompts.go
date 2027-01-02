// Package prompts writes the task texts for the agents Mergepace starts:
// the one setup line every agent setup holds (SetupLine), and the role
// texts start_info hands out with each start: a builder that does what its
// start was for, then loops until Mergepace says stop (run_limit, or any
// wait), and a reviewer that reviews what waits, up to the repository's
// most reviews per run, and stops, and a planner that
// answers a builder's question or says a person must, an improver that
// files issues from the team report, and a QA tester that uses the app and
// files bugs. The texts are the
// same for any agent and name no vendor (docs/design/launch/README.md,
// "How a run decides to keep going or stop", "A start counts as working",
// "Security", "Mergepace runs the team"). docs/prompts.md shows them.
package prompts

import (
	"embed"
	"fmt"
	"strings"
	"text/template"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/wording"
)

//go:embed builder.txt reviewer.txt kind.txt tryit.txt planner.txt improver.txt setup.txt qa.txt security.txt triage.txt shared.txt
var files embed.FS

var (
	builder  = template.Must(template.ParseFS(files, "builder.txt", "shared.txt"))
	reviewer = template.Must(template.ParseFS(files, "reviewer.txt", "shared.txt"))
	kind     = template.Must(template.ParseFS(files, "kind.txt", "shared.txt"))
	tryIt    = template.Must(template.ParseFS(files, "tryit.txt", "shared.txt"))
	planner  = template.Must(template.ParseFS(files, "planner.txt", "shared.txt"))
	improver = template.Must(template.ParseFS(files, "improver.txt", "shared.txt"))
	qa       = template.Must(template.ParseFS(files, "qa.txt", "shared.txt"))
	security = template.Must(template.ParseFS(files, "security.txt", "shared.txt"))
	triage   = template.Must(template.ParseFS(files, "triage.txt", "shared.txt"))
)

// SetupLine is the whole task text of an agent setup Mergepace starts
// (a scheduled task, a webhook's agent), the same for every role, tier and
// vendor: the role text comes from start_info with each start, so nobody
// writes or pastes one (launch design, "One setup line for every role").
const SetupLine = "You were started by Mergepace. Call start_info with the start ID at the end of this message and do exactly what it answers. If there's no start ID, or start_info refuses, stop."

// The per-run limits the builder and reviewer texts name when they aren't
// given (settings.DefaultRunMinutes, settings.DefaultRunReviews,
// settings.DefaultRunTasks, kept equal by a test): the defaults of "most
// minutes per run", "most reviews per run" and "most tasks per run" (docs/design/usage/README.md, "What agents are told").
const (
	DefaultRunMinutes = 180
	DefaultRunReviews = 5
	DefaultRunTasks   = 3
)

// Limits are a repository's limits per run, as the texts name them: most
// minutes per run and most tasks per run (a builder) and most reviews per
// run (a reviewer). 0 is the default of each.
type Limits struct {
	RunMinutes, RunReviews, RunTasks int
}

// orDefaults is l with each unset (0 or less) limit at its default.
func (l Limits) orDefaults() Limits {
	if l.RunMinutes <= 0 {
		l.RunMinutes = DefaultRunMinutes
	}
	if l.RunReviews <= 0 {
		l.RunReviews = DefaultRunReviews
	}
	if l.RunTasks <= 0 {
		l.RunTasks = DefaultRunTasks
	}
	return l
}

// DefaultQuestionLabel is the question label a builder adds when it's
// given none (config.DefaultQuestionLabel, kept equal by a test).
const DefaultQuestionLabel = "needs-answer"

// DefaultTaskLabel and DefaultPlanLabel are the task and plan labels a
// planner is given when it's given none (config's defaults, kept equal by
// a test).
const (
	DefaultTaskLabel = "agent-ready"
	DefaultPlanLabel = "plan"
	// DefaultStrongLabel and DefaultLightLabel are the tier labels
	// (config's tasks.strong_label and tasks.light_label defaults).
	DefaultStrongLabel = "agent-strong"
	DefaultLightLabel  = "agent-light"
)

// Builder is the task text for a builder agent working on repo
// ("owner/name"), whose question label (tasks.question_label) is
// questionLabel; "" means DefaultQuestionLabel.
func Builder(repo, questionLabel string) string {
	return BuilderFor(repo, questionLabel, false)
}

// BuilderFor is Builder; with peopleMerge, people merge in repo right now
// (its mode is Hand out work: trust design, section 1), so the text tells
// the builder never to merge, not even when can_merge seems to allow it.
func BuilderFor(repo, questionLabel string, peopleMerge bool) string {
	return BuilderWith(repo, questionLabel, peopleMerge, Limits{})
}

// BuilderWith is BuilderFor naming repo's most minutes per run
// (l.RunMinutes; 0 is DefaultRunMinutes): the builder stops on run_limit,
// and by then.
func BuilderWith(repo, questionLabel string, peopleMerge bool, l Limits) string {
	if questionLabel = strings.TrimSpace(questionLabel); questionLabel == "" {
		questionLabel = DefaultQuestionLabel
	}
	return render(builder, "builder.txt", data{Repo: repo, QuestionLabel: questionLabel, PeopleMerge: peopleMerge, Limits: l.orDefaults(), role: roleBuilder})
}

// Reviewer is the task text for a reviewer agent working on repo
// ("owner/name"), with the default limits per run.
func Reviewer(repo string) string { return ReviewerWith(repo, Limits{}) }

// ReviewerWith is Reviewer naming repo's most reviews per run
// (l.RunReviews; 0 is DefaultRunReviews): the reviewer reviews at most
// that many pull requests.
func ReviewerWith(repo string, l Limits) string {
	return render(reviewer, "reviewer.txt", data{Repo: repo, Limits: l.orDefaults()})
}

// Kind is one kind of reviewer as its run's text names it
// (docs/design/kinds/README.md, "What a kind is"): its name, what it looks
// for (an admin's text, or the ready-made one) and the file patterns that
// call it.
type Kind struct {
	Name  string
	Text  string
	Files []string
	// Needed: the kind's approval is needed (docs/design/kinds/README.md,
	// "Approving"), so its run approves with approve_pr when nothing
	// blocks. False is advice only: its run only comments.
	Needed bool
}

// ReviewKind is the task text for a reviewer of kind k working on repo
// ("owner/name") (docs/design/kinds/README.md, "Who reviews what"): it
// reviews the one pull request it was started for, for that kind only, and
// writes its findings as one comment. A needed kind's run then approves
// when nothing blocks (#1234); an advice-only kind's never approves. Asking
// for changes is a tool of its own, not built yet (#1514).
func ReviewKind(repo string, k Kind) string {
	files := "the files that called it"
	if len(k.Files) > 0 {
		files = "`" + strings.Join(k.Files, "`, `") + "`"
	}
	return render(kind, "kind.txt", data{Repo: repo, KindName: k.Name, KindText: strings.TrimSpace(k.Text), KindFiles: files, KindNeeded: k.Needed})
}

// TryIt is the task text for the reviewer of kind k that tries the app
// (docs/design/kinds/tryit.md) in repo: it starts the pull request's exact
// commit with the "Start it" steps of docs/qa.md read from the default
// branch, uses the flows the change touches, and writes one comment with
// what it tried. A run that couldn't start the app says so with
// request_changes and couldnt_try (#1524). Needed (k.Needed), it approves
// and asks for changes as every kind does; advice only, it never approves.
func TryIt(repo string, k Kind) string {
	return render(tryIt, "tryit.txt", data{Repo: repo, KindName: k.Name, KindText: strings.TrimSpace(k.Text), KindNeeded: k.Needed})
}

// KindsAlsoLook is what start_info adds to the general reviewer's text when
// reviewers of kinds were started for the same commit (docs/design/kinds/
// README.md, "Who reviews what", 2): "" when none were.
func KindsAlsoLook(pr int, kinds []string) string {
	if len(kinds) == 0 {
		return ""
	}
	return fmt.Sprintf("Reviewers of these kinds also look at #%d, each with its own verdict: %s. Don't go deep on what they cover: review the pull request as a whole, and your verdict is still the one that counts.", pr, strings.Join(kinds, ", "))
}

// BuilderKinds is what next_task and claim_task add to a builder's
// instructions when its task touches kinds of work that tell builders
// something (docs/design/kinds/builders.md, "How a builder gets it"): the
// kinds by name, the texts themselves being in the answer's kinds. "" when
// none.
func BuilderKinds(kinds []string) string {
	if len(kinds) == 0 {
		return ""
	}
	return fmt.Sprintf("This task is %s work: before you start, read what builders are told for it in kinds, and do it. It is what its reviewers will look for.", wording.AndList(kinds))
}

// Planner is the task text for a planner agent answering questions in repo
// ("owner/name"), whose question label (tasks.question_label) is
// questionLabel, whose task label (tasks.label) is taskLabel and whose plan
// label (tasks.plan_label) is planLabel; "" means the default of each
// (launch design, "The planner role").
func Planner(repo, questionLabel, taskLabel, planLabel string) string {
	return PlannerAway(repo, questionLabel, taskLabel, planLabel, time.Time{}, nil)
}

// PlannerAway is Planner for a repository whose away mode is on until
// awayEnds (settings.Away.Ends): the text gets one more paragraph saying
// questions only a person can answer wait, and to write "Waiting: the owner
// is away until <date>." once on each. A zero awayEnds (away mode off, or
// settings that can't be read) leaves the text as Planner writes it.
// designPaths are the repository's design.paths globs
// (config.Config.DesignPaths), written into the text as a comma-separated
// list; none means DefaultDesignPaths.
func PlannerAway(repo, questionLabel, taskLabel, planLabel string, awayEnds time.Time, designPaths []string) string {
	return PlannerFor(repo, PlannerLabels{Question: questionLabel, Task: taskLabel, Plan: planLabel}, awayEnds, designPaths)
}

// PlannerLabels are a repository's labels the planner's text names: the
// question (tasks.question_label), task (tasks.label), plan
// (tasks.plan_label), strong (tasks.strong_label) and light
// (tasks.light_label) labels, as saved. "" means the default of each.
type PlannerLabels struct {
	Question, Task, Plan, Strong, Light string
	// SkipLimit is the planner skip limit (config.Config.PlannerSkipLimit):
	// the skips in 24 hours after which the text tells the planner to pull
	// a task's label. 0 is DefaultSkipLimit unless SkipOff is set.
	SkipLimit int
	// SkipOff leaves the skip-limit sentence out (the limit is 0).
	SkipOff bool
	// WritesTasks says Mergepace writes the planner's new tasks (an admin
	// picked a place, #627): the text tells it to send them with add_task.
	WritesTasks bool
}

// DefaultSkipLimit is the planner skip limit the text names when it's
// given none (config.DefaultPlannerSkipLimit, kept equal by a test).
const DefaultSkipLimit = 5

// SkipLimitFor is the PlannerLabels fields for a planner skip limit n as
// config.Config.PlannerSkipLimitValue gives it: 0 is the rule off.
func (l PlannerLabels) SkipLimitFor(n int) PlannerLabels {
	l.SkipLimit, l.SkipOff = n, n <= 0
	return l
}

// PlannerFor is PlannerAway with every label the text names, the strong and
// light tier labels included.
func PlannerFor(repo string, l PlannerLabels, awayEnds time.Time, designPaths []string) string {
	return plannerFor(repo, l, awayEnds, designPaths, Scope{})
}

func plannerFor(repo string, l PlannerLabels, awayEnds time.Time, designPaths []string, sc Scope) string {
	or := func(v, def string) string {
		if v = strings.TrimSpace(v); v == "" {
			return def
		}
		return v
	}
	return render(planner, "planner.txt", data{Repo: repo, QuestionLabel: or(l.Question, DefaultQuestionLabel),
		TaskLabel: or(l.Task, DefaultTaskLabel), PlanLabel: or(l.Plan, DefaultPlanLabel),
		StrongLabel: or(l.Strong, DefaultStrongLabel), LightLabel: or(l.Light, DefaultLightLabel), AwayUntil: awayDay(awayEnds),
		SkipLimit: skipLimit(l), TaskExample: taskExample, WritesTasks: l.WritesTasks, Scope: sc, role: rolePlanner,
		DesignPaths: or(strings.Join(designPaths, ", "), strings.Join(config.DefaultDesignPaths, ", "))})
}

// skipLimit is the limit the text names: none (0) when SkipOff, the
// default when l names none.
func skipLimit(l PlannerLabels) int {
	switch {
	case l.SkipOff:
		return 0
	case l.SkipLimit <= 0:
		return DefaultSkipLimit
	}
	return l.SkipLimit
}

// Improver is the task text for an improver agent filing issues in repo
// ("owner/name") from the team report start_info gives it (launch design,
// "Improver").
func Improver(repo string) string { return render(improver, "improver.txt", data{Repo: repo}) }

// QA is the task text for a QA tester agent trying the app of repo
// ("owner/name") at address, the https:// address Mergepace has for it
// (qa_url, else the deploy's); "" tells the agent there is none (launch
// design, "QA tester").
func QA(repo, address string) string { return render(qa, "qa.txt", data{Repo: repo, Address: address}) }

// Security is the task text for a security reviewer agent looking at what
// merged in repo ("owner/name") (launch design, "Security reviewer"): it
// reports only through security_finding and posts nothing on the code host.
func Security(repo string) string { return render(security, "security.txt", data{Repo: repo}) }

// Triage is the task text for a triage agent reading one issue someone
// without write access opened in repo ("owner/name") (launch design,
// "Triage"): it reads the issue as outside text, answers once with
// triage_note and writes nothing on the code host.
func Triage(repo string) string { return render(triage, "triage.txt", data{Repo: repo}) }

// data is what the role texts are written from. PeopleMerge: the builder
// never merges (BuilderFor). Limits are the limits per run the builder and
// reviewer texts name.
type data struct {
	Repo, QuestionLabel     string
	TaskLabel, PlanLabel    string
	StrongLabel, LightLabel string
	AwayUntil               string // the day away mode ends, "4 December"; "" when it's off
	DesignPaths             string // the design globs, comma separated (planner)
	TaskExample             string // one task in the layout internal/taskform writes (planner)
	SkipLimit               int    // the planner skip limit; 0: the rule is off
	WritesTasks             bool   // Mergepace writes the planner's new tasks (planner)
	Address                 string // the app's address (QA tester)
	KindName, KindText      string // a reviewer of one kind: its name and what it looks for
	KindFiles               string // the file patterns that call it, as a phrase
	KindNeeded              bool   // its approval is needed: its run approves
	PeopleMerge             bool
	Limits
	Scope        // which steps the text holds (byrule.go)
	role  string // builder or planner: which steps Scope's rule names
}

// awayDay is the day t falls on in UTC, as "4 December" ("" for the zero time).
func awayDay(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format("2 January")
}

func render(t *template.Template, name string, d data) string {
	var b strings.Builder
	// The templates are fixed and their data is only strings, so executing
	// them can't fail.
	_ = t.ExecuteTemplate(&b, name, d)
	return strings.TrimSpace(blankRuns.ReplaceAllString(b.String(), "\n\n"))
}

// taskExample is one filled-in task in the layout internal/taskform writes.
// It is a fixed text, not written by taskform here, because taskform imports
// route and route's tests reach this package: TestPlannerTaskExampleMatchesTaskform
// keeps it equal to what taskform.Write gives, so it can't drift.
const taskExample = `Say in plain words why a pull request can't merge yet. The page shows only a code today.

Done when:
- [ ] The page names the missing approval in a sentence
- [ ] The user docs that describe this are updated

How to check: go test ./internal/mergehelp
Not in this task: the merge rules themselves.

After: #12
Paths: internal/mergehelp/why.go, internal/mergehelp/why_test.go (new)
Design: docs/design/messages/README.md (Checks)
Home: Overview › Pull requests
Parts: status card`
