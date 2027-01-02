package whoseturn

import "strings"

// A change whose agent gave up reads the same on every page (#1809): the
// workspace's page, Today, Needs you and the change's own page all take
// these lines and these two buttons from here, so no page words it alone.
const (
	// StartAgainAction starts one agent run again for the change.
	StartAgainAction = "Start an agent again"
	// SeeFailingAction opens the failing test.
	SeeFailingAction = "See the failing test"
	// NobodyOnIt is said only when no agent is on the change.
	NobodyOnIt = "Nobody is on it now."
)

// GaveUp is what a page knows about a change whose tests fail and whose
// agent stopped (or never came).
type GaveUp struct {
	// Title is how the page names the change, such as "PR #913".
	Title string
	// Job is the failing check's name ("" when not known); URL its link.
	Job, URL string
	// Failing is how long the tests have failed, such as "2 h 40 min".
	Failing string
	// Tried is how long ago an agent last tried ("" when none did).
	// NeverTried says none did, so the lines say it; a page that doesn't
	// know leaves both out and the lines say nothing about tries.
	Tried      string
	NeverTried bool
	// Planned says a start is planned, and that Mergepace starts an agent
	// for each new commit: the last line then says so instead of nothing.
	Planned bool
}

// Lines are the lines every page shows, in order: the title and "can't
// merge yet"; what fails and when an agent last tried; whose turn it is.
func (g GaveUp) Lines() []string {
	what := "A CI check has been failing"
	if g.Job != "" {
		what = "The CI check " + g.Job + " has been failing"
	}
	fails := what
	if g.Failing != "" {
		fails += " for " + g.Failing
	}
	if g.URL != "" {
		fails += " (" + g.URL + ")"
	}
	fails += "."
	switch {
	case g.Tried != "":
		fails += " An agent last tried " + g.Tried + " ago and stopped without a fix."
	case g.NeverTried:
		fails += " No agent has tried yet."
	}
	last := NobodyOnIt
	if g.Planned && g.NeverTried {
		last += " Mergepace starts one as soon as it may."
	}
	return []string{g.Title + " can't merge yet.", fails, last}
}

// Words is Lines on one line, for a row's details.
func (g GaveUp) Words() string { return strings.Join(g.Lines(), " ") }
