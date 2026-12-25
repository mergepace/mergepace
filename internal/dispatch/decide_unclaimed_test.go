package dispatch

import (
	"strings"
	"testing"
	"time"
)

// changesBuilder is a builder started for review r1's requested changes on
// #9 (task #3) that called in and claimed its task: started at ago and last
// seen seen ago. Fixtures that need another field set it on the result.
func changesBuilder(id string, at, seen time.Duration) Start {
	return Start{ID: id, Role: RoleBuilder, Rule: RuleChanges, PR: 9, ReviewID: "r1", Task: "#3", At: ago(at), CalledIn: true, ClaimGranted: true, LastSeen: ago(seen)}
}

// endedReviewer is a reviewer started for head on #9 that called in and
// ended: started at ago and last seen seen ago.
func endedReviewer(id, head string, at, seen time.Duration) Start {
	return Start{ID: id, Role: RoleReviewer, Rule: RuleReview, PR: 9, Head: head, At: ago(at), CalledIn: true, LastSeen: ago(seen), Ended: true}
}

// askChanges sets review r1 asking for changes on #9 (task #3), and starts.
func askChanges(f *Facts, starts ...Start) {
	f.ChangesRequested = []ChangeRequest{{PR: 9, ReviewID: "r1", Task: "#3"}}
	f.Starts = starts
}

// answeredChanges sets review reviewID on #9 (task #3), an hour ago,
// answered by a comment 30 minutes ago, and starts.
func answeredChanges(f *Facts, reviewID string, starts ...Start) {
	f.ChangesRequested = []ChangeRequest{{PR: 9, ReviewID: reviewID, ReviewAt: ago(time.Hour), Task: "#3", AnsweredAt: ago(30 * time.Minute)}}
	f.Starts = starts
}

// endedStart returns s marked as ended.
func endedStart(s Start) Start {
	s.Ended = true
	return s
}

// #6572, #6575: Northwind #2072 on 14 Dec. The review asked for changes,
// the builders started for them ended without claiming anything (their
// agent couldn't call Mergepace's tools), and each time that read as an
// answer, so a reviewer looked at the same commit again, posted a new
// verdict, and new builders started: 11 reviewers on one commit.
func TestDecideUnclaimedChangesBuildersStopTheLoop(t *testing.T) {
	unclaimed := func(at time.Duration) Start {
		s := endedStart(changesBuilder("", at, at-time.Minute))
		s.ClaimGranted = false
		return s
	}
	runDecideCases(t, []decideCase{
		{
			name: "one builder that ended without claiming is tried once more",
			edit: func(f *Facts) {
				f.ChangesRequested = []ChangeRequest{{PR: 9, ReviewID: "r1", Task: "#3"}}
				f.Starts = []Start{unclaimed(time.Hour)}
			},
			want: want{rules: []Rule{RuleChanges}},
		},
		{
			name: "two builders that ended without claiming: none more, and the hold says to check the agent",
			edit: func(f *Facts) {
				f.ChangesRequested = []ChangeRequest{{PR: 9, ReviewID: "r1", Task: "#3"}}
				f.Starts = []Start{unclaimed(2 * time.Hour), unclaimed(time.Hour)}
			},
			want: want{held: []string{"2 builders started for #9's requested changes ended without claiming anything", "Check the agent"}, notHeld: []string{"a reviewer looks at the same commit again"}},
		},
		{
			name: "their ending isn't an answer: no reviewer looks at the same commit again",
			edit: func(f *Facts) {
				f.ChangesRequested = []ChangeRequest{{PR: 9, ReviewID: "r1", ReviewAt: ago(3 * time.Hour), Task: "#3"}}
				f.WaitingReview = []PRHead{{PR: 9, Head: "aaa", ChangesAsked: true}}
				f.Starts = []Start{unclaimed(2 * time.Hour), unclaimed(time.Hour)}
			},
			want: want{},
		},
		{
			name: "builders refused their claim by Mergepace don't count toward it",
			edit: func(f *Facts) {
				f.ChangesRequested = []ChangeRequest{{PR: 9, ReviewID: "r1", Task: "#3"}}
				a, b := unclaimed(2*time.Hour), unclaimed(time.Hour)
				a.HeldMain, b.HeldMain = true, true
				f.Starts = []Start{a, b}
			},
			want: want{rules: []Rule{RuleChanges}, notHeld: []string{"ended without claiming anything"}},
		},
		{
			name: "a builder still running doesn't count toward it",
			edit: func(f *Facts) {
				f.ChangesRequested = []ChangeRequest{{PR: 9, ReviewID: "r1", Task: "#3"}}
				running := Start{Role: RoleBuilder, Rule: RuleChanges, PR: 9, ReviewID: "r1", Task: "#3", At: ago(2 * time.Minute), CalledIn: true, LastSeen: ago(time.Minute)}
				f.Starts = []Start{unclaimed(time.Hour), running}
			},
			want: want{notHeld: []string{"ended without claiming anything"}},
		},
	})
}

