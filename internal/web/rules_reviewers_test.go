package web

import (
	"testing"

	"github.com/mergepace/mergepace/internal/mergerule"
)

// riskyReviewerRules are the "A reviewer agent checks" rules with 1
// reviewer agent on risky files and open security alerts (#5635).
func riskyReviewerRules() mergerule.Policy {
	reviewer := mergerule.Outcome{Kind: mergerule.ReviewerAgent}
	return mergerule.Answers{AgentsMerge: mergerule.MergeOnlyDocs, Rest: reviewer, Risky: reviewer,
		RiskyFiles: []string{mergerule.RiskyMarker}}.Lines()
}

// #5635: a change of only what risky files get reads in What's on now's
// words, on the Saved line and in Recent changes; any other change of the
// lines doesn't pass for one.
func TestRiskyChangeText(t *testing.T) {
	t.Parallel()
	one := riskyReviewerRules()
	two, _ := riskyTwoReviewers(one)
	if got, only := riskyChangeText(two, one); !only || got != "Risky files and open security alerts: 2 reviewer agents → 1 reviewer agent" {
		t.Fatalf("2 → 1: %q %v", got, only)
	}
	if got, _ := riskyChangeText(one, one); got != "" {
		t.Fatalf("same: %q", got)
	}
	people, _ := mergerule.Preset("people_approve")
	if got, only := riskyChangeText(two, people); only || got != "Risky files and open security alerts: 2 reviewer agents → 1 person approves" {
		t.Fatalf("more than risky files: %q %v", got, only)
	}
	if got, _ := riskyChangeText(nil, one); got != "" {
		t.Fatalf("not set: %q", got)
	}
}
