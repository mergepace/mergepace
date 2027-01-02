package mergerule

import (
	"strings"
	"testing"
)

// A folder with a space in its name can have its own rule, in every list of
// file patterns, and the rule covers that folder alone.
func TestPatternWithASpace(t *testing.T) {
	t.Parallel()
	p := Policy{
		Rules:        []Rule{{Name: "Mine", When: Cond{Touches: []string{"My Docs/**", "src/Our Code/*.go"}}, Then: Outcome{Kind: Never}}},
		Default:      Outcome{Kind: AgentMerges},
		NeedsNoTests: []string{"Old notes/**"},
	}
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	if why := riskyFilesProblem([]string{RiskyMarker, "My Keys/**"}); why != "" {
		t.Errorf("risky files: %q", why)
	}
	for file, kind := range map[string]string{"My Docs/a b.md": Never, "My/a.md": AgentMerges, "Docs/a.md": AgentMerges, "My Docs 2/a.md": AgentMerges} {
		if d := p.Decide(Facts{Files: []string{file}, CI: Passing}); d.Outcome.Kind != kind {
			t.Errorf("%s: %s (%s), want %s", file, d.Outcome.Kind, d.Why, kind)
		}
	}
}

// Several patterns with only spaces between them are refused in every list:
// read as one they would cover nothing.
func TestSeveralPatternsInOneAreRefused(t *testing.T) {
	t.Parallel()
	for _, g := range []string{"a/** b/**", "docs/ src/**", "*.go *.ts", "a/**,b/**", "a\nb", " a/**", "a/** "} {
		p := Policy{Rules: []Rule{{When: Cond{Touches: []string{g}}, Then: Outcome{Kind: Never}}}, Default: Outcome{Kind: AgentMerges}}
		only := Policy{Rules: []Rule{{When: Cond{OnlyIn: []string{g}}, Then: Outcome{Kind: AgentMerges}}}, Default: Outcome{Kind: Never}}
		free := Policy{Default: Outcome{Kind: AgentMerges}, NeedsNoTests: []string{g}}
		for name, p := range map[string]Policy{"touches": p, "only in": only, "needs no tests": free} {
			if p.Validate() == nil || p.ValidateSaved() == nil {
				t.Errorf("%s: %q was accepted", name, g)
			}
		}
		if why := riskyFilesProblem([]string{g}); why == "" || !strings.Contains("WR", why[:1]) {
			t.Errorf("risky files: %q says %q", g, why)
		}
	}
}
