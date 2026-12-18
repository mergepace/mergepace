package pace

import (
	"strings"
	"testing"
)

func TestOpenLimitWithWaiting(t *testing.T) {
	t.Parallel()
	o := OpenLimitOf(Signals{Merges: 168, OpenPulls: 3}, Limits{Max: 2}) // limit 2
	if !o.Reached() {
		t.Fatal("3 open, limit 2: want reached")
	}
	w := o.WithWaiting([]int{9, 7})
	if w.Open != 1 || w.Reached() {
		t.Fatalf("with 2 waiting: %+v, want 1 open, not reached", w)
	}
	if o.Open != 3 || len(o.Waiting) != 0 {
		t.Fatalf("original changed: %+v", o)
	}
	held := OpenLimitOf(Signals{Merges: 168, OpenPulls: 5}, Limits{Max: 2}).WithWaiting([]int{9, 7})
	if !held.Reached() || !strings.Contains(held.Hold(), "2 more wait for a person and don't count: #7, #9.") {
		t.Fatalf("hold: %q", held.Hold())
	}
	if h := o.Hold(); strings.Contains(h, "wait for a person") {
		t.Fatalf("no waiting, hold names them: %q", h)
	}
}

func TestOpenLimitQuietWeekFastCI(t *testing.T) {
	t.Parallel()
	// 207 merges in 7 days (1.23 an hour) but pull requests merge in 15
	// minutes: the limit follows what can land, not the quiet average.
	s := Signals{Merges: 207, MergeHours: 0.25, OpenPulls: 2}
	o := OpenLimitOf(s, Limits{Max: 3})
	if o.Limit != 8 || o.Reached() {
		t.Fatalf("fast CI, quiet week: %+v, want limit 8, not reached", o)
	}
	// Unknown median time: the old average still decides.
	if o := OpenLimitOf(Signals{Merges: 207}, Limits{Max: 3}); o.Limit != 2 {
		t.Fatalf("no median: limit %d, want 2", o.Limit)
	}
	// Very fast median is trusted only down to MinLandHours, and never past
	// the unknown-pace limit.
	if o := OpenLimitOf(Signals{Merges: 30, MergeHours: 0.01}, Limits{Max: 1}); o.Limit != 3 {
		t.Fatalf("capped: limit %d, want 3", o.Limit)
	}
	// Slow merges: the average wins, never lower than before.
	if o := OpenLimitOf(Signals{Merges: 336, MergeHours: 5}, Limits{Max: 3}); o.Limit != 4 {
		t.Fatalf("slow: limit %d, want 4", o.Limit)
	}
}

func TestOpenLimitCappedEstimateNeverBelowAverage(t *testing.T) {
	t.Parallel()
	// 336 merges in 7 days is 2 an hour, so the average allows 4. The fast
	// median (15 minutes) would allow 8, but the unknown-pace cap is 3: the
	// capped estimate must not drop below what the measured average allows.
	o := OpenLimitOf(Signals{Merges: 336, MergeHours: 0.25}, Limits{Max: 1})
	if o.Limit != 4 {
		t.Fatalf("capped estimate below the average: limit %d, want 4", o.Limit)
	}
}
