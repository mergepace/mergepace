package dispatch

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestDecideRequestedChanges(t *testing.T) {
	runDecideCases(t, []decideCase{
		// Rule 5: requested changes.
		{
			name: "requested changes start one builder",
			edit: func(f *Facts) {
				f.ChangesRequested = []ChangeRequest{{PR: 9, ReviewID: "r1", ReviewAt: ago(time.Hour), Task: "#3"}}
			},
			want: want{rules: []Rule{RuleChanges}},
		},
		{
			name: "requested changes with the task held start nothing",
			edit: func(f *Facts) {
				f.ChangesRequested = []ChangeRequest{{PR: 9, ReviewID: "r1", Task: "#3", TaskHeld: true}}
			},
			want: want{held: []string{"holds the task for #9's requested changes"}},
		},
		{
			name: "no second builder for the same review while the first runs",
			edit: func(f *Facts) {
				f.ChangesRequested = []ChangeRequest{{PR: 9, ReviewID: "r1", Task: "#3"}}
				f.Starts = []Start{changesBuilder("", 20*time.Minute, time.Minute)}
			},
			want: want{held: []string{"for #9's requested changes is already on its way"}},
		},
		{
			name: "a builder for the review that stopped without a push is tried again (#845)",
			edit: func(f *Facts) {
				f.ChangesRequested = []ChangeRequest{{PR: 9, ReviewID: "r1", Task: "#3"}}
				f.Starts = []Start{changesBuilder("", 3*time.Hour, 2*time.Hour)}
			},
			want: want{rules: []Rule{RuleChanges}},
		},
		{
			name: "a builder for the review that never called in isn't tried again, and the hold says what to do",
			edit: func(f *Facts) {
				f.ChangesRequested = []ChangeRequest{{PR: 9, ReviewID: "r1", Task: "#3"}}
				f.Starts = []Start{{Role: RoleBuilder, Rule: RuleChanges, PR: 9, ReviewID: "r1", Task: "#3", At: ago(3 * time.Hour)}}
			},
			want: want{held: []string{"The builder started for #9's requested changes never called Mergepace, so none is started again for that review."}, notHeld: []string{"by hand"}},
		},
		{
			name: "after two builders for the review pushed nothing, none more starts and the hold says what to do",
			edit: func(f *Facts) {
				askChanges(f, changesBuilder("", 5*time.Hour, 4*time.Hour), changesBuilder("", 3*time.Hour, 2*time.Hour))
			},
			want: want{held: []string{"2 builders started for #9's requested changes stopped without pushing a fix or answering the review, so it waits for a person: none more is started, and no reviewer looks at the same commit again."}, notHeld: []string{"by hand"}},
		},
		// #895: a fixer that ended or went silent doesn't hold the pull
		// request as "on its way".
		{
			name: "a fixer that called in and went quiet past the call-in window no longer holds the pull request (#895)",
			edit: func(f *Facts) {
				f.ChangesRequested = []ChangeRequest{{PR: 9, ReviewID: "r1", Task: "#3"}}
				f.Starts = []Start{changesBuilder("", CallInWindow+2*time.Minute, CallInWindow+time.Minute)}
			},
			want: want{rules: []Rule{RuleChanges}, notHeld: []string{"already on its way"}},
		},
		// #880: a fixer busy for longer than the call-in window between
		// calls still holds the pull request while its agent holds a claim
		// (under another task name here, so TaskHeld doesn't cover it).
		{
			name: "a fixer silent for 15 minutes that holds a live claim gets no second fixer (#880)",
			edit: func(f *Facts) {
				askChanges(f, changesBuilder("s-00000000f1", 30*time.Minute, 15*time.Minute))
				f.Claiming = map[string]bool{"s-00000000f1": true}
			},
			want: want{held: []string{"already on its way"}},
		},
		{
			name: "a fixer for failing CI silent for 15 minutes that holds a live claim gets no second fixer (#880)",
			edit: func(f *Facts) {
				f.CIFailing = []CIFailure{{PR: 9, Head: "aaa", Task: "#3"}}
				f.Starts = []Start{{ID: "S-00000000F1", Role: RoleBuilder, Rule: RuleCIFailing, PR: 9, Head: "aaa", Task: "#3", At: ago(30 * time.Minute), CalledIn: true, LastSeen: ago(15 * time.Minute)}}
				f.Claiming = map[string]bool{"s-00000000f1": true}
			},
			want: want{},
		},
		{
			name: "another agent's claim doesn't keep a silent fixer holding the pull request (#880)",
			edit: func(f *Facts) {
				askChanges(f, changesBuilder("s-00000000f1", 30*time.Minute, 15*time.Minute))
				f.Claiming = map[string]bool{"s-00000000f2": true}
			},
			want: want{rules: []Rule{RuleChanges}, notHeld: []string{"already on its way"}},
		},
		{
			name: "a fixer that never called in holds only within the call-in window, then the hold says why (#895)",
			edit: func(f *Facts) {
				f.ChangesRequested = []ChangeRequest{{PR: 9, ReviewID: "r1", Task: "#3"}}
				f.Starts = []Start{{Role: RoleBuilder, Rule: RuleChanges, PR: 9, ReviewID: "r1", Task: "#3", At: ago(CallInWindow + time.Minute)}}
			},
			want: want{held: []string{"never called Mergepace", "none is started again for that review"}, notHeld: []string{"already on its way", "by hand"}},
		},
		// #895: the builder answered the review without pushing.
		{
			name: "a review its builder answered without a push starts no builder (#895)",
			edit: func(f *Facts) {
				answeredChanges(f, "r1", changesBuilder("s-00000000c1", 50*time.Minute, 31*time.Minute))
			},
			want: want{held: []string{"#9's builder answered the review without pushing a change: it waits for a second review of the same commit"}, notHeld: []string{"already on its way"}},
		},
		{
			name: "a head whose builder answered the review gets one more reviewer (#895)",
			edit: func(f *Facts) {
				f.WaitingReview = []PRHead{{PR: 9, Head: "aaa", ChangesAsked: true, AnsweredAt: ago(30 * time.Minute)}}
				f.ChangesRequested = []ChangeRequest{{PR: 9, ReviewID: "r1", ReviewAt: ago(time.Hour), Task: "#3", AnsweredAt: ago(30 * time.Minute)}}
				// The first reviewer gave its verdict on the head, then a
				// builder started for it answered.
				f.Starts = []Start{{ID: "s-00000000a1", Role: RoleReviewer, Rule: RuleReview, PR: 9, Head: "aaa", At: ago(90 * time.Minute), CalledIn: true, LastSeen: ago(89 * time.Minute)},
					changesBuilder("s-00000000c1", 50*time.Minute, 31*time.Minute)}
			},
			want: want{rules: []Rule{RuleReview}},
		},
		{
			name: "the second reviewer for an answered review is started once (#895)",
			edit: func(f *Facts) {
				f.WaitingReview = []PRHead{{PR: 9, Head: "aaa", ChangesAsked: true, AnsweredAt: ago(2 * time.Hour)}}
				f.ChangesRequested = []ChangeRequest{{PR: 9, ReviewID: "r1", ReviewAt: ago(3 * time.Hour), Task: "#3", AnsweredAt: ago(2 * time.Hour)}}
				f.Starts = []Start{{ID: "s-00000000a2", Role: RoleReviewer, Rule: RuleReview, PR: 9, Head: "aaa", At: ago(time.Hour), CalledIn: true, LastSeen: ago(59 * time.Minute)},
					changesBuilder("s-00000000c2", 150*time.Minute, 121*time.Minute)}
			},
			want: want{held: []string{"the reviewer started to look again gave no new verdict: review #9 yourself"}},
		},
		// #1148: every agent may post as the same account, so a comment
		// after the review is the builder's answer only when a builder
		// started for that review ran before it.
		{
			name: "a comment after the review with no builder started for it starts a builder, not a second review (#1148)",
			edit: func(f *Facts) {
				f.WaitingReview = []PRHead{{PR: 9, Head: "aaa", ChangesAsked: true, AnsweredAt: ago(30 * time.Minute)}}
				f.ChangesRequested = []ChangeRequest{{PR: 9, ReviewID: "r1", ReviewAt: ago(time.Hour), Task: "#3", AnsweredAt: ago(30 * time.Minute)}}
			},
			want: want{rules: []Rule{RuleChanges}, notHeld: []string{"answered the review"}},
		},
		{
			name: "a builder started for an earlier review doesn't make a later comment its answer (#1148)",
			edit: func(f *Facts) {
				answeredChanges(f, "r2", changesBuilder("s-00000000c3", 3*time.Hour, 170*time.Minute))
			},
			want: want{rules: []Rule{RuleChanges}, notHeld: []string{"answered the review"}},
		},
		{
			name: "a builder that never called in doesn't make a comment its answer (#1148)",
			edit: func(f *Facts) {
				f.ChangesRequested = []ChangeRequest{{PR: 9, ReviewID: "r1", ReviewAt: ago(time.Hour), Task: "#3", AnsweredAt: ago(30 * time.Minute)}}
				f.Starts = []Start{{Role: RoleBuilder, Rule: RuleChanges, PR: 9, ReviewID: "r1", Task: "#3", At: ago(CallInWindow + time.Minute)}}
			},
			want: want{held: []string{"never called Mergepace"}, notHeld: []string{"answered the review"}},
		},
		{
			name: "a head with changes asked and no answer still gets no reviewer",
			edit: func(f *Facts) {
				f.WaitingReview = []PRHead{{PR: 9, Head: "aaa", ChangesAsked: true}}
			},
			want: want{none: true},
		},
		// #895: the builder asked a question (the question label).
		{
			name: "a pull request whose task waits for an answer gets no builder, and the hold says so (#895)",
			edit: func(f *Facts) {
				f.QuestionLabel = "needs-answer"
				f.Asked = map[string]bool{"#3": true}
				f.ChangesRequested = []ChangeRequest{{PR: 9, ReviewID: "r1", Task: "#3"}}
				f.CIFailing = []CIFailure{{PR: 9, Head: "aaa", Task: "#3"}}
				f.Conflicts = []Conflict{{PR: 9, Head: "aaa", Task: "#3"}}
				// It doesn't matter that a builder started for it still runs.
				f.Starts = []Start{{Role: RoleBuilder, Rule: RuleChanges, PR: 9, ReviewID: "r1", Task: "#3", At: ago(time.Minute)}}
			},
			want: want{held: []string{`Waiting for an answer on #3: no builder is started for #9 until the "needs-answer" label is removed from #3.`}, notHeld: []string{"already on its way"}},
		},
		{
			name: "an answered review whose task waits for an answer gets no second reviewer either (#895)",
			edit: func(f *Facts) {
				f.QuestionLabel = "needs-answer"
				f.Asked = map[string]bool{"#3": true}
				f.WaitingReview = []PRHead{{PR: 9, Head: "aaa", ChangesAsked: true, AnsweredAt: ago(30 * time.Minute)}}
				f.ChangesRequested = []ChangeRequest{{PR: 9, ReviewID: "r1", ReviewAt: ago(time.Hour), Task: "#3", AnsweredAt: ago(30 * time.Minute)}}
			},
			want: want{held: []string{"Waiting for an answer on #3"}},
		},
		{
			name: "other tasks' pull requests still get their builder while one waits for an answer",
			edit: func(f *Facts) {
				f.QuestionLabel = "needs-answer"
				f.Asked = map[string]bool{"#3": true}
				f.ChangesRequested = []ChangeRequest{{PR: 9, ReviewID: "r1", Task: "#3"}, {PR: 12, ReviewID: "r2", Task: "#4"}}
			},
			want: want{rules: []Rule{RuleChanges}, held: []string{"Waiting for an answer on #3"}},
		},
		// #1395: the question label on the pull request itself, which has
		// no task.
		{
			name: "a pull request with no task that carries the question label gets no builder and no second reviewer (#1395)",
			edit: func(f *Facts) {
				f.QuestionLabel = "needs-answer"
				f.AskedPRs = map[int]bool{9: true}
				f.WaitingReview = []PRHead{{PR: 9, Head: "aaa", ChangesAsked: true, AnsweredAt: ago(30 * time.Minute)}}
				f.ChangesRequested = []ChangeRequest{{PR: 9, ReviewID: "r1", ReviewAt: ago(time.Hour), AnsweredAt: ago(30 * time.Minute)}}
				f.Starts = []Start{{Role: RoleBuilder, Rule: RuleChanges, PR: 9, ReviewID: "r1", At: ago(45 * time.Minute), CalledIn: true, ClaimGranted: true, LastSeen: ago(40 * time.Minute)}}
			},
			want: want{held: []string{`Waiting for an answer on #9: no builder or reviewer is started for it until the "needs-answer" label is removed from it.`}},
		},
		{
			name: "once the question label is removed from the pull request, its second reviewer starts again (#1395)",
			edit: func(f *Facts) {
				f.QuestionLabel = "needs-answer"
				f.WaitingReview = []PRHead{{PR: 9, Head: "aaa", ChangesAsked: true, AnsweredAt: ago(30 * time.Minute)}}
				f.ChangesRequested = []ChangeRequest{{PR: 9, ReviewID: "r1", ReviewAt: ago(time.Hour), AnsweredAt: ago(30 * time.Minute)}}
				f.Starts = []Start{{Role: RoleBuilder, Rule: RuleChanges, PR: 9, ReviewID: "r1", At: ago(45 * time.Minute), CalledIn: true, ClaimGranted: true, LastSeen: ago(40 * time.Minute)}}
			},
			want: want{rules: []Rule{RuleReview}, notHeld: []string{"Waiting for an answer"}},
		},
		{
			name: "a labelled pull request with no task gets no builder for failing CI or a conflict either (#1395)",
			edit: func(f *Facts) {
				f.QuestionLabel = "needs-answer"
				f.AskedPRs = map[int]bool{11: true}
				f.CIFailing = []CIFailure{{PR: 11, Head: "ccc"}}
				f.Conflicts = []Conflict{{PR: 11, Head: "ccc"}}
			},
			want: want{held: []string{"Waiting for an answer on #11"}},
		},
		{
			name: "when the question label's tasks can't be read, no fixer starts (fail closed)",
			edit: func(f *Facts) {
				f.QuestionLabel = "needs-answer"
				f.AskedUnread = true
				f.CIFailing = []CIFailure{{PR: 11, Head: "ccc", Task: "#5"}}
			},
			want: want{held: []string{`Couldn't read which tasks have the "needs-answer" label, so no builder is started for #11`}},
		},
		{
			name: "a newer review on the same pull request gets a builder",
			edit: func(f *Facts) {
				f.ChangesRequested = []ChangeRequest{{PR: 9, ReviewID: "r2", Task: "#3"}}
				f.Starts = []Start{{Role: RoleBuilder, Rule: RuleChanges, PR: 9, ReviewID: "r1", Task: "#3", At: ago(3 * time.Hour)}}
			},
			want: want{rules: []Rule{RuleChanges}},
		},
	})
}

