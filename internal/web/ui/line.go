package ui

import (
	"strconv"
	"strings"
)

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
	if r.Words == "" {
		return Places[r.Place]
	}
	return Places[r.Place] + ": " + strings.ToLower(r.Words[:1]) + r.Words[1:]
}

// Track is each of the four places as the row draws it: "past", "at" or
// "next".
func (r LineRow) Track() [len(Places)]string {
	var out [len(Places)]string
	for i := range out {
		switch {
		case Place(i) < r.Place:
			out[i] = "past"
		case Place(i) == r.Place:
			out[i] = "at"
		default:
			out[i] = "next"
		}
	}
	return out
}

// Line is Today's line to main: the changes on their way, main at its end
// and the tasks that haven't started.
type Line struct {
	// Unread: the changes couldn't be read, so nothing is said about them.
	Unread bool
	// Title and Text are its heading and, on a quiet or broken day, why.
	// ID is the heading's id, "" for none.
	ID, Title, Text string
	// Action is its one outlined button ("Add a task"), nil for none; All
	// is the Work page's address.
	Action *Action
	All    string
	Rows   []LineRow
	// More is how many changes aren't drawn.
	More  int
	Main  MainBlock
	Waits []WaitGroup
}

// MainBlock is main, at the end of the line.
type MainBlock struct {
	// Red: tests fail on main. State says it in words.
	Red   bool
	State string
	// Merged is how many pull requests merged today; Known is false while
	// that can't be told, so it never says 0 by mistake.
	Merged int
	Known  bool
	Last   []MergedPull
}

// MergedPull is one of the newest merges.
type MergedPull struct {
	Ref        string // as its code host writes it ("#12")
	Title      string
	Href, When string
	// Full is the whole time, for the hover and a screen reader.
	Full string
}

// WaitGroup is the tasks that haven't started for one reason.
type WaitGroup struct {
	N    int
	Text string
}

// Dots is one entry for each task, to draw its square.
func (g WaitGroup) Dots() []struct{} { return make([]struct{}, max(g.N, 0)) }

// waitSquares is the most tasks drawn as a square each.
const waitSquares = 40

// Waiting is how many tasks haven't started.
func (l Line) Waiting() int {
	n := 0
	for _, g := range l.Waits {
		n += g.N
	}
	return n
}

// Squares says whether each waiting task is drawn as a square.
func (l Line) Squares() bool { return l.Waiting() <= waitSquares }

// Said is the short summary read out politely when the line changes: counts,
// not every change.
func (l Line) Said() string {
	var parts []string
	if l.Main.Red {
		parts = append(parts, "tests fail on main")
	}
	stopped := 0
	for _, r := range l.Rows {
		if r.State == StateStop {
			stopped++
		}
	}
	switch n := len(l.Rows) + l.More; {
	case l.Unread:
		parts = append(parts, "the changes couldn't be read")
	case n == 0:
		parts = append(parts, "nothing is moving")
	case n == 1:
		parts = append(parts, "1 change on the way")
	default:
		parts = append(parts, strconv.Itoa(n)+" changes on the way")
	}
	switch stopped {
	case 0:
	case 1:
		parts = append(parts, "1 needs you")
	default:
		parts = append(parts, strconv.Itoa(stopped)+" need you")
	}
	return "Right now: " + strings.Join(parts, ", ") + "."
}
