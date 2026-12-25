package dispatch

import (
	"strings"
	"testing"
	"time"
)

// #228: a pull request Mergepace's own App opened that needs a builder but
// isn't a hand-off Mergepace has on record gets a hold that says so,
// instead of nothing while Today promises a fix "on the next run". Others
// get none; the hold shows even when the day's starts are used up.
func TestNotOwnedPullsAreHeldWithAReason(t *testing.T) {
	t.Parallel()
	runDecideCases(t, []decideCase{
		{
			name: "app pull request no builder may own",
			edit: func(f *Facts) { f.NotOwned = []int{12} },
			want: want{held: []string{"#12 was opened by Mergepace's app"}},
		},
		{
			name: "bot pull request no builder may own (#927)",
			edit: func(f *Facts) { f.NotOwnedBot = []int{12} },
			want: want{held: []string{"#12 was opened by a bot that agents.authors doesn't list"}},
		},
		{
			name: "starts used up still say why",
			edit: func(f *Facts) {
				f.NotOwned = []int{12}
				f.StartsToday, f.Budget = 5, 5
			},
			want: want{held: []string{"#12 was opened by Mergepace's app"}},
		},
		{
			name: "none",
			edit: func(f *Facts) {
				f.ChangesRequested = []ChangeRequest{{PR: 9, ReviewID: "r1", ReviewAt: ago(time.Hour), Task: "#3"}}
			},
			want: want{rules: []Rule{RuleChanges}},
		},
	})
}

func TestNotOwnedWhy(t *testing.T) {
	t.Parallel()
	got := NotOwnedWhy(12)
	for _, w := range []string{"#12", "no builder is started", "A person pushes the fix"} {
		if !strings.Contains(got, w) {
			t.Errorf("%q lacks %q", got, w)
		}
	}
}

func TestNotOwnedBotWhy(t *testing.T) {
	t.Parallel()
	got := NotOwnedBotWhy(12)
	for _, w := range []string{"#12", "no builder may own it", "agents.authors"} {
		if !strings.Contains(got, w) {
			t.Errorf("%q lacks %q", got, w)
		}
	}
}
