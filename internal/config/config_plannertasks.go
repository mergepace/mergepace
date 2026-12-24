package config

import (
	"fmt"
	"slices"
	"strings"
)

// Who writes the planner's tasks (docs/design/tasks/README.md, "One task
// format", "Mergepace writes the planner's tasks"; #626): the planner
// itself (the default, as before), or Mergepace, in one place an admin
// picks. Mergepace may write only where its adapter can write: GitHub
// issues for now (PlannerTasksWritable).
//
// The values are read strictest first: a value Mergepace can't read
// counts as the planner, never as a place.
const (
	// PlannerTasksPlanner: the planner writes its own tasks.
	PlannerTasksPlanner = "planner"
	// PlannerTasksGitHub: Mergepace writes them as GitHub issues.
	PlannerTasksGitHub = SourceGitHub
)

// PlannerTasksChoices are tasks.planner_tasks's values, strictest first:
// the first is the default and the one a value Mergepace can't read counts
// as.
var PlannerTasksChoices = []string{PlannerTasksPlanner, PlannerTasksGitHub}

// CleanPlannerTasks reads v as one of PlannerTasksChoices, ignoring case
// and spaces: the planner for anything else (fail closed).
func CleanPlannerTasks(v string) string { return cleanChoice(PlannerTasksChoices, v) }

// PlannerTasksWritable reports whether Mergepace can write tasks in the
// task source named source: only there may it be picked.
func PlannerTasksWritable(source string) bool {
	return source != PlannerTasksPlanner && slices.Contains(PlannerTasksChoices, source)
}

// PlannerTasksPlaceTitle is a place's name as people read it ("GitHub
// issues"); "" for one Mergepace can't write in.
func PlannerTasksPlaceTitle(place string) string {
	if place == PlannerTasksGitHub {
		return "GitHub issues"
	}
	return ""
}

// PlannerTasksError says what is wrong with v as tasks.planner_tasks, or
// nil: one of its values, or left out.
func PlannerTasksError(v string) error {
	if v == "" || knownChoice(PlannerTasksChoices, v) {
		return nil
	}
	return fmt.Errorf("tasks.planner_tasks must be one of %s, not %q. Leave it out for %s", strings.Join(PlannerTasksChoices, ", "), v, PlannerTasksPlanner)
}

// PlannerTasksPlace is where Mergepace writes the planner's tasks for c:
// the place picked, while that task source is on. "" means the planner
// writes them: the default, a value Mergepace can't read, and a place
// whose source is off (Mergepace never picks another place by itself).
func (c Config) PlannerTasksPlace() string {
	place := CleanPlannerTasks(c.Tasks.PlannerTasks)
	if !PlannerTasksWritable(place) || !c.SourceOn(place) {
		return ""
	}
	return place
}

// PlannerTasksLooser says what gets looser when tasks.planner_tasks goes
// from was to now, each line starting "Looser:" (the design's words); nil
// when nothing does. Both are read as Mergepace reads them, so a value it
// can't read counts as the planner. public is whether the repository is
// public, or its visibility can't be read: the line then says that
// strangers' text can reach the planner.
func PlannerTasksLooser(was, now string, public bool) []string {
	w, n := CleanPlannerTasks(was), CleanPlannerTasks(now)
	if n == w || !PlannerTasksWritable(n) {
		return nil
	}
	line := fmt.Sprintf("Looser: Mergepace may create tasks in %s, and agents may build them without a person adding the label.", PlannerTasksPlaceTitle(n))
	if public {
		line += " " + PlannerTasksPublicText
	}
	return []string{line}
}

// PlannerTasksPublicText is what the "Looser:" line adds on a public
// repository.
const PlannerTasksPublicText = "Text from strangers can influence what the planner writes."
