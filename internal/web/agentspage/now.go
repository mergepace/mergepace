package agentspage

import (
	"strings"

	"github.com/mergepace/mergepace/internal/wording"
)

// NowIn is what the first block of the page, "Now", is worked out from: the
// saved facts Today reads, so both pages count the same agents.
type NowIn struct {
	// Agents is how many agents are working now (Today's number).
	Agents int
	// Last is the agent that last asked for work here and LastAgo when, in
	// words; both "" when none is known.
	Last, LastAgo string
	// Read: the connections could be read. Connected is how many there are
	// and Paused how many of them are paused.
	Read              bool
	Connected, Paused int
}

// Now is the first block of the page.
type Now struct {
	// Title says who works: "Nobody is working" or "2 agents working".
	Title string
	// Line is what goes under it: who was last here and how the connections
	// are, "" when there is nothing to add.
	Line string
}

// Block says who is at work and how the connections are.
func (in NowIn) Block() Now {
	var n Now
	var parts []string
	if in.Agents > 0 {
		n.Title = wording.Count(in.Agents, "agent", "agents") + " working"
	} else {
		n.Title = "Nobody is working"
		if in.Last != "" && in.LastAgo != "" {
			parts = append(parts, "Last: "+in.Last+", "+in.LastAgo+".")
		}
	}
	if s := in.connections(); s != "" {
		parts = append(parts, s)
	}
	n.Line = strings.Join(parts, " ")
	return n
}

// connections says how many connections there are and whether they are on.
func (in NowIn) connections() string {
	if !in.Read || in.Connected == 0 {
		return ""
	}
	s := wording.Count(in.Connected, "connection", "connections") + ", "
	switch on := in.Connected - in.Paused; {
	case in.Paused == 0 && in.Connected == 1:
		return s + "on."
	case in.Paused == 0 && in.Connected == 2:
		return s + "both on."
	case in.Paused == 0:
		return s + "all on."
	case on == 0 && in.Connected == 2:
		return s + "both paused."
	case on == 0:
		return s + "all paused."
	default:
		return s + wording.Count(in.Paused, "paused", "paused") + "."
	}
}

// OffJobs says what the fold of jobs that are off is called, "" when none
// is.
func OffJobs(n int) string {
	if n == 0 {
		return ""
	}
	return wording.Count(n, "more job", "more jobs") + " you can turn on"
}

// IsOff reports whether row, of feature id, is a job that is off: the page
// folds it away.
func IsOff(id, value string) bool {
	_, job := Job(id)
	return job && value == "Off"
}
