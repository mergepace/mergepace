package dispatch

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
)

// plannerBase is base with the planner on and one question waiting.
func plannerBase() Facts {
	f := base()
	f.Launchers[RolePlanner] = 1
	f.PlannerLevel = "questions"
	f.Questions = []PlannerQuestion{{Ref: "#7", At: ago(time.Hour)}}
	f.FreeTasks = f.PaceTarget // enough runway: no runway start
	return f
}

func plannerStart(task string, at time.Time) Start {
	return Start{ID: "s-" + task, Role: RolePlanner, Rule: RulePlanner, Task: task, At: at, Ended: true}
}

// Rule 3b: a write-access question starts one planner, with limits.
func TestDecidePlanner(t *testing.T) {
	tests := []struct {
		name  string
		edit  func(*Facts)
		start bool
		held  string
	}{
		{name: "a question starts a planner", edit: func(f *Facts) {}, start: true},
		{name: "off starts nothing", edit: func(f *Facts) { f.PlannerLevel = "off" }},
		{name: "unreadable setting counts as off", edit: func(f *Facts) { f.PlannerLevel = "sometimes" }},
		{name: "an empty setting counts as off", edit: func(f *Facts) { f.PlannerLevel = "" }},
		{name: "unread questions start nothing", edit: func(f *Facts) { f.QuestionsUnread = true }, held: "Couldn't read which questions"},
		{name: "a question already given a start waits for a newer one", edit: func(f *Facts) {
			f.Starts = []Start{plannerStart("#7", ago(30*time.Minute))}
		}},
		{name: "a newer question after a start starts another", edit: func(f *Facts) {
			f.Starts = []Start{plannerStart("#7", ago(2*time.Hour))}
		}, start: true},
		{name: "a third answer never starts", edit: func(f *Facts) {
			f.Starts = []Start{plannerStart("#7", ago(5*time.Hour)), plannerStart("#7", ago(3*time.Hour))}
		}},
		{name: "a running planner makes the next question wait", edit: func(f *Facts) {
			f.Questions = append(f.Questions, PlannerQuestion{Ref: "#9", At: ago(time.Minute)})
			f.Starts = []Start{{ID: "s-run", Role: RolePlanner, Rule: RulePlanner, Task: "#7", At: ago(5 * time.Minute)}}
			f.Questions[0].At = ago(time.Hour)
		}, held: "A planner is already working on #7"},
		{name: "a planner writing new tasks has no task to name", edit: func(f *Facts) {
			f.Starts = []Start{{ID: "s-run", Role: RolePlanner, Rule: RuleRunway, At: ago(5 * time.Minute)}}
		}, held: "A planner is already writing tasks: the next one waits for it."},
		{name: "planner_daily holds", edit: func(f *Facts) {
			f.PlannerDaily = 2
			f.Questions[0].At = ago(time.Minute)
			f.Starts = []Start{plannerStart("#1", ago(5*time.Hour)), plannerStart("#2", ago(4*time.Hour))}
		}, held: "the most a day is 2"},
		{name: "the default of planner_daily is 20", edit: func(f *Facts) {
			for i := 1; i < config.DefaultPlannerDaily; i++ {
				f.Starts = append(f.Starts, plannerStart(fmt.Sprintf("#%d", 100+i), ago(time.Duration(i+1)*20*time.Minute)))
			}
		}, start: true},
		{name: "the day's start budget still holds", edit: func(f *Facts) { f.StartsToday = 24 }, held: "agent starts of the last 24 hours are used"},
		{name: "main broken starts nothing", edit: func(f *Facts) { f.MainRed = true; f.FixMainHeld = true }, held: "Main is broken"},
		{name: "no connection serving planner says so", edit: func(f *Facts) { f.Launchers[RolePlanner] = 0 }, held: NoPlannerWhy},
		{name: "a connection that is down is named", edit: func(f *Facts) {
			f.Launchers[RolePlanner] = 0
			f.Down = map[Role][]string{RolePlanner: {"Planner is paused"}}
		}, held: "Planner is paused"},
		{name: "a question 2 days old with no start gets a planner", edit: func(f *Facts) { f.Questions[0].At = ago(48 * time.Hour) }, start: true},
		{name: "an old question already given a newer start waits", edit: func(f *Facts) {
			f.Questions[0].At = ago(72 * time.Hour)
			f.Starts = []Start{plannerStart("#7", ago(48*time.Hour))}
		}},
		{name: "two old starts still end it, whatever their age", edit: func(f *Facts) {
			f.Questions[0].At = ago(24 * time.Hour)
			f.Starts = []Start{plannerStart("#7", ago(100*time.Hour)), plannerStart("#7", ago(90*time.Hour))}
		}},
		{name: "the longest waiting question first", edit: func(f *Facts) {
			f.Questions = []PlannerQuestion{{Ref: "#9", At: ago(time.Minute)}, {Ref: "#7", At: ago(time.Hour)}}
		}, start: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := plannerBase()
			tc.edit(&f)
			got := Decide(f)
			var planners []StartRequest
			for _, s := range got.Starts {
				if s.Rule == RulePlanner {
					planners = append(planners, s)
				}
			}
			if tc.start != (len(planners) == 1) {
				t.Fatalf("planner starts = %+v, want one: %v (held %+v)", planners, tc.start, got.Held)
			}
			if tc.start {
				p := planners[0]
				if p.Role != RolePlanner || p.PR != 0 || !strings.HasPrefix(p.Task, "#") || !strings.Contains(p.Reason, p.Task) {
					t.Errorf("start = %+v", p)
				}
			}
			if tc.name == "the longest waiting question first" && planners[0].Task != "#7" {
				t.Errorf("started for %s, want #7", planners[0].Task)
			}
			if tc.held != "" {
				found := false
				for _, h := range got.Held {
					found = found || strings.Contains(h.Why, tc.held)
				}
				if !found {
					t.Errorf("held = %+v, want one saying %q", got.Held, tc.held)
				}
			}
		})
	}
}

// With the planner off, no hold names it, even with no planner launcher.
func TestDecidePlannerOffSaysNothing(t *testing.T) {
	t.Parallel()
	f := plannerBase()
	f.PlannerLevel = "off"
	f.Launchers[RolePlanner] = 0
	if got := Decide(f); len(got.Held) != 0 || len(got.Starts) != 0 {
		t.Errorf("got %+v", got)
	}
}

// Rule 3b comes after reviewers and before mergers.
func TestDecidePlannerBetweenReviewAndMerge(t *testing.T) {
	t.Parallel()
	f := plannerBase()
	f.WaitingReview = []PRHead{{PR: 1, Head: "aaa"}}
	f.ReadyToMerge = []PRHead{{PR: 2, Head: "bbb"}}
	var rules []Rule
	for _, s := range Decide(f).Starts {
		rules = append(rules, s.Rule)
	}
	if !slices.Equal(rules[:3], []Rule{RuleReview, RulePlanner, RuleMerge}) {
		t.Errorf("rules = %v", rules)
	}
}
