package web

import (
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
)

func TestPlannerChangesKeepsOnlyChangeEvents(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	evs := []events.Event{
		{Kind: events.PRMerged, At: now.Add(-time.Hour)},
		{Kind: events.IssueChanged, At: now.Add(-2 * time.Hour)},
		{Kind: events.CIPassed, At: now.Add(-time.Minute)},
		{Kind: events.PRMerged, At: now.Add(-2 * dispatch.BudgetWindow)},
	}
	var f dispatch.RepoFacts
	plannerChanges(&f, evs, now)
	if len(f.PlannerChanges) != 2 {
		t.Fatalf("changes = %v, want the merge and the issue change only", f.PlannerChanges)
	}
}
