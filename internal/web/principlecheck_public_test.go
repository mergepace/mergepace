package web

import (
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/checkmsg"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/message"
	"github.com/mergepace/mergepace/internal/principles"
)

func orgRule(title, result string) principleResult {
	return principleResult{
		Rule:   agentrules.Rule{Title: title, Principle: agentrules.Principle{ID: "org:p1", CheckedBy: agentrules.ByRule, WhenFails: agentrules.BlockMerge}, From: agentrules.From{Level: agentrules.LevelOrganization, Name: "fabrikam"}},
		Result: principles.Result{Outcome: principles.Outcome(result), Reason: "secret reason"},
	}
}

// On a public repository, organization and project principles show only
// as a count per level, with no titles or reasons; the repository's own
// show as on any other. A private one shows them all.
func TestPrinciplesPublicShowCounts(t *testing.T) {
	t.Parallel()
	own := principleResult{Rule: agentrules.Rule{Title: "Small pull requests", Principle: agentrules.Principle{ID: "repo:p1", CheckedBy: agentrules.ByRule, WhenFails: agentrules.Warn},
		From: agentrules.From{Level: agentrules.LevelRepository}}, Result: principles.Result{Outcome: principles.Pass}}
	lines := []principleResult{orgRule("Hidden one", "pass"), own, orgRule("Hidden two", "fail"), orgRule("Hidden three", "not_touched")}
	text := principleText(principleReport{Lines: lines, Public: true})
	if !strings.Contains(text, "- 3 principles from organization fabrikam: 2 pass, 1 fails") || !strings.Contains(text, "- ✓ Small pull requests") ||
		strings.Contains(text, "Hidden") || strings.Contains(text, "secret reason") {
		t.Fatalf("public:\n%s", text)
	}
	d := checkDraft{Check: checkmsg.Check{Status: "completed", Conclusion: "success", Message: message.Message{State: message.Ready}}}
	ans := mergeAnswer{Decision: mergerule.Decision{Allowed: true}}
	applyPrinciples(&d, &ans, principleReport{Lines: lines, Public: true})
	if body := message.Check(d.Message).Body; d.Conclusion != "failure" || d.Message.Title() != "Blocked: fails a principle" || strings.Contains(body, "Hidden") || strings.Contains(body, "secret") || ans.Allowed {
		t.Fatalf("public failing: %q %q allowed %v\n%s", d.Conclusion, d.Message.Title(), ans.Allowed, body)
	}
	if text := principleText(principleReport{Lines: lines}); !strings.Contains(text, "- ✗ Hidden two: secret reason") || strings.Contains(text, "from organization") {
		t.Fatalf("private:\n%s", text)
	}
}

// A decision that lets Mergepace merge doesn't once a Block-merge
// principle fails, or the principles can't be read; a failing Warn keeps
// it.
func TestApplyPrinciplesHolds(t *testing.T) {
	t.Parallel()
	warn := principleResult{Rule: agentrules.Rule{Title: "Small", Principle: agentrules.Principle{CheckedBy: agentrules.ByRule, WhenFails: agentrules.Warn}},
		Result: principles.Result{Outcome: principles.Fail, Reason: "812 lines (most 400)"}}
	block := warn
	block.Rule.Title, block.Rule.WhenFails = "Tests with code", agentrules.SendBack
	for name, c := range map[string]struct {
		rep           principleReport
		status, title string
		allowed       bool
	}{
		"warn":      {principleReport{Lines: []principleResult{warn}}, "completed", "Ready to merge", true},
		"send back": {principleReport{Lines: []principleResult{warn, block}}, "completed", "Blocked: fails “Tests with code”", false},
		"unread":    {principleReport{Unread: true}, "in_progress", "Can't tell: the rules for agents couldn't be read", false},
	} {
		d := checkDraft{Check: checkmsg.Check{Status: "completed", Conclusion: "success",
			Message: message.Message{State: message.Ready, Why: "Reason.", Next: "Nothing to do.", Detail: []string{"Rule: “Everything else”."}}}}
		ans := mergeAnswer{Decision: mergerule.Decision{Allowed: true}, MergeWith: "merge abc"}
		applyPrinciples(&d, &ans, c.rep)
		if d.Status != c.status || d.Message.Title() != c.title || ans.Allowed != c.allowed || (ans.MergeWith == "") == c.allowed {
			t.Errorf("%s: %s %q allowed %v merge_with %q", name, d.Status, d.Message.Title(), ans.Allowed, ans.MergeWith)
		}
		// The principles go into the fold for engineers, after the rule.
		if n := len(d.Message.Detail); n != 2 || !(strings.HasPrefix(d.Message.Detail[1], "**Principles:**") || (c.rep.Unread && strings.HasPrefix(d.Message.Detail[1], "**Rules for agents:**"))) {
			t.Errorf("%s: fold %q", name, d.Message.Detail)
		}
	}
}

// What can't be read for one check fails that check (fail closed): line
// counts past the files read fail max_lines, unread code and test patterns
// fail code_without_tests, and a principle with no check fails.
func TestEvaluatePrincipleFailsClosed(t *testing.T) {
	t.Parallel()
	files := principles.Input{Files: []principles.File{{Path: "a.go", Additions: 1}}}
	rule := func(c *principles.Check) agentrules.Rule {
		return agentrules.Rule{Principle: agentrules.Principle{CheckedBy: agentrules.ByRule, Check: c}}
	}
	if r := evaluatePrinciple(rule(&principles.Check{Kind: principles.MaxLines, Max: 10}), principleIn{Input: files}); r.Outcome != principles.Pass {
		t.Fatalf("max_lines read: %+v", r)
	}
	if r := evaluatePrinciple(rule(&principles.Check{Kind: principles.MaxLines, Max: 10}), principleIn{Input: files, linesUnknown: true}); r.Outcome != principles.Fail {
		t.Fatalf("max_lines unknown: %+v", r)
	}
	tests := &principles.Check{Kind: principles.CodeWithoutTests, Pairs: []principles.Pair{{Code: "**/*.go", Test: "**/*_test.go"}}}
	if r := evaluatePrinciple(rule(tests), principleIn{Input: files, foundUnread: true}); r.Outcome != principles.Fail {
		t.Fatalf("code_without_tests unread: %+v", r)
	}
	if r := evaluatePrinciple(rule(nil), principleIn{Input: files}); r.Outcome != principles.Fail {
		t.Fatalf("no check: %+v", r)
	}
}

func TestUnreadRulesTitle(t *testing.T) {
	t.Parallel()
	d := checkDraft{Check: checkmsg.Check{Status: "completed", Conclusion: "success", Message: message.Message{State: message.Ready}}}
	ans := mergeAnswer{Decision: mergerule.Decision{Allowed: true}}
	applyPrinciples(&d, &ans, principleReport{Unread: true})
	if d.Message.Title() != "Can't tell: the rules for agents couldn't be read" || strings.Contains(d.Message.Title(), "principles") || ans.Allowed {
		t.Fatalf("title %q allowed %v", d.Message.Title(), ans.Allowed)
	}
}
