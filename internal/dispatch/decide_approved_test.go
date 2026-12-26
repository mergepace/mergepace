package dispatch

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
)

// triedTwiceThenReviewed is two ended builder tries for review r1 on #9,
// then a reviewer of head that started at ago and was last seen seen ago.
func triedTwiceThenReviewed(head string, at, seen time.Duration) []Start {
	return []Start{
		endedStart(changesBuilder("s-00000000b1", 118*time.Minute, 115*time.Minute)),
		endedStart(changesBuilder("s-00000000b2", 112*time.Minute, 110*time.Minute)),
		endedReviewer("s-00000000r1", head, at, seen),
	}
}

// #2736: the #2730 sequence. A request for changes made as a comment, the
// builder's answer without a push, then an approval through Mergepace
// without the `Review on <head>: Approve` line, which alone lifts the
// request. The head gets one more reviewer, told to post that line; once
// that reviewer ran, the hold says what a person does, never "start a
// builder", and no reviewer is started again for the head.
func TestDecideApprovedWithoutLine(t *testing.T) {
	t.Parallel()
	const head = "f6c720e0aa11bb22cc33dd44ee55ff6677889900"
	facts := func() Facts {
		f := base()
		f.ChangesRequested = []ChangeRequest{{PR: 9, ReviewID: "r1", ReviewAt: ago(135 * time.Minute), Task: "#3", Writer: true, AnsweredAt: ago(121 * time.Minute)}}
		// The builders on record started after the answer (the one that
		// answered isn't among them), so answeredByBuilder is false, as
		// it was for #2730: the tries are used up.
		f.Starts = triedTwiceThenReviewed(head, 108*time.Minute, 100*time.Minute)
		f.ReviewEvents = []events.Event{{Kind: events.Approved, PR: 9, Detail: head, Agent: "octo/reviewer-s-00000000r1", At: ago(100 * time.Minute)}}
		return f
	}
	reasons := func(d Decision, code HoldCode) []string {
		var out []string
		for _, h := range d.Held {
			if h.Reason == code {
				out = append(out, h.Why)
			}
		}
		return out
	}
	noBuilderWords := func(t *testing.T, d Decision) {
		t.Helper()
		for _, h := range d.Held {
			if strings.Contains(h.Why, "none pushed a fix") || h.Reason == HeldChangesNotFixed {
				t.Errorf("hold %+v blames builders that didn't push", h)
			}
		}
	}

	// One reviewer start, told to post the line.
	d := Decide(facts())
	if len(d.Starts) != 1 || d.Starts[0].Role != RoleReviewer || d.Starts[0].Rule != RuleReview || d.Starts[0].PR != 9 || d.Starts[0].Head != head {
		t.Fatalf("starts %+v, want one reviewer for #9 at %s", d.Starts, head)
	}
	if r := d.Starts[0].Reason; !strings.Contains(r, "`Review on "+head+": Approve`") || !strings.Contains(r, "if you still approve it, post that line") {
		t.Errorf("reason %q doesn't say to post the Approve line", r)
	}
	if got := reasons(d, HeldChangesAnswered); len(got) != 1 || !strings.Contains(got[0], "one reviewer is started to post it") {
		t.Errorf("changes_answered holds %q, want the one saying a reviewer posts the line", got)
	}
	noBuilderWords(t, d)

	// While that reviewer runs: nothing more, and the hold still waits.
	f := facts()
	f.Starts = append(f.Starts, Start{ID: "s-00000000r2", Role: RoleReviewer, Rule: RuleReview, PR: 9, Head: head, At: ago(2 * time.Minute)})
	d = Decide(f)
	if len(d.Starts) != 0 {
		t.Errorf("starts %+v while the reviewer runs, want none", d.Starts)
	}
	if got := reasons(d, HeldChangesAnswered); len(got) != 1 {
		t.Errorf("changes_answered holds %q while the reviewer runs, want one", got)
	}
	noBuilderWords(t, d)

	// That reviewer ran, and even approved once more without the line: no
	// reviewer again (once per head), and the hold says what a person does.
	for _, again := range []bool{false, true} {
		f := facts()
		f.Starts = append(f.Starts, endedReviewer("s-00000000r2", head, 60*time.Minute, 50*time.Minute))
		if again {
			f.ReviewEvents = append(f.ReviewEvents, events.Event{Kind: events.Approved, PR: 9, Detail: head, Agent: "octo/reviewer-s-00000000r2", At: ago(50 * time.Minute)})
		}
		d := Decide(f)
		if len(d.Starts) != 0 {
			t.Errorf("approved again %v: starts %+v, want none", again, d.Starts)
		}
		want := ApprovedNoLineWhy(9, head)
		if got := reasons(d, HeldApprovedNoLine); len(got) != 1 || got[0] != want {
			t.Errorf("approved again %v: approved_without_line holds %q, want %q", again, got, want)
		}
		if !strings.HasPrefix(want, "The request for changes on #9 stays until a reviewer posts `Review on "+head+": Approve`") {
			t.Errorf("why %q", want)
		}
		noBuilderWords(t, d)
	}
}

