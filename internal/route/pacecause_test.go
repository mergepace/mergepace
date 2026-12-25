package route

import "testing"

// The saved reason is the cause when one is known, and each one that means
// "no place" is told apart from a task that didn't fit.
func TestEmptyWhyAndNoPlace(t *testing.T) {
	t.Parallel()
	tests := []struct {
		res     Result
		why     string
		noPlace bool
	}{
		{Result{Why: PaceReached}, PaceReached, true},
		{Result{Why: PaceReached, Cause: CauseOpenLimit}, "open_limit", true},
		{Result{Why: PaceReached, Cause: CauseFixPlace}, "fix_place", true},
		{Result{Why: PaceReached, Cause: CauseMostAgents}, "most_agents", true},
		{Result{Why: NoFreeTask}, NoFreeTask, false},
		{Result{}, "", false},
	}
	for _, tc := range tests {
		if got := tc.res.EmptyWhy(); got != tc.why || NoPlace(got) != tc.noPlace {
			t.Errorf("%+v: why %q, no place %v; want %q, %v", tc.res, got, NoPlace(got), tc.why, tc.noPlace)
		}
	}
}