// #6572: an answered review gets one more reviewer on the same head, but
// never more than MaxReviewersPerHead in all, whatever new verdicts reset.
func TestDecideReviewersPerHeadCapped(t *testing.T) {
	reviewer := func(at time.Duration) Start {
		return Start{Role: RoleReviewer, Rule: RuleReview, PR: 9, Head: "aaa", At: ago(at), CalledIn: true, LastSeen: ago(at - time.Minute), Ended: true}
	}
	tried := func(review string, at time.Duration) Start {
		return Start{Role: RoleBuilder, Rule: RuleChanges, PR: 9, ReviewID: review, Task: "#3", At: ago(at), CalledIn: true, ClaimGranted: true, LastSeen: ago(at - time.Minute), Ended: true}
	}
	answered := func(f *Facts) {
		f.ChangesRequested = []ChangeRequest{{PR: 9, ReviewID: "r3", ReviewAt: ago(40 * time.Minute), Task: "#3", AnsweredAt: ago(10 * time.Minute)}}
		f.WaitingReview = []PRHead{{PR: 9, Head: "aaa", ChangesAsked: true, AnsweredAt: ago(10 * time.Minute)}}
	}
	runDecideCases(t, []decideCase{
		{
			name: "under the cap, an answered review gets a reviewer again",
			edit: func(f *Facts) {
				answered(f)
				f.Starts = []Start{reviewer(5 * time.Hour), tried("r3", 30*time.Minute), tried("r3", 20*time.Minute)}
			},
			want: want{rules: []Rule{RuleReview}},
		},
		{
			name: "at the cap, no reviewer, and the hold says what to do",
			edit: func(f *Facts) {
				answered(f)
				f.Starts = []Start{reviewer(5 * time.Hour), reviewer(3 * time.Hour), reviewer(time.Hour), tried("r3", 30*time.Minute), tried("r3", 20*time.Minute)}
			},
			want: want{held: []string{"3 reviewers have looked at #9's current commit"}},
		},
	})
}

// #816: builders Mergepace told to wait for the pace target claimed nothing
// through no fault of their own, so they don't hold the pull request as
// unclaimed; builders that ended with no claim and no refusal still do,
// and that hold sends people to the failed CI run before the launcher.
func TestDecideUnclaimedFixPaceRefusal(t *testing.T) {
	ended := func(at time.Duration, pace bool) Start {
		return Start{Role: RoleBuilder, Rule: RuleCIFailing, PR: 11, Head: "ccc", Task: "#5", At: ago(at), CalledIn: true, Ended: true, HeldPace: pace, Launcher: "cc"}
	}
	// twoEnded fails #11's CI and adds two builders that ended, told to
	// wait for the pace or not.
	twoEnded := func(pace bool) func(f *Facts) {
		return func(f *Facts) {
			f.CIFailing = []CIFailure{{PR: 11, Head: "ccc", Task: "#5"}}
			f.Starts = []Start{ended(5*time.Hour, pace), ended(3*time.Hour, pace)}
		}
	}
	runDecideCases(t, []decideCase{
		{
			name: "two builders told to wait for the pace: no unclaimed hold, a builder starts",
			edit: twoEnded(true),
			want: want{rules: []Rule{RuleCIFailing}, notHeld: []string{"ended without claiming anything"}},
		},
		{
			name: "two builders that ended with no claim and no refusal still hold it, CI run first",
			edit: twoEnded(false),
			want: want{held: []string{"2 builders ended without claiming anything", "First open its failed CI run", "If the tests did fail, check the agent on the launcher cc"}},
		},
	})
}

