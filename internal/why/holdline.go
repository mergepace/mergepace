package why

import "fmt"

// HoldLine is the one short line a card or banner shows for a start held by
// a limit, in the words of docs/design/messages ("Work": state word, then
// the numbers). code is the dispatcher's hold code and limit the setting's
// value (0 when not known: the numbers are then left out). "" for a code
// that has no short line, so the caller keeps its own words.
func HoldLine(code string, limit int) string {
	switch code {
	case heldMostAgents:
		return waitingFor("a free agent", limit)
	case heldReviewParallel:
		return waitingFor("a free reviewer", limit)
	}
	return ""
}

const (
	heldMostAgents     = "most_agents"
	heldReviewParallel = "review_parallel"
)

func waitingFor(what string, limit int) string {
	if limit <= 0 {
		return "Waiting for " + what + ": all of them are working."
	}
	return fmt.Sprintf("Waiting for %s: %d of %d are working.", what, limit, limit)
}
