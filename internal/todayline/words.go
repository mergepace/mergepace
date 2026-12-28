package todayline

import "strconv"

// HeadIn is what the line's heading is worked out from.
type HeadIn struct {
	Changes Changes
	MainRed bool
	Paused  bool
	// Unread: the pull requests couldn't be read, so nothing is claimed
	// about them. NoAgent: no agent can start, and none comes by itself.
	// ByHand: none can start, but one a person starts asks for work here.
	Unread, NoAgent, ByHand bool
	// Land is the label a pull request with no task merges by, "" while none
	// does: then nothing waits for an agent.
	Land string
	// Waiting is how many tasks haven't started; Next is the page's own
	// sentence for what happens next, and LastAsked when an agent last
	// asked for work ("1 hour ago"), "" for either when not known.
	Waiting         int
	Next, LastAsked string
}

const nothingMoves = "Nothing is moving right now"

// Heading is the line's heading and, when nothing moves, why; add says the
// next step is to add a task.
func Heading(in HeadIn) (title, text string, add bool) {
	switch {
	case in.Unread:
		return "Changes on the way to main", "Mergepace couldn't read them just now. It tries again by itself.", false
	case in.Paused:
		if in.Changes.Active > 0 {
			return "Paused", "Nothing new starts or merges. Agents at work stop at their next step.", false
		}
		return "Paused", "Nothing merges or starts until someone resumes it.", false
	case in.MainRed && in.Changes.Held > 0:
		if in.Changes.Held == 1 {
			return "1 change waits for the fix", "", false
		}
		return strconv.Itoa(in.Changes.Held) + " changes wait for the fix", "", false
	case in.Changes.Moving > 0:
		if in.Changes.Count() == 1 {
			return "1 change on the way to main", "", false
		}
		return strconv.Itoa(in.Changes.Count()) + " changes on the way to main", "", false
	case in.Changes.NeedsYou == 1:
		return "1 change waits for you", "", false
	case in.Changes.NeedsYou > 1:
		return strconv.Itoa(in.Changes.NeedsYou) + " changes wait for you", "", false
	case in.NoAgent && in.Land != "":
		return nothingMoves, "It starts here when a pull request gets the label " + in.Land + ".", false
	case in.NoAgent && in.Waiting > 0:
		return nothingMoves, "Tasks wait for an agent.", false
	case in.NoAgent:
		return nothingMoves, "It starts here when an agent takes its first task.", false
	case in.Waiting > 0:
		if in.Next == "" {
			return nothingMoves, "Tasks wait to start.", false
		}
		return nothingMoves, in.Next, false
	}
	text = "Add a task and an agent starts on it."
	if in.ByHand {
		text = "Add a task, and the next agent you start gets it."
	}
	if in.LastAsked != "" {
		text += " An agent last asked for work " + in.LastAsked + "."
	}
	return nothingMoves, text, true
}
