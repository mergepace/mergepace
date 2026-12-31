package dispatch

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// followUpBase is base with the planner at all and one pull request that
// merged an hour ago with follow-ups open.
func followUpBase() Facts {
	f := base()
	f.Launchers[RolePlanner] = 1
	f.PlannerLevel = "all"
	f.FollowUps = []PlannerQuestion{{Ref: "#30", At: ago(time.Hour)}}
	f.FreeTasks = f.PaceTarget // enough runway: no runway start
	return f
}

func followUpStart(task string, at time.Time) Start {
	return Start{ID: "s-fu" + task, Role: RolePlanner, Rule: RuleFollowUps, Task: task, Head: task, At: at, Ended: true}
}

// Rule 3b for follow-ups (#2497): at all, one planner start per merged pull
// request with open follow-ups, after questions and plans, inside the
// planner's limits, read from the start records so a restart never repeats
// one.
func TestDecideFollowUps(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		edit func(*Facts)
		want string // the planner start made: "#N" for follow-ups, "question #N", "plan #N"; "" for none
		held string
	}{
		{name: "a merge with follow-ups starts a planner", edit: func(f *Facts) {}, want: "#30"},
		{name: "questions and plans files none", edit: func(f *Facts) { f.PlannerLevel = "questions_and_plans" }},
		{name: "questions files none", edit: func(f *Facts) { f.PlannerLevel = "questions" }},
		{name: "off files none", edit: func(f *Facts) { f.PlannerLevel = "off" }},
		{name: "a setting not known files none", edit: func(f *Facts) { f.PlannerLevel = "everything!" }},
		{name: "unread follow-ups start nothing", edit: func(f *Facts) {
			f.FollowUps = nil
			f.FollowUpsUnread = true
		}, held: "Couldn't read which merged pull requests have follow-ups waiting for the planner"},
		{name: "unread follow-ups still let a question go", edit: func(f *Facts) {
			f.FollowUpsUnread = true
			f.Questions = []PlannerQuestion{{Ref: "#7", At: ago(time.Minute)}}
		}, want: "question #7"},
		{name: "already started for: none again", edit: func(f *Facts) {
			f.Starts = []Start{followUpStart("#30", ago(30*time.Minute))}
		}},
		{name: "started for long ago (an older start record): none again", edit: func(f *Facts) {
			f.FollowUps[0].At = ago(72 * time.Hour)
			f.FollowUpStarts = []Start{followUpStart("#30", ago(70*time.Hour))}
			f.FollowUpStartsFrom = ago(72 * time.Hour)
		}},
		{name: "an old merge never started for: starts", edit: func(f *Facts) {
			f.FollowUps[0].At = ago(72 * time.Hour)
			f.FollowUpStartsFrom = ago(72 * time.Hour)
		}, want: "#30"},
		{name: "an old merge whose starts couldn't be read: none", edit: func(f *Facts) {
			f.FollowUps[0].At = ago(72 * time.Hour)
		}},
		{name: "a merge older than the starts read: none", edit: func(f *Facts) {
			f.FollowUps[0].At = ago(72 * time.Hour)
			f.FollowUpStartsFrom = ago(50 * time.Hour)
		}},
		{name: "another pull request's follow-up start doesn't count", edit: func(f *Facts) {
			f.Starts = []Start{followUpStart("#31", ago(30*time.Minute))}
		}, want: "#30"},
		{name: "a question start on the same number doesn't count", edit: func(f *Facts) {
			f.Starts = []Start{plannerStart("#30", ago(30*time.Minute))}
		}, want: "#30"},
		{name: "the oldest merge first", edit: func(f *Facts) {
			f.FollowUps = []PlannerQuestion{{Ref: "#32", At: ago(time.Minute)}, {Ref: "#30", At: ago(time.Hour)}, {Ref: "#31", At: ago(10 * time.Minute)}}
		}, want: "#30"},
		{name: "questions go first", edit: func(f *Facts) {
			f.Questions = []PlannerQuestion{{Ref: "#7", At: ago(time.Minute)}}
		}, want: "question #7"},
		{name: "plans go first", edit: func(f *Facts) {
			f.Plans = []PlannerQuestion{{Ref: "#12", At: ago(time.Minute)}}
		}, want: "plan #12"},
		{name: "a plan held by planner_daily holds follow-ups too", edit: func(f *Facts) {
			f.PlannerDaily = 1
			f.Plans = []PlannerQuestion{{Ref: "#12", At: ago(time.Minute)}}
			f.Starts = []Start{plannerStart("#1", ago(5*time.Hour))}
		}, held: "planning #12 waits"},
		{name: "unread plans hold follow-ups", edit: func(f *Facts) { f.PlansUnread = true }, held: "Couldn't read which issues wait for the planner to plan them"},
		{name: "a running planner makes it wait", edit: func(f *Facts) {
			f.Starts = []Start{{ID: "s-run", Role: RolePlanner, Rule: RulePlanner, Task: "#7", At: ago(5 * time.Minute)}}
		}, held: "A planner is already working on #7"},
		{name: "a running follow-up planner makes a question wait", edit: func(f *Facts) {
			f.Questions = []PlannerQuestion{{Ref: "#7", At: ago(time.Minute)}}
			f.Starts = []Start{{ID: "s-run", Role: RolePlanner, Rule: RuleFollowUps, Task: "#29", At: ago(5 * time.Minute)}}
		}, held: "A planner is already working on #29"},
		{name: "planner_daily counts every planner start", edit: func(f *Facts) {
			f.PlannerDaily = 3
			f.Starts = []Start{plannerStart("#1", ago(5*time.Hour)), planStart("#2", ago(4*time.Hour)), followUpStart("#3", ago(3*time.Hour))}
		}, held: "the follow-ups of #30 wait"},
		{name: "follow-up starts count toward planner_daily for questions", edit: func(f *Facts) {
			f.PlannerDaily = 1
			f.Questions = []PlannerQuestion{{Ref: "#7", At: ago(time.Minute)}}
			f.Starts = []Start{followUpStart("#3", ago(3*time.Hour))}
		}, held: "the question on #7 waits"},
		{name: "the start budget holds it", edit: func(f *Facts) { f.StartsToday = f.Budget }, held: "agent starts of the last 24 hours are used"},
		{name: "main broken files none", edit: func(f *Facts) { f.MainRed = true; f.FixMainHeld = true }, held: "Main is broken"},
		{name: "no connection serving planner says so", edit: func(f *Facts) { f.Launchers[RolePlanner] = 0 }, held: NoPlannerWhy},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := followUpBase()
			tc.edit(&f)
			got := Decide(f)
			var made []string
			for _, s := range got.Starts {
				switch s.Rule {
				case RuleFollowUps:
					if s.Role != RolePlanner || s.Head != s.Task || s.PR != 0 || s.Tier != TierStandard || !strings.Contains(s.Reason, s.Task) || !strings.Contains(s.Reason, "follow-ups") {
						t.Errorf("start = %+v", s)
					}
					made = append(made, s.Task)
				case RulePlan:
					made = append(made, "plan "+s.Task)
				case RulePlanner:
					made = append(made, "question "+s.Task)
				}
			}
			if want := []string{tc.want}; (tc.want == "" && len(made) != 0) || (tc.want != "" && !slices.Equal(made, want)) {
				t.Fatalf("planner starts = %v, want %q (held %+v)", made, tc.want, got.Held)
			}
			if tc.held != "" {
				found := false
				for _, h := range got.Held {
					found = found || strings.Contains(strings.ToLower(h.Why), strings.ToLower(tc.held))
				}
				if !found {
					t.Errorf("held = %+v, want one saying %q", got.Held, tc.held)
				}
			}
		})
	}
}

