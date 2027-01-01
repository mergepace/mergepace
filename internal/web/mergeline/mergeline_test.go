package mergeline

import (
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/mergequeue"
)

var now = time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

// The design's example: a train with its minutes left, then what comes
// next with each reason in a few words.
func TestLine(t *testing.T) {
	t.Parallel()
	trains := []Train{{Number: 3, Refs: "#1431 and #1432", State: "testing", Started: now.Add(-4 * time.Minute), Typical: 10 * time.Minute}}
	next := []mergequeue.Place{
		{Number: 1440, Since: now.Add(-20 * time.Minute), Waiting: 5},
		{Number: 1439, Security: true, Since: now.Add(-5 * time.Minute)},
		{Number: 1438, Since: now.Add(-72 * time.Minute)},
	}
	v := Line(trains, next, now, time.Hour)
	if len(v.Trains) != 1 || v.Trains[0].Title != "Tested together: #1431 and #1432 testing" || v.Trains[0].Line != "about 6 min left" {
		t.Fatalf("train row = %+v", v.Trains)
	}
	want := []Item{
		{"#1439", "security fix", 1439},
		{"#1438", "waited 72 min, past the 60 min limit", 1438},
		{"#1440", "5 tasks wait for it", 1440},
	}
	if len(v.Next) != len(want) {
		t.Fatalf("next = %+v", v.Next)
	}
	for i, w := range want {
		if v.Next[i] != w {
			t.Errorf("next[%d] = %+v, want %+v", i, v.Next[i], w)
		}
	}
	if v.More != "" || v.Empty() {
		t.Errorf("More = %q, Empty = %v", v.More, v.Empty())
	}
}

func TestLineEmpty(t *testing.T) {
	t.Parallel()
	if v := Line(nil, nil, now, time.Hour); !v.Empty() || v.More != "" {
		t.Errorf("nothing ready should give the empty view, got %+v", v)
	}
	// A train alone still shows.
	if v := Line([]Train{{Number: 1, Refs: "#1", State: "building"}}, nil, now, time.Hour); v.Empty() || v.Trains[0].Line != "" {
		t.Errorf("a train with no typical run says no minutes: %+v", v)
	}
}

func TestLineLong(t *testing.T) {
	t.Parallel()
	var next []mergequeue.Place
	for i := 17; i >= 1; i-- {
		next = append(next, mergequeue.Place{Number: i, Since: now.Add(-time.Minute)})
	}
	v := Line(nil, next, now, time.Hour)
	if len(v.Next) != 10 || v.More != "and 7 more" {
		t.Fatalf("got %d rows, more %q", len(v.Next), v.More)
	}
	if v.Next[0].Number != 1 || v.Next[9].Number != 10 {
		t.Errorf("rows should be the first 10 in the line's order: %+v", v.Next)
	}
}

func TestMinutesLeft(t *testing.T) {
	t.Parallel()
	tr := Train{Number: 1, Refs: "#1", State: "testing", Started: now.Add(-12 * time.Minute), Typical: 10 * time.Minute}
	if got := Line([]Train{tr}, nil, now, time.Hour).Trains[0].Line; got != "taking longer than usual" {
		t.Errorf("past the typical run: %q", got)
	}
}

func TestMedian(t *testing.T) {
	t.Parallel()
	m := time.Minute
	if got := Median([]time.Duration{5 * m, 9 * m}); got != 0 {
		t.Errorf("two landed trains are too few, got %v", got)
	}
	if got := Median([]time.Duration{9 * m, 5 * m, 0, 7 * m}); got != 7*m {
		t.Errorf("median = %v", got)
	}
}
