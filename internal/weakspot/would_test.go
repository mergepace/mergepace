package weakspot

import "testing"

func TestWouldOpen(t *testing.T) {
	t.Parallel()
	mine := func(n, count int) Day { d := day("a", n, PromiseBroken, "idle_team", count); d.Own = true; return d }
	// 3 times three weeks ago, and nothing since.
	days := []Day{mine(20, 3), mine(1, 0)}
	if got := Due(Decide(days, now)); len(got) != 0 {
		t.Errorf("due now: %+v", got)
	}
	if got := WouldOpen(days, now, 30); len(got) != 1 || got[0].Tally.Count != 3 {
		t.Errorf("%+v, want the one from three weeks ago, once", got)
	}
}

func TestTrend(t *testing.T) {
	t.Parallel()
	days := []Day{day("a", 28, PromiseBroken, "idle_team", 50), day("a", 9, PromiseBroken, "idle_team", 10), day("a", 1, PromiseBroken, "idle_team", 0)}
	if got := Trend(days, Spot{PromiseBroken, "idle_team"}, now); got != "50%, –, 10%, 0%" {
		t.Errorf("%q", got)
	}
	if got := Trend(nil, Spot{PromiseBroken, "idle_team"}, now); got != "" {
		t.Errorf("%q with nothing counted", got)
	}
}
