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
