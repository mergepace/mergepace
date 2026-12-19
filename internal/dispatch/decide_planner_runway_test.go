package dispatch

import (
	"strings"
	"testing"
	"time"
)

// After a runway run that wrote no task, the next waits for a change since
// that run ended (#100); a run that wrote tasks behaves as before. Every
// fact is a saved one, so a restart decides the same.
func TestRunwayWaitsForChangeAfterEmptyRun(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		seen     []time.Time
		changes  []time.Time
		unread   bool
		start    bool
		wantHold bool
	}{
		{name: "empty run, no change: no start", wantHold: true},
		{name: "empty run, change before it ended: no start", changes: []time.Time{ago(3 * time.Hour)}, wantHold: true},
		{name: "empty run, change after it ended: start", changes: []time.Time{ago(time.Hour)}, start: true},
		{name: "empty run, changes unread: no start", changes: []time.Time{ago(time.Hour)}, unread: true, wantHold: true},
		{name: "run that wrote a task: start as before", seen: []time.Time{ago(150 * time.Minute)}, start: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := runwayBase()
			r := Start{ID: "s-r", Role: RolePlanner, Rule: RuleRunway, At: ago(3 * time.Hour), EndedAt: ago(2 * time.Hour), Ended: true}
			f.Starts = []Start{r}
			f.PlannerSeen, f.PlannerChanges, f.PlannerChangesUnread = tt.seen, tt.changes, tt.unread
			d := Decide(f)
			started := false
			for _, s := range d.Starts {
				started = started || s.Rule == RuleRunway
			}
			if started != tt.start {
				t.Fatalf("runway started = %v, want %v (held %+v)", started, tt.start, d.Held)
			}
			held := false
			for _, h := range d.Held {
				held = held || strings.Contains(h.Why, "found nothing to plan")
			}
			if held != tt.wantHold {
				t.Fatalf("hold says nothing to plan = %v, want %v (held %+v)", held, tt.wantHold, d.Held)
			}
		})
	}
}
