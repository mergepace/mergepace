package setupcheck

import "slices"

// The steps of a repository's Setup, by id. Their words live with the page;
// the order and which are needed is a rule, here (#1794).
const (
	StepConnect   = "connect"
	StepTests     = "tests"
	StepTasks     = "tasks"
	StepMerge     = "merge"
	StepWho       = "who"
	StepAgent     = "agent"
	StepFirstTask = "first_task"
	StepUsage     = "usage"
	StepSaved     = "saved"
	StepReviewers = "reviewers"
	StepMode      = "mode"
)

// StepFacts are what the order and the need of the steps depend on.
type StepFacts struct {
	// NoTests: the repository runs no tests (NoTestRun), so nothing merges.
	NoTests bool
	// Landing: agents' pull requests are merged without a task (the path for
	// someone whose agents already open pull requests).
	Landing bool
	// TasksOn: tasks are turned on (the label is there).
	TasksOn bool
	// Merged: a pull request already merged through Mergepace.
	Merged bool
}

// TasksPath says whether the steps about tasks and agents are needed: they
// are, except on the path without tasks until tasks are turned on.
func (f StepFacts) TasksPath() bool { return !f.Landing || f.TasksOn }

// Optional says whether step id stands under Optional because of f: the
// steps about tasks and agents, on the path without tasks.
func (f StepFacts) Optional(id string) bool {
	switch id {
	case StepTasks, StepWho, StepAgent, StepFirstTask, StepMode:
		return !f.TasksPath()
	}
	return false
}

// RequireOffered says whether "Require Mergepace's check" may be offered as
// the next thing to do: only after the first merge through Mergepace.
func (f StepFacts) RequireOffered() bool { return f.Merged }

// RequireWarning is what pressing it would do now, "" when nothing bad: with
// no tests run, GitHub would refuse every merge.
func (f StepFacts) RequireWarning() string {
	if f.NoTests {
		return "No tests run here yet, so GitHub would refuse every merge, yours too."
	}
	return ""
}

// Order puts the step ids in the order to do them: running tests first (when
// it is a step at all), then the others as given, and requiring Mergepace's
// check last.
func Order(ids []string) []string {
	out := slices.Clone(ids)
	rank := func(id string) int {
		switch id {
		case StepTests:
			return 0
		case StepMerge:
			return 2
		}
		return 1
	}
	slices.SortStableFunc(out, func(a, b string) int { return rank(a) - rank(b) })
	return out
}
