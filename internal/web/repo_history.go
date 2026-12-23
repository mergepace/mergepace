package web

import (
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
)

// A repository's saved history belongs to the repository, not to its name
// (#346; the Report's own fix is report_reusedname.go, #104): after a
// rename a new repository can take the old name, and saved events carry no
// repository ID. An event from before the repository was created can't be
// its own, and the code host gives the creation time with the ID (a rename
// or transfer keeps it). The time is only read from what RepoIDs keeps, so
// a page never waits for it.

// historySince is the earliest time an event can be repo's own. known is
// false while its creation time isn't kept yet (a read of it has started):
// the page then shows no history, as nothing it would show can be told from
// another repository's. A zero since with known: nothing to cut (no way to
// read IDs, or a code host that gives no creation time).
func historySince(ids *github.RepoIDs, repo string) (since time.Time, known bool) {
	if ids == nil {
		return time.Time{}, true
	}
	return ids.Created(repo)
}

// ownEvents keeps the events of evs that are at or after since (all of them
// when since is zero). It returns evs itself when nothing is cut.
func ownEvents(evs []events.Event, since time.Time) []events.Event {
	if since.IsZero() {
		return evs
	}
	out := make([]events.Event, 0, len(evs))
	for _, e := range evs {
		if !e.At.Before(since) {
			out = append(out, e)
		}
	}
	return out
}

// historyReading is what a page says while the repository's creation time
// isn't kept yet.
const historyReading = "Mergepace is still reading when this repository was created, so it shows no history yet. This page checks again in a few seconds."