// #816: CI that failed only in a setup step tested nothing: no builder is
// started for it, and the hold says the tests never ran, names the step
// and says to run it again. Without a step, a builder starts as before.
func TestDecideSetupOnlyStartsNoFixer(t *testing.T) {
	runDecideCases(t, []decideCase{
		{
			name: "failed in a setup step: no builder, and the hold says why",
			edit: func(f *Facts) {
				f.CIFailing = []CIFailure{{PR: 11, Head: "ccc", Task: "#5", SetupStep: "Run ./ci/check-disk"}}
			},
			want: want{held: []string{"#11: the tests never ran", "“Run ./ci/check-disk”", "Run the failed jobs again"}},
		},
		{
			name: "no setup step: a builder starts as before",
			edit: func(f *Facts) {
				f.CIFailing = []CIFailure{{PR: 11, Head: "ccc", Task: "#5"}}
			},
			want: want{rules: []Rule{RuleCIFailing}, notHeld: []string{"the tests never ran"}},
		},
		{
			name: "task held: no builder and no setup hold",
			edit: func(f *Facts) {
				f.CIFailing = []CIFailure{{PR: 11, Head: "ccc", Task: "#5", TaskHeld: true, SetupStep: "Set up job"}}
			},
			want: want{none: true, notHeld: []string{"the tests never ran"}},
		},
	})
}

// refusedStarts is n ended checks builders for PR 12's head, each with edit.
func refusedStarts(n int, edit func(*Start)) []Start {
	var out []Start
	for i := range n {
		at := ago(time.Duration(i+1) * time.Hour)
		s := Start{Role: RoleBuilder, Rule: RuleChecks, PR: 12, Head: "eee", Task: "#6", At: at, CalledIn: true, LastSeen: at, Ended: true}
		edit(&s)
		out = append(out, s)
	}
	return out
}

// Refusals that pass by themselves allow one more round, up to a limit;
// refusals for files keep the old cap (#1173).
func TestRefusedFixCapPassingReasons(t *testing.T) {
	t.Parallel()
	pace := func(s *Start) { s.HeldPace = true }
	main := func(s *Start) { s.HeldMain = true }
	files := func(s *Start) { s.HeldBy = 50; s.HeldFile = "a.go" }
	for _, c := range []struct {
		name   string
		n      int
		edit   func(*Start)
		capped bool
	}{
		{"four pace refusals: room again", MaxRefusedFixStarts, pace, false},
		{"four broken-main refusals: room again", MaxRefusedFixStarts, main, false},
		{"pace refusals go on: stops at the limit", MaxPassedRefusedFixStarts, pace, true},
		{"four file refusals: capped as before", MaxRefusedFixStarts, files, true},
	} {
		f := base()
		f.ChecksMissing = []ChecksMissing{{PR: 12, Head: "eee", Task: "#6"}}
		f.Starts = refusedStarts(c.n, c.edit)
		f.OpenPRs = map[int]bool{}
		d := &decider{f: f}
		if got, _, _ := d.refusedFixCapped(RuleChecks, 12, "eee"); got != c.capped {
			t.Errorf("%s: capped = %v, want %v", c.name, got, c.capped)
		}
	}
}

func TestRefusedFixWhyNamesReason(t *testing.T) {
	t.Parallel()
	got := RefusedFixWhy(8, 12, 0, "x", "main was broken")
	if !strings.Contains(got, "main was broken") || strings.Contains(got, "launcher") {
		t.Errorf("hold line = %q", got)
	}
}
