package dispatch

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// StartRunning (#2586): a builder that called in and holds no claim counts
// until IdleGrace after its last call; one holding a claim, a reviewer and
// a start that never called keep CallInWindow; an ended run never counts.
func TestStartRunningIdleGrace(t *testing.T) {
	t.Parallel()
	builder := Start{ID: "s-00000000c1", Role: RoleBuilder, Rule: RuleNewWork, At: ago(30 * time.Minute), CalledIn: true}
	at := func(s Start, last time.Time) Start { s.LastSeen = last; return s }
	for _, c := range []struct {
		name     string
		s        Start
		claiming bool
		want     bool
	}{
		{"builder, no claim, called just within IdleGrace", at(builder, ago(IdleGrace-time.Second)), false, true},
		{"builder, no claim, quiet for IdleGrace", at(builder, ago(IdleGrace)), false, false},
		{"builder holding a claim, quiet for IdleGrace", at(builder, ago(IdleGrace)), true, true},
		{"builder holding a claim, quiet for CallInWindow", at(builder, ago(CallInWindow)), true, false},
		{"reviewer quiet for IdleGrace", Start{Role: RoleReviewer, Rule: RuleReview, At: ago(30 * time.Minute), CalledIn: true, LastSeen: ago(IdleGrace)}, false, true},
		{"builder never called in, started IdleGrace ago", Start{Role: RoleBuilder, Rule: RuleNewWork, At: ago(IdleGrace)}, false, true},
		{"builder never called in, started CallInWindow ago", Start{Role: RoleBuilder, Rule: RuleNewWork, At: ago(CallInWindow)}, false, false},
		{"ended builder holding a claim", Start{Role: RoleBuilder, At: ago(time.Minute), CalledIn: true, LastSeen: now, Ended: true}, true, false},
	} {
		if got := startRunning(c.s, c.claiming, now); got != c.want {
			t.Errorf("%s: running %v, want %v", c.name, got, c.want)
		}
		if !c.claiming {
			if got := StartRunning(c.s, now); got != c.want {
				t.Errorf("%s: StartRunning %v, want %v", c.name, got, c.want)
			}
		}
	}
}

func TestDecideStartFields(t *testing.T) {
	f := base()
	f.WaitingReview = []PRHead{{PR: 7, Head: "aaa"}}
	f.ReadyToMerge = []PRHead{{PR: 8, Head: "bbb"}}
	f.ChangesRequested = []ChangeRequest{{PR: 9, ReviewID: "r1", Task: "#3"}}
	got := Decide(f).Starts
	if len(got) != 3 {
		t.Fatalf("got %d starts, want 3: %+v", len(got), got)
	}
	if s := got[0]; s.PR != 7 || s.Head != "aaa" || s.Role != RoleReviewer {
		t.Errorf("reviewer start = %+v", s)
	}
	if s := got[1]; s.PR != 8 || s.Head != "bbb" || s.Role != RoleBuilder {
		t.Errorf("merger start = %+v", s)
	}
	if s := got[2]; s.PR != 9 || s.ReviewID != "r1" || s.Task != "#3" {
		t.Errorf("changes start = %+v", s)
	}

	f = base()
	f.MainRed = true
	fix := Decide(f).Starts
	if len(fix) != 1 || fix[0].Task != FixMainTask || fix[0].Rule != RuleFixMain {
		t.Errorf("fixer start = %+v, want task %q", fix, FixMainTask)
	}
	if FixMainTask != "mergepace:fix-main" {
		t.Errorf("FixMainTask = %q, want mergepace:fix-main (shared with #60 and #63)", FixMainTask)
	}
}

