package web

import (
	"testing"
)

// #3354: each setting under Rules › More is a fold whose summary line says its
// value, so nobody opens a fold to find out. Settings are saved by the same
// handlers as before (their tests are unchanged).

// A problem in the form opens the folds so it is seen.
func TestRulesMoreOpenWhenFormNeedsALook(t *testing.T) {
	t.Parallel()

	if (settingsForm{}).MoreOpen() {
		t.Error("an untouched form opens the folds")
	}
	for name, f := range map[string]settingsForm{
		"problem": {Problem: "x"}, "bar problem": {BarProblem: "x"}, "looser": {Looser: []string{"Looser: x"}},
	} {
		if !f.MoreOpen() {
			t.Errorf("%s does not open the folds", name)
		}
	}
}
