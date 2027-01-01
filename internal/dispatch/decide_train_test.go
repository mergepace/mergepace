package dispatch

import (
	"strings"
	"testing"
	"time"
)

// A pull request Mergepace's merge train left out gets a builder through
// the usual fix rules (#5975): failed alone in the train, a ci_failing
// start naming the check; left out for a conflict, the conflict start for
// its conflict with main (the only one the train's words are put on) names
// the pull request it clashes with. The usual limits hold: none while its
// task is held or a builder is on its way, and one conflict start per head.
func TestDecideTrainLeftOut(t *testing.T) {
	t.Parallel()
	failed := CIFailure{PR: 11, Head: "ccc", Task: "#5", TrainCheck: "unit tests"}
	conflict := Conflict{PR: 12, Head: "ddd", Base: "main", Task: "#6", Train: "conflicts with #9 in the train"}
	cases := []struct {
		name   string
		edit   func(*Facts)
		rule   Rule
		reason []string // in the start's reason; nil: no start
	}{
		{"failed in train starts a ci_failing builder naming the check",
			func(f *Facts) { f.CIFailing = []CIFailure{failed} },
			RuleCIFailing, []string{"#11", "failed when tested together with others", "unit tests failed"}},
		{"a conflict with main the train left out starts a conflict builder naming the other pull request",
			func(f *Facts) { f.Conflicts = []Conflict{conflict} },
			RuleConflict, []string{"#12", "has a merge conflict with `main`", "left out when pull requests were tested together, because it conflicts with #9 in the train", "Merge `main` into its branch"}},
		{"none while its task is held",
			func(f *Facts) {
				c := failed
				c.TaskHeld = true
				f.CIFailing = []CIFailure{c}
			}, "", nil},
		{"none while a builder for it is on its way",
			func(f *Facts) {
				f.CIFailing = []CIFailure{failed}
				f.Starts = []Start{{ID: "s-1", Role: RoleBuilder, Rule: RuleCIFailing, PR: 11, Head: "ccc", Task: "#5", At: ago(time.Minute)}}
			}, "", nil},
		{"no second conflict builder for the same head",
			func(f *Facts) {
				f.Conflicts = []Conflict{conflict}
				f.Starts = []Start{{ID: "s-2", Role: RoleBuilder, Rule: RuleConflict, PR: 12, Head: "ddd", Task: "#6", At: ago(3 * time.Hour), CalledIn: true, Ended: true, ClaimGranted: true}}
			}, "", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := base()
			tc.edit(&f)
			got := Decide(f)
			if tc.reason == nil {
				for _, s := range got.Starts {
					if s.Role == RoleBuilder && (s.PR == 11 || s.PR == 12) {
						t.Fatalf("started %+v, want none", s)
					}
				}
				return
			}
			if len(got.Starts) != 1 || got.Starts[0].Rule != tc.rule {
				t.Fatalf("starts %+v, want one %s", got.Starts, tc.rule)
			}
			for _, w := range tc.reason {
				if !strings.Contains(got.Starts[0].Reason, w) {
					t.Errorf("reason %q doesn't say %q", got.Starts[0].Reason, w)
				}
			}
		})
	}
}
