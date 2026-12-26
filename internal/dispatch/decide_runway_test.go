package dispatch

import (
	"strings"
	"testing"
	"time"
)

// runwayBase is plannerBase with no question waiting and fewer free tasks
// than the pace target: the runway is low.
func runwayBase() Facts {
	f := plannerBase()
	f.Questions = nil
	f.PlannerLevel = "questions_and_plans"
	f.PaceTarget = 3
	f.FreeTasks = 1
	return f
}

// The runway rule: one planner when free tasks are below the pace target,
// not while a planner start runs, not within RunwayEvery of the last runway
// start. Times come from Facts.Now, so no clock is waited on.
func TestDecideRunway(t *testing.T) {
	tests := []struct {
		name  string
		edit  func(*Facts)
		start bool
	}{
		{name: "low free tasks start a planner", edit: func(f *Facts) {}, start: true},
		{name: "free tasks at the pace target start none", edit: func(f *Facts) { f.FreeTasks = 3 }},
		{name: "no pace target starts none", edit: func(f *Facts) { f.PaceTarget = 0 }},
		{name: "answer questions starts none: it only answers", edit: func(f *Facts) { f.PlannerLevel = "questions" }},
		{name: "everything starts one", edit: func(f *Facts) { f.PlannerLevel = "all" }, start: true},
		{name: "planner off starts none", edit: func(f *Facts) { f.PlannerLevel = "off" }},
		{name: "no planner connection starts none", edit: func(f *Facts) { f.Launchers[RolePlanner] = 0 }},
		{name: "a runway start 59 minutes ago waits", edit: func(f *Facts) {
			f.Starts = []Start{{ID: "s-r", Role: RolePlanner, Rule: RuleRunway, At: ago(59 * time.Minute), Ended: true}}
		}},
		{name: "a runway start 61 minutes ago allows another", edit: func(f *Facts) {
			f.Starts = []Start{{ID: "s-r", Role: RolePlanner, Rule: RuleRunway, At: ago(61 * time.Minute), Ended: true}}
			f.PlannerChanges = []time.Time{ago(10 * time.Minute)}
		}, start: true},
		{name: "a running planner of another rule waits", edit: func(f *Facts) {
			f.Starts = []Start{{ID: "s-run", Role: RolePlanner, Rule: RulePlan, Task: "#9", At: ago(5 * time.Minute)}}
		}},
		{name: "an ended planner of another rule doesn't", edit: func(f *Facts) {
			f.Starts = []Start{{ID: "s-end", Role: RolePlanner, Rule: RulePlan, Task: "#9", At: ago(5 * time.Minute), Ended: true}}
		}, start: true},
		{name: "a question goes first", edit: func(f *Facts) {
			f.Questions = []PlannerQuestion{{Ref: "#7", At: ago(time.Hour)}}
		}},
		{name: "planner_daily holds it", edit: func(f *Facts) {
			f.PlannerDaily = 2
			f.Starts = []Start{plannerStart("#1", ago(5*time.Hour)), plannerStart("#2", ago(4*time.Hour))}
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := runwayBase()
			tc.edit(&f)
			var got []StartRequest
			for _, s := range Decide(f).Starts {
				if s.Rule == RuleRunway {
					got = append(got, s)
				}
			}
			if tc.start != (len(got) == 1) {
				t.Fatalf("runway starts = %+v, want one: %v", got, tc.start)
			}
			if tc.start && (got[0].Role != RolePlanner || got[0].Task != "" || !strings.Contains(got[0].Reason, "write build tasks")) {
				t.Errorf("start = %+v", got[0])
			}
		})
	}
}
