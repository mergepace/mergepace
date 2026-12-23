package events

import "time"

// Since keeps the events of evs that are at or after since (all of them when
// since is zero). It returns evs itself when nothing is cut. A repository's
// events from before it was created can't be its own (a new repository can
// take an old one's name), so pages cut at the creation time.
func Since(evs []Event, since time.Time) []Event {
	return KeepSince(evs, func(e Event) time.Time { return e.At }, since)
}

// KeepSince is Since for any list whose items have a time (at gives it).
func KeepSince[T any](items []T, at func(T) time.Time, since time.Time) []T {
	if since.IsZero() {
		return items
	}
	out := make([]T, 0, len(items))
	for _, it := range items {
		if !at(it).Before(since) {
			out = append(out, it)
		}
	}
	return out
}
