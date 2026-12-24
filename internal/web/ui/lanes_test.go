package ui

import (
	"strings"
	"testing"
	"time"
)

func TestDayLanesPlacesMarks(t *testing.T) {
	t.Parallel()
	to := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	from := to.Add(-24 * time.Hour)
	d := NewDayLanes(from, to, []DayLane{{Name: "Reports", Marks: []DayMark{
		{At: from, State: StateDone},
		{At: to, State: StateStop},
		{At: from.Add(-time.Second), State: StateStop},
		{At: to.Add(time.Second), State: StateStop},
		{At: from.Add(12 * time.Hour), State: StateNow},
	}}})
	l := d.Items()[0]
	if l.Count != 3 || len(l.Marks) != 3 {
		t.Fatalf("marks outside the window must be left out: %+v", l)
	}
	m := map[string]DayMarkAt{}
	for _, k := range l.Marks {
		m[k.Shape] = k
	}
	if m["circle"].Pct != 0 || m["circle"].X != DayLaneLeft {
		t.Errorf("a mark at the start sits at 0%%: %+v", m["circle"])
	}
	if m["square"].Pct != 100 || m["square"].X != DayLaneRight {
		t.Errorf("a mark at the end sits at 100%%: %+v", m["square"])
	}
	if m["diamond"].Path == "" || m["diamond"].Pct != 50 {
		t.Errorf("diamond: %+v", m["diamond"])
	}
}

func TestDayLanesShowsAtMost40(t *testing.T) {
	t.Parallel()
	to := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	var marks []DayMark
	for i := 0; i < 50; i++ {
		marks = append(marks, DayMark{At: to.Add(-time.Duration(i) * time.Minute), State: StateDone})
	}
	l := NewDayLanes(to.Add(-24*time.Hour), to, []DayLane{{Name: "Stuck work", Marks: marks}}).Items()[0]
	if len(l.Marks) != DayLaneMax || l.Count != 50 {
		t.Fatalf("shown %d of %d", len(l.Marks), l.Count)
	}
	if l.Marks[len(l.Marks)-1].Pct != 100 {
		t.Errorf("the newest must be kept")
	}
}

func TestDayLanesLabelSaysCounts(t *testing.T) {
	t.Parallel()
	to := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	d := NewDayLanes(to.Add(-24*time.Hour), to, []DayLane{
		{Name: "Reports", Marks: []DayMark{{At: to, State: StateStop}, {At: to, State: StateDone}}},
		{Name: "Plan"},
	})
	got := d.Label()
	if !strings.Contains(got, "Reports: 2") || !strings.Contains(got, "Plan: 0") {
		t.Errorf("label = %q", got)
	}
	if (DayLanes{}).Label() != "No cases in the last 24 hours." {
		t.Errorf("empty label = %q", (DayLanes{}).Label())
	}
}
