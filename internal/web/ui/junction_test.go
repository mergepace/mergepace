package ui

import (
	"strings"
	"testing"
)

// The junction draws six lanes at most and says how many more there are;
// each lane's chip keeps its state, words and place on its lane.
func TestJunctionShowsSixLanesThenMore(t *testing.T) {
	t.Parallel()
	j := Junction{}
	for i := range 8 {
		j.Lanes = append(j.Lanes, JunctionLane{Name: "builder-" + string(rune('1'+i)), Text: "working on #1", State: StateNow})
	}
	shown := j.Shown()
	if len(shown) != JunctionShown || j.More() != 2 {
		t.Fatalf("shown %d, more %d; want %d and 2", len(shown), j.More(), JunctionShown)
	}
	for i, l := range shown {
		if i > 0 && l.Y <= shown[i-1].Y {
			t.Errorf("lane %d isn't below the one before: %+v", i+1, l)
		}
		if l.ChipY != l.Y-JunctionChipH/2 || l.TextY <= l.ChipY || l.LabelY >= l.ChipY {
			t.Errorf("lane %d's chip or name isn't on its lane: %+v", i+1, l)
		}
		if !strings.HasPrefix(l.Path, "M") || !strings.Contains(l.Path, " C") {
			t.Errorf("lane %d has no path into main: %q", i+1, l.Path)
		}
	}
	if y := j.MainY(); y <= shown[0].Y || y >= shown[len(shown)-1].Y {
		t.Errorf("main at %d isn't between the first and last lanes", y)
	}
	if h := j.Height(); h <= shown[len(shown)-1].Y {
		t.Errorf("height %d cuts the last lane", h)
	}
	if !strings.Contains(j.NotShown(), "2 more agents or pull requests") {
		t.Errorf("not shown = %q", j.NotShown())
	}
}

// Waiting and stopped chips carry a shape as well as their colour and
// words; a long text is cut so the chip stays on the picture.
func TestJunctionChipsHaveShapesAndFit(t *testing.T) {
	t.Parallel()
	j := Junction{Lanes: []JunctionLane{
		{Name: "builder-1", Text: "working on #12", State: StateNow},
		{Name: "Pull request #168", Text: "tests running", State: StateHold, Pull: true},
		{Name: "Pull request #103", Text: "changes asked · needs you", State: StateStop, Pull: true},
		{Name: "Pull request #99", Text: strings.Repeat("a very long state ", 6), State: StateHold, Pull: true},
	}}
	s := j.Shown()
	if s[0].Mark != "" || s[1].Mark != "circle" || s[2].Mark != "square" {
		t.Errorf("marks = %q %q %q, want none, circle, square", s[0].Mark, s[1].Mark, s[2].Mark)
	}
	for _, l := range s {
		if l.ChipX+l.ChipW > JunctionLaneEnd {
			t.Errorf("chip %q runs past its lane: x %d w %d", l.Text, l.ChipX, l.ChipW)
		}
	}
	if !strings.HasSuffix(s[3].Text, "…") {
		t.Errorf("long text not cut: %q", s[3].Text)
	}
}

// The picture's label says what it shows; the polite summary counts; the
// "Not shown" line names the waiting tasks.
func TestJunctionWords(t *testing.T) {
	t.Parallel()
	j := Junction{Merged: 172, Waiting: 4, UpNext: 18, Lanes: []JunctionLane{
		{Name: "builder-1", Text: "working on #12", State: StateNow},
		{Name: "Pull request #168", Text: "tests running", State: StateHold, Pull: true},
		{Name: "Pull request #103", Text: "changes asked", State: StateStop, Pull: true},
	}}
	if got, want := j.Label(), "Live view: builder-1, working on #12; Pull request #168, tests running; Pull request #103, changes asked. #172 merged most recently."; got != want {
		t.Errorf("label\n got %q\nwant %q", got, want)
	}
	if got, want := j.Said(), "Right now: 1 agent working, 2 pull requests open, 1 needs you."; got != want {
		t.Errorf("said\n got %q\nwant %q", got, want)
	}
	if got, want := j.NotShown(), "Not shown: 4 tasks waiting for a folder · 18 more up next"; got != want {
		t.Errorf("not shown\n got %q\nwant %q", got, want)
	}
	if got := j.MergedText(); got != "#172 merged" {
		t.Errorf("merged = %q", got)
	}
	if e := (Junction{}); e.Label() != "Live view: nothing is moving right now." || e.NotShown() != "" || e.Said() != "Right now: nothing is moving." {
		t.Errorf("empty: %q %q %q", e.Label(), e.NotShown(), e.Said())
	}
}

// The phone draws the same lanes smaller, with no names: a pull request's
// number moves onto its chip, and every chip stays on the picture.
func TestJunctionPhone(t *testing.T) {
	t.Parallel()
	j := Junction{Lanes: []JunctionLane{
		{Name: "builder-1", Text: "reviewing #164", State: StateNow},
		{Name: "Pull request #168", Text: "tests running", State: StateHold, Pull: true},
	}}
	p := j.Phone()
	if len(p) != 2 || p[1].Text != "#168 tests running" || p[0].Text != "reviewing #164" {
		t.Fatalf("phone lanes = %+v", p)
	}
	for _, l := range p {
		if l.ChipX < 0 || l.ChipX+l.ChipW > j.PhoneWidth() {
			t.Errorf("chip %q off the phone picture: %+v", l.Text, l)
		}
	}
	if y := j.PhoneMainY(); y <= p[0].Y || y >= p[1].Y || j.PhoneHeight() <= p[1].Y {
		t.Errorf("phone main %d / height %d don't fit lanes %d..%d", y, j.PhoneHeight(), p[0].Y, p[1].Y)
	}
}
