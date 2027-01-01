package dispatch

import (
	"strings"
	"testing"
	"time"
)

// Send back (#3471): a head failing a principle set to Send back gets one
// builder through rule 5, recorded against the head and the principles; no
// second one while it is on its way; and after "Most review rounds" a hold
// a person sees instead.

var testsWithCode = FailedPrinciple{ID: "repo:p1", Title: "Tests with code", Why: "Code changed without tests (internal/web/foo.go)"}

func sendBackFacts(edit func(*SendBack)) Facts {
	f := base()
	b := SendBack{PR: 812, Head: "abc123", Task: "#40", Tier: TierStrong, Failing: []FailedPrinciple{testsWithCode}, MaxRounds: 3}
	if edit != nil {
		edit(&b)
	}
	f.SendBack = []SendBack{b}
	f.LauncherTiers = map[Role]map[Tier]int{RoleBuilder: {TierStrong: 1}, RoleReviewer: {TierStandard: 1}}
	return f
}

func TestSendBackStartsOneBuilder(t *testing.T) {
	t.Parallel()
	d := Decide(sendBackFacts(nil))
	if len(d.Starts) != 1 {
		t.Fatalf("starts %+v held %+v, want one builder", d.Starts, d.Held)
	}
	s := d.Starts[0]
	if s.Role != RoleBuilder || s.Rule != RuleChanges || s.PR != 812 || s.Task != "#40" || s.Head != "abc123" || s.Tier != TierStrong {
		t.Errorf("start %+v, want a strong builder on #812's task through rule 5", s)
	}
	if s.ReviewID != "principles:abc123:repo:p1" {
		t.Errorf("review ID %q, want the head and the principle", s.ReviewID)
	}
	for _, w := range []string{"#812", "acme/app", "Send back", "Tests with code", "internal/web/foo.go", "can_merge"} {
		if !strings.Contains(s.Reason, w) {
			t.Errorf("reason %q doesn't say %q", s.Reason, w)
		}
	}
}

func TestSendBackOneBuilderForSeveralPrinciples(t *testing.T) {
	t.Parallel()
	f := sendBackFacts(func(b *SendBack) {
		b.Failing = append(b.Failing, FailedPrinciple{ID: "repo:p2", Title: "No secrets", Why: "A secret-looking text added in a.go:3"})
	})
	d := Decide(f)
	if len(d.Starts) != 1 || d.Starts[0].ReviewID != "principles:abc123:repo:p1,repo:p2" || !strings.Contains(d.Starts[0].Reason, "(and 1 more)") {
		t.Fatalf("starts %+v, want one builder for both principles", d.Starts)
	}
}

func TestSendBackNoDuplicates(t *testing.T) {
	t.Parallel()
	id := SendBackID("abc123", []FailedPrinciple{testsWithCode})
	// A builder for the same head and principle is on its way.
	f := sendBackFacts(nil)
	f.Starts = []Start{{ID: "s-1", Role: RoleBuilder, Rule: RuleChanges, PR: 812, Head: "abc123", ReviewID: id, At: ago(2 * time.Minute)}}
	d := Decide(f)
	if len(d.Starts) != 0 || !heldSays(d, "already on its way") {
		t.Fatalf("starts %+v held %+v, want none while its builder is on its way", d.Starts, d.Held)
	}
	// It ended without a fix: tried again once, then a person.
	f.Starts[0].Ended, f.Starts[0].CalledIn, f.Starts[0].At = true, true, ago(time.Hour)
	if d := Decide(f); len(d.Starts) != 1 || d.Starts[0].ReviewID != id {
		t.Fatalf("starts %+v, want the same round tried again", d.Starts)
	}
	f.Starts = append(f.Starts, Start{ID: "s-2", Role: RoleBuilder, Rule: RuleChanges, PR: 812, ReviewID: id, At: ago(30 * time.Minute), CalledIn: true, ClaimGranted: true, Ended: true})
	d = Decide(f)
	if len(d.Starts) != 0 || !heldReason(d, HeldChangesNotFixed, 812) {
		t.Fatalf("starts %+v held %+v, want changes_not_fixed after %d tries", d.Starts, d.Held, ChangesTries)
	}
	// Two pull requests failing in one run: one start per run, as rule 5.
	f = sendBackFacts(nil)
	f.SendBack = append(f.SendBack, SendBack{PR: 813, Head: "def", Task: "#41", Failing: []FailedPrinciple{testsWithCode}, MaxRounds: 3})
	if d := Decide(f); len(d.Starts) != 1 || d.Starts[0].PR != 812 {
		t.Fatalf("starts %+v, want one builder this run", d.Starts)
	}
}

func TestSendBackLeavesAReviewToItsBuilder(t *testing.T) {
	t.Parallel()
	f := sendBackFacts(nil)
	f.ChangesRequested = []ChangeRequest{{PR: 812, ReviewID: "r1", Task: "#40"}}
	d := Decide(f)
	if len(d.Starts) != 1 || d.Starts[0].ReviewID != "r1" {
		t.Fatalf("starts %+v, want only the review's builder", d.Starts)
	}
}

