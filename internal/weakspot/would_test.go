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
	got := WouldOpen(days, now, 30)
	if len(got) != 1 || got[0].Tally.Count != 3 {
		t.Fatalf("%+v, want the one from three weeks ago, once", got)
	}
	// Its newest day of 7 ended the day after its last count, not today.
	if got[0].Current(now) || !got[0].LastDay().Equal(Today(now).AddDate(0, 0, -14)) {
		t.Errorf("to %v, want the 7 days to %v", got[0].To, Today(now).AddDate(0, 0, -14))
	}
}

func TestWouldOpenOrder(t *testing.T) {
	t.Parallel()
	mine := func(n int, what string, count int) Day {
		d := day("a", n, PromiseBroken, what, count)
		d.Own = true
		return d
	}
	// "unnamed_hold" is from yesterday, "merge_stop_stale" from two weeks ago and much
	// more costly, and "idle_team" stands in both lists with 9 counts then, 3 now.
	days := []Day{mine(1, "unnamed_hold", 3), mine(14, "merge_stop_stale", 9), mine(1, "idle_team", 3), mine(10, "idle_team", 9)}
	got := WouldOpen(days, now, 30)
	var order []string
	for _, w := range got {
		order = append(order, w.Spot.What)
	}
	if len(got) != 3 || order[0] == "merge_stop_stale" || order[2] != "merge_stop_stale" {
		t.Fatalf("order %v, want today's first and old_big last", order)
	}
	for _, w := range got {
		switch w.Spot.What {
		case "unnamed_hold", "idle_team":
			if !w.Current(now) {
				t.Errorf("%s: to %v, want the last 7 days", w.Spot.What, w.To)
			}
		}
		if w.Spot.What == "idle_team" && w.Tally.Count != 3 {
			t.Errorf("both counted %d, want the 3 from today's window", w.Tally.Count)
		}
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