// A recorded start, fed back in, must stop the same start on the next tick.
func TestDecideRecordedStartsDontRepeat(t *testing.T) {
	f := base()
	f.WaitingReview = []PRHead{{PR: 7, Head: "aaa"}}
	f.ReadyToMerge = []PRHead{{PR: 8, Head: "bbb"}}
	f.ChangesRequested = []ChangeRequest{{PR: 9, ReviewID: "r1", Task: "#3"}}
	f.FreeTask = true
	f.PaceTarget = 10

	first := Decide(f)
	if len(first.Starts) != 3 {
		t.Fatalf("first tick: %d starts, want 3: %+v held %+v", len(first.Starts), first.Starts, first.Held)
	}
	for _, s := range first.Starts {
		f.Starts = append(f.Starts, Start{Role: s.Role, Rule: s.Rule, PR: s.PR, Head: s.Head, ReviewID: s.ReviewID, Task: s.Task, At: f.Now})
	}
	f.StartsToday += len(first.Starts)

	// A minute later, nobody has called in yet.
	f.Now = f.Now.Add(time.Minute)
	second := Decide(f)
	if len(second.Starts) != 0 {
		t.Errorf("second tick started %+v, want nothing", second.Starts)
	}

	// An hour later, everyone called in long ago and nothing merged.
	f.Now = f.Now.Add(time.Hour)
	for i := range f.Starts {
		f.Starts[i].CalledIn = true
		f.Starts[i].LastSeen = now.Add(2 * time.Minute)
		// A builder that tried claimed its task first (#6575).
		f.Starts[i].ClaimGranted = f.Starts[i].Role == RoleBuilder
	}
	// Its reviewer finished without a review, so the head gets one more
	// reviewer (#627); the merge isn't started twice. The fix's builder
	// stopped and the review still stands on the same head, so it pushed
	// nothing: one more builder is tried for that review (#845).
	third := Decide(f)
	var rules []Rule
	for _, s := range third.Starts {
		rules = append(rules, s.Rule)
		f.Starts = append(f.Starts, Start{Role: s.Role, Rule: s.Rule, PR: s.PR, Head: s.Head, ReviewID: s.ReviewID, Task: s.Task, At: f.Now, CalledIn: true, LastSeen: f.Now, ClaimGranted: s.Role == RoleBuilder})
	}
	if !slices.Equal(rules, []Rule{RuleReview, RuleChanges}) {
		t.Errorf("third tick started %+v, want one reviewer and the second try at the fix", third.Starts)
	}

	// Another hour: the second try stopped without a push too. No third
	// builder; the hold says what to do.
	f.Now = f.Now.Add(time.Hour)
	fourth := Decide(f)
	for _, s := range fourth.Starts {
		if s.Rule == RuleChanges {
			t.Errorf("fourth tick started %+v, want no third builder for the review", s)
		}
	}
	if !strings.Contains(holdText(fourth.Held), "2 builders started for #9's requested changes stopped without pushing a fix") {
		t.Errorf("fourth tick held %+v, want the review set aside for a person", fourth.Held)
	}
}

func TestDecideDoesNotChangeFacts(t *testing.T) {
	f := base()
	f.ReadyToMerge = []PRHead{{PR: 8, Head: "bbb"}}
	f.Starts = []Start{{Role: RoleBuilder, Rule: RuleNewWork, At: ago(time.Hour)}}
	Decide(f)
	if len(f.Starts) != 1 || f.StartsToday != 3 {
		t.Errorf("Decide changed its facts: %+v", f.StartFacts)
	}
}

// #1465: a free task held because the pace target is at "Most agents at
// once" is HeldMostAgents, with a sentence that doesn't change as agents
// come and go; held by a target below it, it is normal pacing, uncoded.
func TestDecideMostAgentsHold(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		target    int
		max, work int
		coded     bool
	}{
		{"target at the most", 2, 2, 2, true},
		{"more working than the most", 2, 2, 3, true},
		{"target below the most", 2, 5, 2, false},
		{"the most not known", 2, 0, 2, false},
	} {
		f := base()
		f.Repo = "acme/app"
		f.FreeTask, f.PaceTarget, f.MaxAgents, f.ActiveAgents = true, tc.target, tc.max, tc.work
		d := Decide(f)
		if len(d.Starts) != 0 || len(d.Held) != 1 {
			t.Fatalf("%s: starts %v, held %+v", tc.name, d.Starts, d.Held)
		}
		h := d.Held[0]
		if !tc.coded {
			if h.Reason != HeldWaiting || h.Code != "" || !strings.Contains(h.Why, "Enough agents are working") {
				t.Fatalf("%s: hold %+v, want normal pacing", tc.name, h)
			}
			continue
		}
		want := "acme/app has as many agents working or starting as “Agents at once” allows (2): the free task waits for one of them to finish."
		if h.Reason != HeldMostAgents || h.Code != "" || h.Role != RoleBuilder || h.Why != want {
			t.Fatalf("%s: hold %+v", tc.name, h)
		}
	}
}
