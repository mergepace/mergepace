package stats

import "time"

// TimeToFirstMerge is how long a repository took from its first run (the
// onboarding step "code": Mergepace was installed) to its first merged
// agent pull request (the step "first_merge"). It is counted only when the
// first run came before the merge: a repository set up before the first
// run existed has a first merge with no first run near it, and a figure
// for it would be wrong. ok is false when either time is unknown (zero) or
// the first run isn't before the merge, so the Report leaves the line out
// rather than show 0 or "unknown".
//
// The "code" step is also recorded when someone opens Setup for a repository
// whose first run was already done, so it alone doesn't prove a first run
// happened. A first task taken (taken, the step "task_taken") between the
// two does: it is only recorded while the first run is open. Without one,
// the figure isn't counted.
func TimeToFirstMerge(code, taken, firstMerge time.Time) (d time.Duration, ok bool) {
	if code.IsZero() || taken.IsZero() || firstMerge.IsZero() || taken.Before(code) || taken.After(firstMerge) || !code.Before(firstMerge) {
		return 0, false
	}
	return firstMerge.Sub(code), true
}

// FirstMergeLine words the figure for the Report ("First agent pull request
// merged 2.2 h after Mergepace was set up."), or "" when it isn't counted.
func FirstMergeLine(code, taken, firstMerge time.Time) string {
	d, ok := TimeToFirstMerge(code, taken, firstMerge)
	if !ok {
		return ""
	}
	return "First agent pull request merged " + Duration(d) + " after Mergepace was set up."
}
