package web

import (
	"time"

	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
)

// plannerChangeKinds are the saved events that say something a planner could
// plan from changed: a pull request merged or reopened, an issue closed,
// opened, reopened, edited or labelled. Task list events (events.TaskAdded and
// the like) are stats only and never reach the lists the dispatcher reads,
// so they are not here.
var plannerChangeKinds = map[string]bool{
	events.PRMerged: true, events.PRReopened: true, events.IssueClosed: true, events.IssueChanged: true,
}

// plannerChanges fills f's PlannerChanges from evs (saved events, no read of
// the git host): the times of change events within the last BudgetWindow.
// PlannerChangesUnread stays false because the events are read from memory
// and the database before this runs; if they could not be read, none arrive
// here, which counts as no change: the planner keeps waiting, the strict
// result.
func plannerChanges(f *dispatch.RepoFacts, evs []events.Event, now time.Time) {
	since := now.Add(-dispatch.BudgetWindow)
	for _, e := range evs {
		if plannerChangeKinds[e.Kind] && e.At.After(since) {
			f.PlannerChanges = append(f.PlannerChanges, e.At)
		}
	}
}