// #2736: only an approval after the builder's answer, on the head the
// request is on, gets that reviewer; and with no approval, an answer
// posted after a builder for the review called in counts for the hold. One
// posted before any of them called in is no answer (#6659): the tries are
// used up, and the pull request waits for a person.
func TestDecideApprovedWithoutLineOnly(t *testing.T) {
	t.Parallel()
	const head = "f6c720e0aa11bb22cc33dd44ee55ff6677889900"
	tried := []Start{
		endedStart(changesBuilder("", 118*time.Minute, 115*time.Minute)),
		endedStart(changesBuilder("", 112*time.Minute, 110*time.Minute)),
	}
	approved := events.Event{Kind: events.Approved, PR: 9, Detail: head, Agent: "octo/reviewer-s-00000000r1", At: ago(100 * time.Minute)}
	for _, c := range []struct {
		name     string
		answered time.Time
		evs      []events.Event
		code     HoldCode
	}{
		{"no answer", time.Time{}, []events.Event{approved}, HeldChangesNotFixed},
		{"approved before the answer", ago(90 * time.Minute), []events.Event{approved}, HeldChangesAnswered},
		{"pushed after the approval", ago(105 * time.Minute), []events.Event{approved, {Kind: events.PRPushed, PR: 9, Detail: "0123456789abcdef", At: ago(95 * time.Minute)}}, HeldChangesAnswered},
		{"closed after the approval", ago(105 * time.Minute), []events.Event{approved, {Kind: events.PRClosed, PR: 9, At: ago(95 * time.Minute)}}, HeldChangesAnswered},
		{"another pull request approved", ago(105 * time.Minute), []events.Event{{Kind: events.Approved, PR: 8, Detail: head, At: ago(100 * time.Minute)}}, HeldChangesAnswered},
		{"answered, no approval", ago(105 * time.Minute), nil, HeldChangesAnswered},
		{"answered before any builder called in", ago(121 * time.Minute), nil, HeldChangesNotFixed},
		{"request from an account not known to write", ago(105 * time.Minute), []events.Event{approved}, HeldChangesAnswered},
	} {
		f := base()
		f.ChangesRequested = []ChangeRequest{{PR: 9, ReviewID: "r1", ReviewAt: ago(135 * time.Minute), Task: "#3", Writer: !strings.HasPrefix(c.name, "request from"), AnsweredAt: c.answered}}
		f.Starts = slices.Clone(tried)
		f.ReviewEvents = c.evs
		d := Decide(f)
		if len(d.Starts) != 0 {
			t.Errorf("%s: starts %+v, want none", c.name, d.Starts)
		}
		var got []HoldCode
		for _, h := range d.Held {
			if h.Reason != "" {
				got = append(got, h.Reason)
			}
		}
		if !slices.Equal(got, []HoldCode{c.code}) {
			t.Errorf("%s: hold reasons %v, want %v (held %+v)", c.name, got, c.code, d.Held)
		}
	}
	// No request for changes left (the Approve line lifted it): nothing
	// starts for the approved head.
	f := base()
	f.ReviewEvents = []events.Event{approved}
	if d := Decide(f); len(d.Starts) != 0 {
		t.Errorf("request lifted: starts %+v, want none", d.Starts)
	}
}

