package route

import "cmp"

// An agent told to wait for a place gets one code, PaceReached: what it does
// next is the same. Why there was no place differs, and so does what would
// have avoided the start, so the answer also says which it was (Result.Cause)
// for Mergepace's own records. Short, plain codes: they go in the start_empty
// event (events.StartEmptyDetailFor).
const (
	// CauseOpenLimit: as many agent pull requests are open as can land.
	CauseOpenLimit = "open_limit"
	// CauseFixPlace: the last place is kept for a fix for an open pull
	// request, started or waiting.
	CauseFixPlace = "fix_place"
	// CauseMostAgents: "Most agents at once" is reached.
	CauseMostAgents = "most_agents"
)

// EmptyWhy is the code saved for a start that got no task: what kept the
// place from it (Cause) when known, else Why.
func (r Result) EmptyWhy() string { return cmp.Or(r.Cause, r.Why) }

// NoPlace reports whether why, a saved EmptyWhy, says there was no place for
// one more agent: nothing is wrong with the tasks.
func NoPlace(why string) bool {
	switch why {
	case PaceReached, CauseOpenLimit, CauseFixPlace, CauseMostAgents:
		return true
	}
	return false
}