// A restart reads the start records again: the follow-up start made for a
// merged pull request is never made a second time, however often Decide
// runs, and the next merge with follow-ups gets its own.
func TestDecideFollowUpsOncePerPull(t *testing.T) {
	t.Parallel()
	f := followUpBase()
	first := Decide(f)
	if len(first.Starts) != 1 || first.Starts[0].Rule != RuleFollowUps {
		t.Fatalf("starts = %+v", first.Starts)
	}
	s := first.Starts[0]
	f.Starts = []Start{{ID: "s-made", Role: s.Role, Rule: s.Rule, Task: s.Task, Head: s.Head, At: f.Now, Ended: true}}
	for _, later := range []time.Duration{time.Minute, 23 * time.Hour, 25 * time.Hour, 100 * time.Hour} {
		g := f
		g.Now = f.Now.Add(later)
		// After a day the start leaves f.Starts: it is read from the older
		// follow-up starts instead.
		if later > BudgetWindow {
			g.Starts = nil
			g.FollowUpStarts = f.Starts
			g.FollowUpStartsFrom = f.FollowUps[0].At
		}
		if got := Decide(g); len(got.Starts) != 0 {
			t.Errorf("%v later: starts = %+v", later, got.Starts)
		}
		g.FollowUps = append(slices.Clip(g.FollowUps), PlannerQuestion{Ref: "#31", At: g.Now.Add(-time.Minute)})
		if got := Decide(g); len(got.Starts) != 1 || got.Starts[0].Task != "#31" {
			t.Errorf("%v later with #31 merged: starts = %+v", later, got.Starts)
		}
	}
}

