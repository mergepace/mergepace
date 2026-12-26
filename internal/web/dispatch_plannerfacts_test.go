package web

import (
	"slices"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
)

// runwayStarts reports whether the dispatcher, given facts the web server
// built from saved events, starts a runway planner after an empty runway
// run that ended 2 hours ago.
func runwayStarts(t *testing.T, kinds ...string) bool {
	t.Helper()
	h := newDispatchHost(t)
	now := h.clock()
	h.app.Router.ConfigFor = func(string) (config.Config, error) {
		c := config.Default()
		c.Planner = config.PlannerQuestionsAndPlans
		return c, nil
	}
	for i, k := range kinds {
		h.app.Events.Add(events.Event{At: now.Add(-time.Hour + time.Duration(i)*time.Minute), Repo: "acme/app", Kind: k, Task: "#9", PR: 9})
	}
	f := h.facts(t)
	// A restart in between: facts built again from the saved events give
	// the same changes.
	if again := h.facts(t); !slices.EqualFunc(again.PlannerChanges, f.PlannerChanges, time.Time.Equal) {
		t.Fatalf("changes after a rebuild = %v, first %v", again.PlannerChanges, f.PlannerChanges)
	}
	f.PlannerSeen, f.PlannerSeenUnread = nil, false
	f.PaceTarget, f.FreeTasks = 3, 1
	d := dispatch.Decide(dispatch.Facts{Now: now, RepoFacts: f, StartFacts: dispatch.StartFacts{
		Budget: 10, Launchers: map[dispatch.Role]int{dispatch.RolePlanner: 1},
		Starts: []dispatch.Start{{ID: "s-r", Role: dispatch.RolePlanner, Rule: dispatch.RuleRunway, At: now.Add(-3 * time.Hour), EndedAt: now.Add(-2 * time.Hour), Ended: true}},
	}})
	for _, s := range d.Starts {
		if s.Rule == dispatch.RuleRunway {
			return true
		}
	}
	return false
}

// After an empty runway run, the facts the server builds from saved events
// decide the next start (#100): an issue changed or a merge starts a
// planner, a CI event or no event does not.
func TestRepoFactsRunwayWaitsForSavedChange(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name  string
		kinds []string
		start bool
	}{
		{"no event", nil, false},
		{"only a CI event", []string{events.CIPassed}, false},
		{"issue labelled or opened", []string{events.IssueChanged}, true},
		{"a merge", []string{events.PRMerged}, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := runwayStarts(t, tt.kinds...); got != tt.start {
				t.Errorf("runway started = %v, want %v", got, tt.start)
			}
		})
	}
}
