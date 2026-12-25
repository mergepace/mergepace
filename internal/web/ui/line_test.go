package ui

import "testing"

func TestLineRowLabel(t *testing.T) {
	t.Parallel()
	if got := (LineRow{Place: PlaceTests, Words: "Testing"}).Label(); got != "Tests: testing" {
		t.Errorf("label = %q", got)
	}
	if got := (LineRow{Place: PlaceMerging}).Label(); got != "Merging" {
		t.Errorf("label without words = %q", got)
	}
}

// Each of the four places is behind, at or ahead of the row's own.
func TestLineRowTrack(t *testing.T) {
	t.Parallel()
	got := (LineRow{Place: PlaceReview}).Track()
	want := [...]string{"past", "past", "at", "next"}
	for i, w := range want {
		if got[i] != w {
			t.Errorf("track = %v, want %v", got, want)
			break
		}
	}
}

// Over 40 waiting tasks the picture is numbers only.
func TestSquares(t *testing.T) {
	t.Parallel()
	l := Line{Waits: []WaitGroup{{N: 30}, {N: 10}}}
	if !l.Squares() || l.Waiting() != 40 {
		t.Errorf("40 tasks: squares %v, waiting %d", l.Squares(), l.Waiting())
	}
	l.Waits[1].N++
	if l.Squares() {
		t.Error("41 tasks still draw squares")
	}
}

func TestSaid(t *testing.T) {
	t.Parallel()
	stop, now := LineRow{State: StateStop}, LineRow{State: StateNow}
	for _, c := range []struct {
		l    Line
		want string
	}{
		{Line{}, "Right now: nothing is moving."},
		{Line{Unread: true}, "Right now: the changes couldn't be read."},
		{Line{Rows: []LineRow{now}}, "Right now: 1 change on the way."},
		{Line{Rows: []LineRow{stop, now}, More: 3}, "Right now: 5 changes on the way, 1 needs you."},
		{Line{Rows: []LineRow{stop, stop}, Main: MainBlock{Red: true}}, "Right now: tests fail on main, 2 changes on the way, 2 need you."},
	} {
		if got := c.l.Said(); got != c.want {
			t.Errorf("said %q, want %q", got, c.want)
		}
	}
}