// Follow-up issues nobody takes get a planner of their own, a day after the
// last one, or sooner while a full list waits (#482 named them only to a
// planner that started for something else).
func TestDecideWaitingFollowUps(t *testing.T) {
	t.Parallel()
	own := func(at time.Time) Start { s := followUpStart("", at); s.Head = WaitingFollowUpsHead; return s }
	for name, c := range map[string]struct {
		edit func(*Facts)
		want bool
	}{
		"some wait":                       {func(f *Facts) {}, true},
		"none waits":                      {func(f *Facts) { f.WaitingFollowUps = 0 }, false},
		"questions only":                  {func(f *Facts) { f.PlannerLevel = "questions" }, false},
		"started for them today":          {func(f *Facts) { f.Starts = []Start{own(ago(7 * time.Hour))} }, false},
		"a full list, 7 hours ago":        {func(f *Facts) { f.WaitingFollowUps, f.Starts = MaxWaitingFollowUps, []Start{own(ago(7 * time.Hour))} }, true},
		"a full list, an hour ago":        {func(f *Facts) { f.WaitingFollowUps, f.Starts = MaxWaitingFollowUps, []Start{own(ago(time.Hour))} }, false},
		"a merge's follow-ups were filed": {func(f *Facts) { f.Starts = []Start{followUpStart("#30", ago(time.Hour))} }, true},
	} {
		f := followUpBase()
		f.FollowUps, f.WaitingFollowUps = nil, 3
		c.edit(&f)
		got := Decide(f)
		started := len(got.Starts) == 1 && got.Starts[0].Rule == RuleFollowUps && got.Starts[0].Head == WaitingFollowUpsHead && got.Starts[0].Task == ""
		if started != c.want || !c.want && len(got.Starts) != 0 {
			t.Errorf("%s: starts %+v, held %+v, want one: %v", name, got.Starts, got.Held, c.want)
		}
	}
	// A merge's own follow-ups are filed first.
	f := followUpBase()
	f.WaitingFollowUps = 3
	if got := Decide(f); len(got.Starts) != 1 || got.Starts[0].Task != "#30" {
		t.Errorf("starts %+v, want the merge's follow-ups first", got.Starts)
	}
	f.WaitingFollowUps, f.FollowUps, f.PlannerDaily = 3, nil, 1
	f.Starts = []Start{plannerStart("#1", ago(5*time.Hour))}
	if got := Decide(f); len(got.Starts) != 0 || !strings.Contains(holdText(got.Held), "follow-up issues") {
		t.Errorf("at the day's most: starts %+v, held %+v, want it said", got.Starts, got.Held)
	}
}