func TestDecideChangesReasonMentionsRedCI(t *testing.T) {
	f := base()
	f.ChangesRequested = []ChangeRequest{{PR: 11, ReviewID: "r1", Task: "#5"}}
	got := Decide(f).Starts
	if len(got) != 1 {
		t.Fatalf("got %d starts, want 1: %+v", len(got), got)
	}
	plain := "Mergepace started you: a review asked for changes on pull request #11 in " + f.Repo + ". Fix what it found."
	if got[0].Reason != plain+" "+hint {
		t.Errorf("reason = %q, want %q", got[0].Reason, plain)
	}

	f.CIFailing = []CIFailure{{PR: 11, Head: "ccc", Task: "#5"}}
	got = Decide(f).Starts
	if len(got) != 1 || got[0].Rule != RuleChanges {
		t.Fatalf("starts = %+v, want one changes start", got)
	}
	both := "Mergepace started you: a review asked for changes on pull request #11 in " + f.Repo + ", and CI is failing on it too. Fix what the review found and what makes CI fail."
	if got[0].Reason != both+" "+hint {
		t.Errorf("reason = %q, want %q", got[0].Reason, both)
	}
}

// #3481, #3561: a rule-5 builder whose claim was refused for a file another
// open pull request holds, or for a broken main, never tried. It isn't
// counted toward ChangesTries; while the holder is open the hold names it
// and the file, and the first run after it merges or closes (or main is
// green) starts a builder for the review.
func TestDecideChangesClaimRefused(t *testing.T) {
	t.Parallel()
	refused := func(id string, at time.Duration, by int, main bool) Start {
		s := Start{ID: id, Role: RoleBuilder, Rule: RuleChanges, PR: 9, ReviewID: "r1", Task: "#3", At: ago(at), CalledIn: true, LastSeen: ago(at - time.Minute), Ended: true, HeldMain: main}
		if by > 0 {
			s.HeldBy, s.HeldFile = by, "docs/merge-rules.md"
		}
		return s
	}
	tried := func(id string, at time.Duration) Start {
		return endedStart(changesBuilder(id, at, at-time.Minute))
	}
	facts := func(starts ...Start) Facts {
		f := base()
		// The refused builder's "Can't claim this task yet" comment is
		// the newest on the pull request, after the review.
		f.ChangesRequested = []ChangeRequest{{PR: 9, ReviewID: "r1", ReviewAt: ago(90 * time.Minute), Task: "#3", Writer: true, AnsweredAt: ago(40 * time.Minute)}}
		f.Starts = starts
		return f
	}
	builders := func(d Decision) int {
		n := 0
		for _, s := range d.Starts {
			if s.Role == RoleBuilder && s.Rule == RuleChanges && s.PR == 9 && s.ReviewID == "r1" {
				n++
			}
		}
		return n
	}
	holds := func(d Decision, sub string) bool {
		for _, h := range d.Held {
			if strings.Contains(h.Why, sub) {
				return true
			}
		}
		return false
	}
	notFixed := func(d Decision) bool {
		for _, h := range d.Held {
			if h.Reason == HeldChangesNotFixed || h.Reason == HeldChangesAnswered {
				return true
			}
		}
		return false
	}
	const waitHolder = "Waiting for #50: it holds docs/merge-rules.md that #9's fix needs."

	// Two builders refused for #50's file, which is still open: nothing
	// starts, and the hold names #50 and the file, not "none pushed".
	two := []Start{refused("s-00000000a1", 60*time.Minute, 50, false), refused("s-00000000a2", 50*time.Minute, 50, false)}
	f := facts(two...)
	f.OpenPRs = map[int]bool{50: true, 9: true}
	d := Decide(f)
	if builders(d) != 0 || !holds(d, waitHolder) || notFixed(d) {
		t.Errorf("holder open: starts %+v, held %+v; want none and %q", d.Starts, d.Held, waitHolder)
	}
	// Open pull requests not read: the holder counts as open.
	f.OpenPRs = nil
	if d = Decide(f); builders(d) != 0 || !holds(d, waitHolder) {
		t.Errorf("open pull requests unread: starts %+v, held %+v; want none (fail closed)", d.Starts, d.Held)
	}
	// #50 merged: the next run starts a builder for the review.
	f.OpenPRs = map[int]bool{9: true}
	if d = Decide(f); builders(d) != 1 || holds(d, "Waiting for #50") || notFixed(d) {
		t.Errorf("holder closed: starts %+v, held %+v; want one builder for #9", d.Starts, d.Held)
	}

	// Refused while main was broken (#3561, before a red main stopped
	// only merges): it doesn't hold the next builder back, red main or
	// green (#3939), and doesn't count as a try.
	f = facts(refused("s-00000000b1", 60*time.Minute, 0, true), refused("s-00000000b2", 50*time.Minute, 0, true))
	f.MainRed = true
	f.FixMainHeld = true
	d = Decide(f)
	if builders(d) != 1 || holds(d, "Waiting for main to go green") || notFixed(d) {
		t.Errorf("main red: starts %+v, held %+v; want one builder for #9", d.Starts, d.Held)
	}
	f.MainRed = false
	if d = Decide(f); builders(d) != 1 || notFixed(d) {
		t.Errorf("main green: starts %+v, held %+v; want one builder for #9", d.Starts, d.Held)
	}

	// Builders that got their claim and pushed nothing still count, up to
	// ChangesTries, refused ones around them or not.
	f = facts(tried("s-00000000c1", 70*time.Minute), refused("s-00000000c2", 60*time.Minute, 50, false))
	f.OpenPRs = map[int]bool{9: true}
	if d = Decide(f); builders(d) != 1 {
		t.Errorf("one try and one refusal: starts %+v, held %+v; want one builder", d.Starts, d.Held)
	}
	f = facts(tried("s-00000000d1", 80*time.Minute), refused("s-00000000d2", 70*time.Minute, 50, false), tried("s-00000000d3", 60*time.Minute))
	f.OpenPRs = map[int]bool{9: true}
	if d = Decide(f); builders(d) != 0 || !notFixed(d) {
		t.Errorf("two tries and one refusal: starts %+v, held %+v; want none, changes not fixed", d.Starts, d.Held)
	}

	// A backstop: MaxRefusedFixStarts refused builders, and none more.
	var many []Start
	for i := range MaxRefusedFixStarts {
		many = append(many, refused(fmt.Sprintf("s-00000000e%d", i), time.Duration(80-i*5)*time.Minute, 50+i, false))
	}
	f = facts(many...)
	f.OpenPRs = map[int]bool{9: true}
	if d = Decide(f); builders(d) != 0 || !holds(d, "won't start another by itself") {
		t.Errorf("%d refusals: starts %+v, held %+v; want none", MaxRefusedFixStarts, d.Starts, d.Held)
	}
}
