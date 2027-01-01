// Package runend is how a run Mergepace started says, in one call, that it
// has ended: start_info with end, or POST /api/v1/starts/{start_id}/end. Its
// place is free at once then, where a quiet run keeps it until it has made no
// call for a while.
package runend

// The ends a run may give.
const (
	// Done: the run did what it was started for, or found nothing to do.
	Done = "done"
	// NoCode: the run called Mergepace but couldn't open the repository's
	// code, so no run of its connection can work.
	NoCode = "no_code"
)

// Ends are the ends a run may give, for the tool's schema.
var Ends = []string{Done, NoCode}

// Known reports whether end is one of Ends.
func Known(end string) bool { return end == Done || end == NoCode }

// What a run that may not end a start, or not so, is told.
const (
	Unknown  = `"end" must be "done" (your work is finished) or "no_code" (you can't open the repository's code).`
	NotYours = "Only the run that took this start can end it. If you are that run, call start_info without end first, then again with it."
)

// Answer is what the run is told: its start, how it ended, and to stop.
type Answer struct {
	StartID string `json:"start_id"`
	Ended   string `json:"ended"`
	Next    string `json:"next"`
}

// Said is the answer to the run of start id that gave end.
func Said(id, end string) Answer {
	a := Answer{StartID: id, Ended: end, Next: "Your place is free. Stop now, and make no other Mergepace call."}
	if end == NoCode {
		a.Next = "Mergepace starts no more runs with this connection, and tells a person what to fix. Stop now, and make no other Mergepace call."
	}
	return a
}
