package levels

import (
	"fmt"

	"github.com/mergepace/mergepace/internal/config"
)

// PlannerTasks is "Who writes the planner's tasks" (docs/design/tasks/
// README.md, "Mergepace writes the planner's tasks"; #626), as a level
// setting: a ranked choice, the planner first, so a stricter level wins
// and a lock holds. A value Mergepace can't read counts as the planner,
// never as a place or as not set; not set is the planner too.
const PlannerTasks Setting = "tasks.planner_tasks"

// plannerTasksDefs are its settings, added to defs after the others.
var plannerTasksDefs = []Def{
	rankedDef(PlannerTasks, "Who writes the planner's tasks", "none: new", "planner or github",
		"planner, then github: repositories can only move towards planner", config.PlannerTasksChoices, config.CleanPlannerTasks),
}

// PlannerTasksTitle is a value of PlannerTasks as the Rules page names it:
// "The planner", or "Mergepace, in GitHub issues". A value Mergepace can't
// read is the planner's.
func PlannerTasksTitle(v any) string {
	s, _ := v.(string)
	place := config.CleanPlannerTasks(s)
	if title := config.PlannerTasksPlaceTitle(place); title != "" {
		return "Mergepace, in " + title
	}
	return "The planner"
}

// plannerTasksValue is a side of a change as Mergepace reads it: not set
// is the planner.
func plannerTasksValue(r Resolved) string {
	if !r.Set {
		return config.PlannerTasksPlanner
	}
	s, _ := r.Value.(string)
	return config.CleanPlannerTasks(s)
}

// plannerTasksLines adds the lines of a change of PlannerTasks: the
// design's "Looser:" line when a place is picked, else one line saying
// what it was and is. The preview can't tell a repository's visibility,
// so the line about strangers' text is the Rules page's to add.
func plannerTasksLines(c *change, d Def, b, a Resolved) {
	was, now := plannerTasksValue(b), plannerTasksValue(a)
	if was == now {
		return // the same in force, written differently
	}
	if lines := config.PlannerTasksLooser(was, now, false); len(lines) > 0 {
		for _, l := range lines {
			c.looserLine(l)
		}
		return
	}
	c.other = append(c.other, fmt.Sprintf("%s: was %q, now %q.", d.Name, PlannerTasksTitle(was), PlannerTasksTitle(now)))
}

// PlannerTasksPlace is where Mergepace writes the planner's tasks for a
// repository, eff its settings in force and cfg its config (the sources
// that are on, and the server file's tasks.planner_tasks when no level
// sets it): the place picked while that source is on, else "" (the
// planner writes them). A value Mergepace can't read is the planner's.
func PlannerTasksPlace(eff Effective, cfg config.Config) string {
	if r := eff.Get(PlannerTasks); r.Set {
		v, _ := r.Value.(string)
		cfg.Tasks.PlannerTasks = config.CleanPlannerTasks(v)
	}
	return cfg.PlannerTasksPlace()
}
