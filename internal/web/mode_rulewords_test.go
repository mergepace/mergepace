package web

import (
	"testing"

	"github.com/mergepace/mergepace/internal/dispatch"
)

// Every start made for a pull request says why in words, never by the rule's
// own name (#1476).
func TestRuleWordsSayWhy(t *testing.T) {
	t.Parallel()
	for _, r := range []dispatch.Rule{dispatch.RuleReview, dispatch.RuleReviewKind, dispatch.RuleMerge, dispatch.RuleChanges,
		dispatch.RuleCIFailing, dispatch.RuleConflict, dispatch.RuleChecks} {
		if got := ruleWords(r); got == string(r) {
			t.Errorf("%s has no words", r)
		}
	}
	if got := ruleWords(dispatch.RuleReviewKind); got != "to review it for one kind" {
		t.Errorf("review_kind: %q", got)
	}
}
