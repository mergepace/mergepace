package dispatch

import (
	"strings"
	"testing"
	"time"
)

// waited is a rule-5 builder for review r1 on #9 that was told to wait for
// the pace target and ended: it never got a claim (#930).
func waited(at time.Duration) Start {
	return Start{Role: RoleBuilder, Rule: RuleChanges, PR: 9, ReviewID: "r1", Task: "#3", At: ago(at), CalledIn: true, HeldPace: true, Ended: true, LastSeen: ago(at - time.Minute)}
}

func TestDecideChangesToldToWait(t *testing.T) {
	t.Parallel()
	runDecideCases(t, []decideCase{
		{
			name: "two builders told to wait don't hold the review: a builder starts (#930)",
			edit: func(f *Facts) { askChanges(f, waited(5*time.Hour), waited(3*time.Hour)) },
			want: want{rules: []Rule{RuleChanges}, notHeld: []string{"ended without claiming"}},
		},
		{
			name: "two that ended with no claim and no refusal still hold it",
			edit: func(f *Facts) {
				a, b := waited(5*time.Hour), waited(3*time.Hour)
				a.HeldPace, b.HeldPace = false, false
				askChanges(f, a, b)
			},
			want: want{held: []string{"ended without claiming anything"}},
		},
		{
			name: "one told to wait that got its claim later counts as a try",
			edit: func(f *Facts) {
				a := waited(5 * time.Hour)
				a.ClaimGranted = true
				askChanges(f, a, changesBuilder("", 3*time.Hour, 2*time.Hour))
			},
			want: want{held: []string{"2 builders started for #9's requested changes stopped without pushing"}},
		},
		{
			name: "told to wait doesn't use up a try: one try and one wait start again",
			edit: func(f *Facts) {
				askChanges(f, changesBuilder("", 5*time.Hour, 4*time.Hour), waited(3*time.Hour))
			},
			want: want{rules: []Rule{RuleChanges}},
		},
		{
			name: "after 4 told to wait none more starts, and the hold says why",
			edit: func(f *Facts) {
				askChanges(f, waited(9*time.Hour), waited(7*time.Hour), waited(5*time.Hour), waited(3*time.Hour))
			},
			want: want{held: []string{"won't start another by itself", "enough agents were working"}},
		},
	})
}

func TestSendBackToldToWait(t *testing.T) {
	t.Parallel()
	id := "principles:abc123:repo:p1"
	w := func(at time.Duration) Start {
		return Start{Role: RoleBuilder, Rule: RuleChanges, PR: 812, Head: "abc123", ReviewID: id, Task: "#40", At: ago(at), CalledIn: true, HeldPace: true, Ended: true, LastSeen: ago(at - time.Minute)}
	}
	f := sendBackFacts(nil)
	f.Starts = []Start{w(5 * time.Hour), w(3 * time.Hour)}
	if d := Decide(f); len(d.Starts) != 1 {
		t.Errorf("two told to wait: starts %+v held %+v, want one builder", d.Starts, d.Held)
	}
	f.Starts = append(f.Starts, w(2*time.Hour), w(time.Hour+30*time.Minute))
	if d := Decide(f); len(d.Starts) != 0 || !strings.Contains(holdText(d.Held), "4 agents tried to fix the house rules #812 breaks") {
		t.Errorf("four told to wait: starts %+v held %+v, want none and the hold", d.Starts, d.Held)
	}
}

func TestToldToWaitNotAStop(t *testing.T) {
	t.Parallel()
	d := &decider{f: Facts{Starts: []Start{waited(3 * time.Hour), changesBuilder("", 2*time.Hour, time.Hour)}}}
	if got := d.fixerStops(9, "r1"); len(got) != 1 {
		t.Errorf("stops %v, want only the builder that claimed", got)
	}
}