// #2736 review, changed by #6659: answered, no approval, the builder tries
// used up. An answer posted after a builder called in is a real one: the
// changes_answered hold promises a second review of the same commit, so
// rule 3 starts exactly that one; once it ran, no reviewer is started again
// and the hold no longer says to wait for one. Tries used up with no answer
// after them (one posted before any builder called in) start no reviewer:
// the pull request waits for a person.
func TestDecideAnsweredTriesUsedUpGetsSecondReview(t *testing.T) {
	t.Parallel()
	const head = "f6c720e0aa11bb22cc33dd44ee55ff6677889900"
	answered := ago(105 * time.Minute)
	facts := func(silent bool) Facts {
		answered := answered
		if silent {
			answered = ago(121 * time.Minute)
		}
		f := base()
		f.ChangesRequested = []ChangeRequest{{PR: 9, ReviewID: "r1", ReviewAt: ago(135 * time.Minute), Task: "#3", Writer: true, AnsweredAt: answered}}
		f.WaitingReview = []PRHead{{PR: 9, Head: head, ChangesAsked: true, AnsweredAt: answered, WaitingSince: ago(135 * time.Minute)}}
		f.Starts = []Start{
			endedStart(changesBuilder("s-00000000b1", 118*time.Minute, 115*time.Minute)),
			{ID: "s-00000000b2", Role: RoleBuilder, Rule: RuleChanges, PR: 9, ReviewID: "r1", Task: "#3", At: ago(112 * time.Minute), CalledIn: !silent, LastSeen: ago(110 * time.Minute), Ended: true},
		}
		return f
	}
	promises := func(d Decision) bool {
		for _, h := range d.Held {
			if h.Reason == HeldChangesAnswered && strings.Contains(h.Why, "waits for a second review") {
				return true
			}
		}
		return false
	}

	d := Decide(facts(false))
	if len(d.Starts) != 1 || d.Starts[0].Role != RoleReviewer || d.Starts[0].PR != 9 || d.Starts[0].Head != head {
		t.Fatalf("starts %+v, want the one second review of #9 at %s", d.Starts, head)
	}
	if r := d.Starts[0].Reason; !strings.Contains(r, "answered its review without pushing a change") {
		t.Errorf("reason %q, want the second-review reason", r)
	}
	if !promises(d) {
		t.Errorf("held %+v, want the changes_answered hold", d.Held)
	}

	// That reviewer ran and gave no new verdict: none again, and the hold
	// says what a person does.
	f := facts(false)
	f.Starts = append(f.Starts, endedReviewer("s-00000000r1", head, 100*time.Minute, 90*time.Minute))
	d = Decide(f)
	if len(d.Starts) != 0 {
		t.Errorf("after the second review: starts %+v, want none", d.Starts)
	}
	found := false
	for _, h := range d.Held {
		if strings.Contains(h.Why, "gave no new verdict: review #9 yourself, or ask for changes again") {
			found = true
		}
	}
	if !found {
		t.Errorf("after the second review: held %+v, want the one-try hold", d.Held)
	}

	// A builder that never called in may still start: no second review,
	// and the hold doesn't promise one (fail closed).
	d = Decide(facts(true))
	if len(d.Starts) != 0 {
		t.Errorf("silent builder: starts %+v, want none", d.Starts)
	}
	if promises(d) {
		t.Errorf("silent builder: held %+v promises a second review", d.Held)
	}

	// Both builders called in, none pushed, and the only comment came
	// before them (#6659): no reviewer on the unchanged head, and the hold
	// says it waits for a person.
	f = facts(false)
	f.ChangesRequested[0].AnsweredAt = ago(121 * time.Minute)
	f.WaitingReview[0].AnsweredAt = ago(121 * time.Minute)
	d = Decide(f)
	if len(d.Starts) != 0 {
		t.Errorf("no answer after the tries: starts %+v, want none", d.Starts)
	}
	if promises(d) {
		t.Errorf("no answer after the tries: held %+v promises a second review", d.Held)
	}
	held := false
	for _, h := range d.Held {
		held = held || (h.Reason == HeldChangesNotFixed && strings.Contains(h.Why, "so it waits for a person"))
	}
	if !held {
		t.Errorf("no answer after the tries: held %+v, want the changes_not_fixed hold for a person", d.Held)
	}
}

