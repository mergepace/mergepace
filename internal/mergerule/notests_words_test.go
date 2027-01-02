package mergerule

import (
	"reflect"
	"strings"
	"testing"
)

// #1805: with no test run on the commit, or its tests stopped, a pull
// request that passing tests would let merge (or ask more of) says to run
// them, never that a person can change the rules. Only Needs changes: the
// rest of the decision is the one it had before.
func TestDecideNoTestsWords(t *testing.T) {
	t.Parallel()

	p := Default()
	base := facts()
	base.Files, base.Lines = []string{"docs/a.md"}, 10
	base.CI = NotPassing
	for _, tc := range []struct{ state, want string }{
		{"none", "No tests have run on this commit. Start them, or add a test run, then ask again."},
		{"stopped", "Its tests were stopped. Run them again."},
	} {
		f := base
		f.CIState = tc.state
		d := p.Decide(f)
		if d.Needs != tc.want || strings.Contains(d.Needs, "change the rules") {
			t.Errorf("%s: needs %q, want %q", tc.state, d.Needs, tc.want)
		}
		if d.Allowed || d.Outcome.Kind != Never {
			t.Errorf("%s: may merge changed: %+v", tc.state, d)
		}
		// An unknown state counts as the strictest: the old words, and
		// otherwise the same decision.
		f.CIState = "unknown"
		old := p.Decide(f)
		if old.Needs != NeedsRuleChange {
			t.Errorf("unknown state: needs %q", old.Needs)
		}
		old.Needs, d.Needs = "", ""
		if !reflect.DeepEqual(old, d) {
			t.Errorf("%s: more than the wording changed:\n %+v\n %+v", tc.state, d, old)
		}
	}
	// Rules that let nothing merge whatever the tests say keep the old
	// sentence.
	never := Policy{Rules: []Rule{testsLine()}, Default: Outcome{Kind: Never}}
	for _, state := range []string{"none", "stopped"} {
		f := base
		f.CIState = state
		if d := never.Decide(f); d.Needs != NeedsRuleChange || d.Allowed || d.Outcome.Kind != Never {
			t.Errorf("never, %s: %+v", state, d)
		}
	}
}

// #1805: across levels the same words come through DecideChain, and an
// empty chain, which lets nothing merge, keeps the old sentence.
func TestDecideChainNoTestsWords(t *testing.T) {
	t.Parallel()

	floor := Policy{Rules: []Rule{testsLine()}, Default: Outcome{Kind: AgentMerges}}
	proj := Policy{Default: Outcome{Kind: AgentMerges}}
	for _, tc := range []struct{ state, want string }{
		{"none", NeedsNoTests},
		{"stopped", NeedsStoppedTests},
	} {
		f := chainFacts(NotPassing)
		f.CIState = tc.state
		d := DecideChain([]Set{{"server", floor, f}, {"project", proj, f}})
		if d.Allowed || !d.WaitsForCI || d.Outcome.Kind != Never || d.Needs != tc.want {
			t.Errorf("%s: %+v", tc.state, d)
		}
	}
	if d := DecideChain(nil); d.Needs != NeedsRuleChange || d.Allowed {
		t.Errorf("empty chain: %+v", d)
	}
}
