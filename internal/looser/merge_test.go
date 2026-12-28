package looser

import (
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/mergerule"
)

// The question before looser merge rules says what will merge with less, in
// one sentence, for each ready-made choice and for rules of a team's own.
func TestMerge(t *testing.T) {
	t.Parallel()
	preset := func(name string) mergerule.Policy { p, _ := mergerule.Preset(name); return p }
	people := func(n int) mergerule.Outcome { return mergerule.Outcome{Kind: mergerule.People, People: n} }
	reviewer, agent := mergerule.Outcome{Kind: mergerule.ReviewerAgent}, mergerule.Outcome{Kind: mergerule.AgentMerges}
	answers := func(merge string, rest, risky mergerule.Outcome) mergerule.Policy {
		return mergerule.Answers{AgentsMerge: merge, Rest: rest, Risky: risky, RiskyFiles: []string{mergerule.RiskyMarker}}.Lines()
	}
	own := func(def mergerule.Outcome) mergerule.Policy {
		return mergerule.Policy{Rules: []mergerule.Rule{{Name: "Ours", When: mergerule.Cond{MaxLines: 7}, Then: people(3)}}, Default: def}
	}
	for name, c := range map[string]struct {
		was, now mergerule.Policy
		says, do string
	}{
		"careful to fast":   {preset("only_docs"), preset("tests_pass"), "Most changes will merge with nobody reading them.", "Let agents merge"},
		"people to small":   {preset("people_approve"), preset("small_changes"), "Small changes will merge with nobody reading them.", "Let agents merge"},
		"people to careful": {preset("people_approve"), preset("only_docs"), "Changes to docs will merge with nobody reading them.", "Let agents merge"},
		"people to agents":  {answers(mergerule.MergeNothing, people(1), people(1)), answers(mergerule.MergeNothing, reviewer, people(1)), "Most changes will merge after an agent reads them, not a person.", "Let agents approve"},
		"two to one":        {answers(mergerule.MergeNothing, people(2), people(2)), answers(mergerule.MergeNothing, people(1), people(2)), "Most changes will merge with fewer approvals.", "Ask for fewer"},
		"risky":             {answers(mergerule.MergeSmall, reviewer, people(1)), answers(mergerule.MergeSmall, reviewer, reviewer), "Changes to risky files will merge after an agent reads them, not a person.", "Let agents approve"},
		"their own":         {own(reviewer), own(agent), "Most changes will merge with nobody reading them.", "Let agents merge"},
		"something else":    {preset("only_docs"), preset("only_docs"), Of("merge").Says, Of("merge").Do},
	} {
		q := Merge(c.was, c.now)
		if q.Says != c.says || q.Do != c.do || q.Keep == "" || len(strings.Fields(q.Says)) > MaxWords {
			t.Errorf("%s: %+v, want %q and %q", name, q, c.says, c.do)
		}
	}
}