// #2736 review: an approval that doesn't settle the merge rule (here from a
// connector session) leaves the pull request in WaitingReview. The hold
// still promises one reviewer to post the Approve line, so rule 3 must start
// exactly that one, whether or not the builder's answer counts, and even
// when a reviewer already looked again after the answer but before the
// approval; once it ran, the hold says what a person does.
func TestDecideApprovedWithoutLineStillWaiting(t *testing.T) {
	t.Parallel()
	const head = "f6c720e0aa11bb22cc33dd44ee55ff6677889900"
	answered := ago(121 * time.Minute)
	approvedAt := ago(100 * time.Minute)
	for _, c := range []struct {
		name  string
		extra []Start
	}{
		// One builder try, started after the answer: answeredByBuilder is
		// false.
		{"answer not the builder's", nil},
		// The builder that answered called in before it, and a reviewer
		// looked again after the answer, before the approval.
		{"reviewer looked again before the approval", []Start{
			endedStart(changesBuilder("s-00000000b0", 125*time.Minute, 122*time.Minute)),
			endedReviewer("s-00000000r0", head, 110*time.Minute, 105*time.Minute),
		}},
	} {
		facts := func() Facts {
			f := base()
			f.ChangesRequested = []ChangeRequest{{PR: 9, ReviewID: "r1", ReviewAt: ago(135 * time.Minute), Task: "#3", Writer: true, AnsweredAt: answered}}
			f.WaitingReview = []PRHead{{PR: 9, Head: head, ChangesAsked: true, AnsweredAt: answered, WaitingSince: ago(135 * time.Minute)}}
			f.Starts = append([]Start{
				endedStart(changesBuilder("s-00000000b1", 118*time.Minute, 115*time.Minute)),
			}, c.extra...)
			f.ReviewEvents = []events.Event{{Kind: events.Approved, PR: 9, Detail: head, Agent: "octo", At: approvedAt}}
			return f
		}
		d := Decide(facts())
		if len(d.Starts) != 1 || d.Starts[0].Role != RoleReviewer || d.Starts[0].PR != 9 || d.Starts[0].Head != head {
			t.Fatalf("%s: starts %+v, want the one reviewer the hold promises", c.name, d.Starts)
		}
		if r := d.Starts[0].Reason; !strings.Contains(r, "`Review on "+head+": Approve`") {
			t.Errorf("%s: reason %q doesn't say to post the Approve line", c.name, r)
		}
		promised := false
		for _, h := range d.Held {
			if h.Reason == HeldChangesAnswered && strings.Contains(h.Why, "one reviewer is started to post it") {
				promised = true
			}
			if strings.Contains(h.Why, "gave no new verdict") {
				t.Errorf("%s: hold %q ignores the approval", c.name, h.Why)
			}
		}
		if !promised {
			t.Errorf("%s: held %+v, want the hold promising that reviewer", c.name, d.Held)
		}

		// That reviewer ran: nothing more starts, and the hold changes.
		f := facts()
		f.Starts = append(f.Starts, endedReviewer("s-00000000r2", head, 60*time.Minute, 50*time.Minute))
		d = Decide(f)
		if len(d.Starts) != 0 {
			t.Errorf("%s, reviewer ran: starts %+v, want none", c.name, d.Starts)
		}
		got := 0
		for _, h := range d.Held {
			if h.Reason == HeldApprovedNoLine {
				got++
			}
		}
		if got != 1 {
			t.Errorf("%s, reviewer ran: held %+v, want one approved_without_line", c.name, d.Held)
		}
	}
}

