package setupcheck

import (
	"time"

	evlog "github.com/mergepace/mergepace/internal/events"
)

// eventsRead is how many of a repository's newest events are looked at.
const eventsRead = evlog.KeepPerRepo

// LogEvents reads the Events facts from Mergepace's events log.
type LogEvents struct {
	Log *evlog.Log
	// StartedBy is who a repository new to Mergepace is started by: the
	// newest change of mode it made says since when (StartedAt).
	StartedBy string
}

var _ Events = LogEvents{}

// fromHost are the events the code host's updates cause (pull requests and
// CI), as opposed to an agent's calls.
var fromHost = map[string]bool{
	evlog.PROpened:   true,
	evlog.PRReopened: true,
	evlog.PRMerged:   true,
	evlog.PRClosed:   true,
	evlog.CIPassed:   true,
	evlog.CIFailed:   true,
	evlog.MergeCheck: true,
}

// LastEvent is the newest event caused by an update from the code host.
func (e LogEvents) LastEvent(repo string) time.Time {
	for _, ev := range e.Log.Recent(repo, eventsRead) { // newest first
		if fromHost[ev.Kind] {
			return ev.At
		}
	}
	return time.Time{}
}

// StartedAt is when Mergepace started with repo, zero when the events kept
// don't say.
func (e LogEvents) StartedAt(repo string) time.Time {
	for _, ev := range e.Log.KeptLonger(repo) { // newest first
		if ev.Kind == evlog.ModeChanged && e.StartedBy != "" && ev.Agent == e.StartedBy {
			return ev.At
		}
	}
	return time.Time{}
}

var _ CIEvents = LogEvents{}

// CIStuck is since when CI hasn't started, once the hold on new work
// lasted its 6 hours (ci_hold_ended) and neither CI moved (ci_passed) nor
// a person pressed "CI is fixed" (ci_fixed) since: zero otherwise. The
// hold's events are read from the events kept longer (evlog.ReadCIHold),
// so the busy kinds don't push the problem off the page.
func (e LogEvents) CIStuck(repo string) time.Time {
	h := evlog.ReadCIHold(e.Log.KeptLonger(repo), e.Log.Recent(repo, eventsRead))
	if !h.Ended || !h.Moved.IsZero() {
		return time.Time{}
	}
	return h.EndedFrom
}

// silentStart is the Detail of a claim_released that Mergepace made for a
// start that stopped calling (route.SilentStartKind; route imports this
// package): not the agent's own call.
const silentStart = "start_silent"

// byAgent are the events an agent's own call causes (claim_released only
// when the agent gave the claim back, not when Mergepace released a silent
// start's claim).
var byAgent = map[string]bool{
	evlog.ClaimGranted:  true,
	evlog.ClaimReleased: true,
	evlog.CanMerge:      true,
	evlog.Approved:      true,
}

// LastAgent is the newest event an agent's call caused (taking or giving
// back a task, a can_merge question or an approval), with the agent's
// name.
func (e LogEvents) LastAgent(repo string) (string, time.Time) {
	for _, ev := range e.Log.Recent(repo, eventsRead) {
		if ev.Agent != "" && byAgent[ev.Kind] && !(ev.Kind == evlog.ClaimReleased && ev.Detail == silentStart) {
			return ev.Agent, ev.At
		}
	}
	return "", time.Time{}
}
