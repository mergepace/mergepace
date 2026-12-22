package ui

import (
	"strings"
	"testing"
)

func TestStepTrackStates(t *testing.T) {
	t.Parallel()
	tr := NewStepTrack([]string{"Up next", "Working", "Review", "Merged"}, 2, false)
	want := []string{StateDone, StateDone, StateNow, StateNext}
	for i, s := range tr.Steps {
		if s.State != want[i] {
			t.Errorf("step %d (%s) = %s, want %s", i, s.Label, s.State, want[i])
		}
	}
	if got := NewStepTrack([]string{"A", "B"}, 1, true).Steps[1].State; got != StateStop {
		t.Errorf("stopped current step = %s, want %s", got, StateStop)
	}
	if got := NewStepTrack([]string{"A", "B"}, 9, false).Steps; got[0].State != StateDone || got[1].State != StateDone {
		t.Errorf("past the end: every step is done, got %+v", got)
	}
}

func TestBarsScaleToTheTallest(t *testing.T) {
	t.Parallel()
	b := Bars{Label: "Merged per day", Items: []Bar{{Label: "Mon", Value: 5}, {Label: "Tue", Value: 10}, {Label: "Wed", Value: 0}}}
	r := b.Rects()
	if len(r) != 3 || r[1].Height != BarsHeight || r[0].Height != BarsHeight/2 || r[2].Height != 0 {
		t.Errorf("rects = %+v", r)
	}
	if r[0].Y+r[0].Height != BarsHeight {
		t.Errorf("bars stand on the base line: %+v", r[0])
	}
	if z := (Bars{Items: []Bar{{Value: 0}, {Value: 0}}}).Rects(); z[0].Height != 0 || z[1].Height != 0 {
		t.Errorf("all zero: %+v", z)
	}
	if b.Zero() || !(Bars{Items: []Bar{{Value: 0}}}).Zero() || !(Bars{}).Zero() {
		t.Error("Zero: only all-zero or empty charts draw nothing")
	}
	if !strings.Contains(b.Text(), "Tue 10") {
		t.Errorf("text equivalent %q must name each value", b.Text())
	}
}

func TestSparkPoints(t *testing.T) {
	t.Parallel()
	s := Spark{Values: []float64{0, 5, 10}}
	if got := s.Points(); got != "0,40 140,20 280,0" {
		t.Errorf("points = %q", got)
	}
	if got := (Spark{Values: []float64{3}}).Points(); got != "0,20 280,20" {
		t.Errorf("one value draws a flat line: %q", got)
	}
	if got := (Spark{}).Points(); got != "" {
		t.Errorf("no values: %q", got)
	}
}

func TestRangeBarPercent(t *testing.T) {
	t.Parallel()
	r := RangeBar{From: 8, To: 22, Max: 24}
	if r.Left() != "33.33%" || r.Width() != "58.33%" {
		t.Errorf("left %s width %s", r.Left(), r.Width())
	}
	if c := (RangeBar{From: -5, To: 50, Max: 24}); c.Left() != "0%" || c.Width() != "100%" {
		t.Errorf("clamped: left %s width %s", c.Left(), c.Width())
	}
	if z := (RangeBar{From: 1, To: 2}); z.Left() != "0%" || z.Width() != "0%" {
		t.Errorf("no max: left %s width %s", z.Left(), z.Width())
	}
}

func TestStackSegments(t *testing.T) {
	t.Parallel()
	s := Stack{Label: "Where a change spends its time", Items: []Segment{{Label: "Writing", Value: 22, State: StateDone}, {Label: "Tests", Value: 8}, {Label: "Review", Value: 6, State: StateHold}, {Label: "Waiting", Value: 4}}}
	seg := s.Segments()
	if seg[0].X != "0%" || seg[0].Width != "55%" || seg[1].X != "55%" || seg[3].X != "90%" || seg[3].Width != "10%" {
		t.Errorf("segments = %+v", seg)
	}
	if got := s.Text(); got != "Where a change spends its time: Writing 22, Tests 8, Review 6, Waiting 4" {
		t.Errorf("text = %q", got)
	}
	if z := (Stack{Items: []Segment{{Value: 0}}}).Segments(); z[0].Width != "0%" {
		t.Errorf("all zero: %+v", z)
	}
}

func TestStripCells(t *testing.T) {
	t.Parallel()
	s := Strip{Label: "Was main green", Rows: []StripRow{{Label: "Mon", Green: []bool{true, true, false, true}}, {Label: "Tue", Green: []bool{true}}}}
	if got := s.Text(); got != "Was main green: Mon broken 1 of 4 hours, Tue broken 0 of 1 hours" {
		t.Errorf("text = %q", got)
	}
	r := s.Rects()
	if len(r) != 5 || !r[2].Broken || r[2].X != 2*StripCell || r[4].Y != StripRow0+StripRowGap {
		t.Errorf("rects = %+v", r)
	}
}