// #2739: the post-the-line reviewer is only for a request made as a
// verdict comment. For a person's review, approved after the builder's
// answer, nothing Mergepace starts lifts it: no builder, no reviewer, and
// the hold says only that person's newer review does. Under a rule that
// needs 2 reviewer agents, a head a reviewer Mergepace started approved
// keeps its start_approved hold alone: no reviewer is started to post the
// line, and no other hold promises one.
func TestDecideApprovedAfterAnswerByReviewOrStartApproved(t *testing.T) {
	t.Parallel()
	const head = "f6c720e0aa11bb22cc33dd44ee55ff6677889900"
	answered := ago(121 * time.Minute)
	facts := func(byReview, waiting, startApproved bool) Facts {
		f := base()
		f.ChangesRequested = []ChangeRequest{{PR: 9, ReviewID: "r1", ReviewAt: ago(135 * time.Minute), Task: "#3", Writer: true, ByReview: byReview, AnsweredAt: answered}}
		if waiting {
			f.WaitingReview = []PRHead{{PR: 9, Head: head, ChangesAsked: true, AnsweredAt: answered, WaitingSince: ago(135 * time.Minute)}}
		}
		if startApproved {
			f.StartApproved = []PRHead{{PR: 9, Head: head}}
		}
		// The builder that answered called in before it, so the answer
		// counts (answeredByBuilder).
		f.Starts = []Start{
			endedStart(changesBuilder("s-00000000b1", 125*time.Minute, 122*time.Minute)),
			endedReviewer("s-00000000r1", head, 110*time.Minute, 100*time.Minute),
		}
		f.ReviewEvents = []events.Event{{Kind: events.Approved, PR: 9, Detail: head, Agent: "octo/reviewer-s-00000000r1", At: ago(100 * time.Minute)}}
		return f
	}
	holds := func(d Decision) []string {
		var out []string
		for _, h := range d.Held {
			out = append(out, string(h.Reason)+": "+h.Why)
		}
		return out
	}

	for _, waiting := range []bool{false, true} {
		// A person's review.
		d := Decide(facts(true, waiting, false))
		if len(d.Starts) != 0 {
			t.Errorf("review, waiting %v: starts %+v, want none: only the person lifts it", waiting, d.Starts)
		}
		if got, want := holds(d), []string{"review_stands: " + ReviewStandsWhy(9)}; !slices.Equal(got, want) {
			t.Errorf("review, waiting %v: holds %q, want %q", waiting, got, want)
		}

		// A comment request still gets its one reviewer, told to review
		// the same commit again and post the line (what the reviewer's
		// task text acts on without a hand-out).
		d = Decide(facts(false, waiting, false))
		if len(d.Starts) != 1 || d.Starts[0].Role != RoleReviewer || d.Starts[0].Head != head {
			t.Fatalf("comment, waiting %v: starts %+v, want the post-the-line reviewer", waiting, d.Starts)
		}
		if r := d.Starts[0].Reason; !strings.Contains(r, "Review the same commit again") || !strings.Contains(r, "post that line as a comment") {
			t.Errorf("comment, waiting %v: reason %q", waiting, r)
		}
	}

	// 2 reviewer agents, the started reviewer's approval counted: the
	// start_approved hold wins (StartApproved heads aren't in
	// WaitingReview).
	for _, byReview := range []bool{false, true} {
		d := Decide(facts(byReview, false, true))
		if len(d.Starts) != 0 {
			t.Errorf("start approved, review %v: starts %+v, want none", byReview, d.Starts)
		}
		if got, want := holds(d), []string{"start_approved: " + StartApprovedWhy(9, false)}; !slices.Equal(got, want) {
			t.Errorf("start approved, review %v: holds %q, want only %q", byReview, got, want)
		}
	}
}

// #2904: the start_approved hold for a person's pull request leaves out
// "approve it yourself" (the code host won't let its author approve); a
// bot's or an unknown author gets the same words (#3536).
func TestStartApprovedWhyPersonAuthor(t *testing.T) {
	t.Parallel()
	if got := StartApprovedWhy(9, true); strings.Contains(got, "yourself") || !strings.Contains(got, "pick another account for a reviewer on the Agents page") {
		t.Errorf("person: %q", got)
	}
	if got := StartApprovedWhy(9, false); strings.Contains(got, "yourself") || !strings.Contains(got, "pick another account for a reviewer on the Agents page") {
		t.Errorf("not a person: %q", got)
	}
}

// #4245: when the pull request still waits for its second reviewer agent,
// the hold says that, not that the reviewer "gave no new verdict".
func TestDecideAnsweredSecondReviewerWaits(t *testing.T) {
	t.Parallel()
	const head = "f6c720e0aa11bb22cc33dd44ee55ff6677889900"
	answered := ago(105 * time.Minute)
	f := base()
	f.ChangesRequested = []ChangeRequest{{PR: 9, ReviewID: "r1", ReviewAt: ago(135 * time.Minute), Task: "#3", Writer: true, AnsweredAt: answered}}
	f.Starts = triedTwiceThenReviewed(head, 100*time.Minute, 90*time.Minute)
	f.StartApproved = []PRHead{{PR: 9, Head: head, ChangesAsked: true, AnsweredAt: answered, WaitingSince: ago(135 * time.Minute)}}
	f.ApprovedThrough = map[int][]string{9: {"l1"}}
	f.ReviewerLaunchers = []LauncherRef{{ID: "l2", Tier: TierStandard}}
	found := false
	for _, h := range Decide(f).Held {
		if strings.Contains(h.Why, "no new verdict") {
			t.Fatalf("hold %q says the reviewer gave no verdict", h.Why)
		}
		found = found || (h.Reason == HeldChangesAnswered && h.Why == SecondReviewerWhy(9) && strings.Contains(h.Why, "#9 waits for its second reviewer agent"))
	}
	if !found {
		t.Fatal("want the second reviewer hold")
	}
}
