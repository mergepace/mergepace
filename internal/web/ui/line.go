package ui

import "strings"

// Place is where a change is on Today's line to main (docs/design/app,
// "The line"): its position on the line is its real progress.
type Place int

// The four places, in order. Main comes after them.
const (
	PlaceBuilding Place = iota
	PlaceTests
	PlaceReview
	PlaceMerging
)

// Places are the places' names, in order.
var Places = [...]string{"Building", "Tests", "Review", "Merging"}

// LineRow is one change on the line: a working agent's task or an open pull
// request.
type LineRow struct {
	// Title is the task's or pull request's title, Href its page here, Who
	// who works on it and its number ("Agent, #168").
	Title, Href, Who string
	// Words is the pill's short text ("Testing"), State its colour and
	// shape (StateNow moving, StateHold waiting, StateStop needs a person,
	// StateNext not started).
	Words, State string
	Place        Place
}

// Label is the row's track in words, for a screen reader: "Tests: testing".
func (r LineRow) Label() string {
	return Places[r.Place] + ": " + strings.ToLower(r.Words[:1]) + r.Words[1:]
}