func TestSparkEmpty(t *testing.T) {
	t.Parallel()
	if !(Spark{}).Empty() || (Spark{Values: []float64{1}}).Empty() {
		t.Error("Empty: only a sparkline with no values is empty")
	}
}

func TestColumnID(t *testing.T) {
	t.Parallel()
	if got := (Column{Name: "Merged today"}).ID(); got != "col-merged-today" {
		t.Errorf("ID = %q", got)
	}
}

// A reference line (last week's daily average) scales with the bars, so a
// line above every bar still fits, and the text says its value.
func TestBarsReferenceLine(t *testing.T) {
	t.Parallel()
	b := Bars{Label: "Merged per day", Items: []Bar{{Label: "Mon", Value: 5}, {Label: "Tue", Value: 10}}, Ref: 20, RefLabel: "last week's daily average"}
	r := b.Rects()
	if r[1].Height != BarsHeight/2 || b.RefY() != 0 {
		t.Errorf("rects %+v, ref at %v: the tallest of bars and line is the top", r, b.RefY())
	}
	if got := b.Text(); got != "Merged per day: Mon 5, Tue 10. Last week's daily average 20" {
		t.Errorf("text = %q", got)
	}
	if (Bars{Items: []Bar{{Label: "Mon"}}, Ref: 2}).Zero() {
		t.Error("a quiet period with a reference line still draws the line")
	}
	low := Bars{Items: []Bar{{Label: "Mon", Value: 10}}, Ref: 5}
	if low.RefY() != BarsHeight/2 {
		t.Errorf("ref at %v, want half way", low.RefY())
	}
	if (Bars{Items: []Bar{{Value: 3}}}).RefY() != BarsHeight {
		t.Error("no reference: RefY is the base line")
	}
}

// A stacked bar's legend and text give each value with its unit.
func TestStackUnit(t *testing.T) {
	t.Parallel()
	s := Stack{Label: "Where a change spends its time", Unit: "min", Items: []Segment{{Label: "Writing", Value: 22}, {Label: "Tests", Value: 8}}}
	if got := s.Text(); got != "Where a change spends its time: Writing 22 min, Tests 8 min" {
		t.Errorf("text = %q", got)
	}
	if got := (Stack{Label: "x", Items: []Segment{{Label: "A", Value: 1}}}).Text(); got != "x: A 1" {
		t.Errorf("no unit: %q", got)
	}
}

func TestLanesShowAgentsAtOnce(t *testing.T) {
	t.Parallel()
	got := Lanes{N: 4, Calm: 3}.Items()
	if len(got) != LanesShown {
		t.Fatalf("lanes = %d, want %d", len(got), LanesShown)
	}
	want := []string{StateNow, StateNow, StateNow, StateHold, StateNext, StateNext}
	for i, l := range got {
		if l.State != want[i] {
			t.Errorf("lane %d = %s, want %s", i+1, l.State, want[i])
		}
		if i > 0 && (l.Height <= got[i-1].Height || l.X <= got[i-1].X) {
			t.Errorf("lane %d isn't right of and taller than the one before: %+v", i+1, l)
		}
		if l.Y+l.Height != LanesHeight {
			t.Errorf("lane %d doesn't stand on the base line: %+v", i+1, l)
		}
	}
	for _, l := range (Lanes{N: 40, Calm: 3}).Items() {
		if l.State == StateNext {
			t.Errorf("more agents than lanes: every lane is in use, got %+v", l)
		}
	}
	if z := (Lanes{}).Items(); z[0].State != StateNext {
		t.Errorf("no agents: no lane in use, got %+v", z[0])
	}
}

func TestTimelineFoldNeverFoldsOneEvent(t *testing.T) {
	t.Parallel()
	mk := func(n int) Timeline {
		var tl Timeline
		for i := 0; i < n; i++ {
			tl.Events = append(tl.Events, Event{What: string(rune('a' + i))})
		}
		return tl
	}
	if got := mk(9).Fold(8); len(got.Earlier) != 0 || len(got.Events) != 9 {
		t.Errorf("n+1 events: earlier %d, open %d; want 0 and 9", len(got.Earlier), len(got.Events))
	}
	got := mk(10).Fold(8)
	if len(got.Earlier) != 2 || len(got.Events) != 8 || got.Earlier[0].What != "a" || got.Events[0].What != "c" {
		t.Errorf("n+2 events: earlier %d, open %d; want 2 and 8, oldest first", len(got.Earlier), len(got.Events))
	}
}
