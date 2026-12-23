package events

import "time"

// Since keeps the events of evs that are at or after since (all of them when
// since is zero). It returns evs itself when nothing is cut. A repository's
// events from before it was created can't be its own (a new repository can
// take an old one's name), so pages cut at the creation time.
func Since(evs []Event, since time.Time) []Event {
	if since.IsZero() {
		return evs
	}
	out := make([]Event, 0, len(evs))
	for _, e := range evs {
		if !e.At.Before(since) {
			out = append(out, e)
		}
	}
	return out
}