func TestSendBackRoundCap(t *testing.T) {
	t.Parallel()
	// Three earlier heads were sent back (one read from before the
	// dispatcher's window, two from its starts); this one fails too.
	f := sendBackFacts(func(b *SendBack) { b.Earlier = []string{"principles:h1:repo:p1"} })
	f.Starts = []Start{
		{ID: "s-1", Role: RoleBuilder, Rule: RuleChanges, PR: 812, ReviewID: "principles:h2:repo:p1", At: ago(3 * time.Hour), CalledIn: true, ClaimGranted: true, Ended: true},
		{ID: "s-2", Role: RoleBuilder, Rule: RuleChanges, PR: 812, ReviewID: "principles:h3:repo:p1,repo:p9", At: ago(2 * time.Hour), CalledIn: true, ClaimGranted: true, Ended: true},
		// Refused its claim: it never tried, so it isn't a round.
		{ID: "s-3", Role: RoleBuilder, Rule: RuleChanges, PR: 812, ReviewID: "principles:h4:repo:p1", At: ago(time.Hour), HeldBy: 700},
		// A review's builder on the same pull request isn't a send back.
		{ID: "s-4", Role: RoleBuilder, Rule: RuleChanges, PR: 812, ReviewID: "r9", At: ago(time.Hour), CalledIn: true, ClaimGranted: true, Ended: true},
	}
	d := Decide(f)
	if len(d.Starts) != 0 {
		t.Fatalf("starts %+v, want none after 3 rounds", d.Starts)
	}
	var h Hold
	for _, x := range d.Held {
		if x.Reason == HeldSendBackRounds {
			h = x
		}
	}
	if h.PR != 812 || h.Task != "#40" || h.Code != "" || h.Why != "Tests with code failed 4 times on #812." {
		t.Fatalf("hold %+v, want send_back_rounds for #812 saying how often it failed", h)
	}
	// Below the cap it is sent back again.
	f.SendBack[0].MaxRounds = 4
	if d := Decide(f); len(d.Starts) != 1 {
		t.Fatalf("starts %+v held %+v, want the fourth round under a cap of 4", d.Starts, d.Held)
	}
	// A cap below 1 counts as 1.
	g := sendBackFacts(func(b *SendBack) { b.MaxRounds = 0; b.Earlier = []string{"principles:h1:repo:p1"} })
	if d := Decide(g); len(d.Starts) != 0 || !heldReason(d, HeldSendBackRounds, 812) {
		t.Fatalf("starts %+v held %+v, want the cap at 1", d.Starts, d.Held)
	}
}

func TestSendBackRoundsUnreadStartsNothing(t *testing.T) {
	t.Parallel()
	d := Decide(sendBackFacts(func(b *SendBack) { b.EarlierUnread = true }))
	if len(d.Starts) != 0 || !heldSays(d, "couldn't read how many times #812 was sent back") {
		t.Fatalf("starts %+v held %+v, want none while the rounds can't be read", d.Starts, d.Held)
	}
}

func TestSendBackNamesAHiddenPrincipleByItsLevel(t *testing.T) {
	t.Parallel()
	hidden := FailedPrinciple{ID: "org:p1", Level: "organization acme"}
	d := Decide(sendBackFacts(func(b *SendBack) { b.Failing = []FailedPrinciple{hidden} }))
	if len(d.Starts) != 1 || !strings.Contains(d.Starts[0].Reason, "A principle from organization acme") {
		t.Fatalf("starts %+v, want the principle named by its level", d.Starts)
	}
	if got := SendBackRoundsWhy(hidden, 3, 0, 812); got != "A principle from organization acme failed 3 times on #812." {
		t.Errorf("why %q", got)
	}
	if got := SendBackRoundsWhy(testsWithCode, 3, 2, 812); got != "Tests with code failed 3 times on #812, with 2 more principles." {
		t.Errorf("why %q", got)
	}
}

func TestSendBackWaitsForAnAnswerAndMain(t *testing.T) {
	t.Parallel()
	f := sendBackFacts(nil)
	f.QuestionLabel, f.Asked = "needs-answer", map[string]bool{"#40": true}
	if d := Decide(f); len(d.Starts) != 0 || !heldReason(d, HeldOpenQuestion, 812) {
		t.Fatalf("starts %+v held %+v, want none while its task waits for an answer", d.Starts, d.Held)
	}
	f = sendBackFacts(func(b *SendBack) { b.TaskHeld = true })
	if d := Decide(f); len(d.Starts) != 0 {
		t.Fatalf("starts %+v, want none while its task is held", d.Starts)
	}
	// A red main stops merges, not work (#3939): the pull request is
	// still sent back.
	f = sendBackFacts(nil)
	f.MainRed = true
	f.FixMainHeld = true
	if d := Decide(f); len(d.Starts) != 1 || d.Starts[0].PR != 812 {
		t.Fatalf("starts %+v while main is broken, want the send-back builder for #812", d.Starts)
	}
}

func heldSays(d Decision, s string) bool {
	for _, h := range d.Held {
		if strings.Contains(h.Why, s) {
			return true
		}
	}
	return false
}

func heldReason(d Decision, code HoldCode, pr int) bool {
	for _, h := range d.Held {
		if h.Reason == code && h.PR == pr {
			return true
		}
	}
	return false
}
