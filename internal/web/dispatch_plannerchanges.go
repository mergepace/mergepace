package web

import (
	"time"

	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
)

// plannerChangeKinds are the saved events that say something a planner could
// plan from changed: a pull request merged or reopened, a task added,
// changed, removed or done, an issue closed.
var plannerChangeKinds = map[string]bool{
	events.PRMerged: true, events.PRReopened: true, events.IssueClosed: true,
	events.TaskAdded: true, events.TaskChanged: true, events.TaskRemoved: true, events.TaskDone: true,
}

// plannerChanges fills f's PlannerChanges from evs (saved events, no read of
// the git host): the times of change events within the last BudgetWindow.
func plannerChanges(f *dispatch.RepoFacts, evs []events.Event, now time.Time) {
	since := now.Add(-dispatch.BudgetWindow)
	for _, e := range evs {
		if plannerChangeKinds[e.Kind] && e.At.After(since) {
			f.PlannerChanges = append(f.PlannerChanges, e.At)
		}
	}
}
