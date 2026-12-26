package weakspot

import (
	"cmp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// WouldOpen is what each of the last n days would have opened a task for,
// each problem once, the most costly first: what the operator reads before
// turning tasks on.
func WouldOpen(days []Day, now time.Time, n int) []Found {
	by := map[Spot]Found{}
	for i := range n {
		for _, f := range Due(Decide(days, now.AddDate(0, 0, -i))) {
			if _, ok := by[f.Spot]; !ok {
				by[f.Spot] = f
			}
		}
	}
	out := make([]Found, 0, len(by))
	for _, f := range by {
		out = append(out, f)
	}
	slices.SortFunc(out, func(a, b Found) int {
		return cmp.Or(cmp.Compare(b.cost(), a.cost()), cmp.Compare(a.Spot.Kind, b.Spot.Kind), cmp.Compare(a.Spot.What, b.Spot.What))
	})
	return out
}

// Trend says how often spot happened in each of the 4 weeks before today,
// the oldest first, as shares of the times it could have; "" with none.
func Trend(days []Day, spot Spot, now time.Time) string {
	today := Today(now)
	var out []string
	some := false
	for w := 4; w > 0; w-- {
		t := Sum(days, spot, today.AddDate(0, 0, -7*w), today.AddDate(0, 0, -7*(w-1)))
		if t.Chances == 0 {
			out = append(out, "–")
			continue
		}
		some = true
		out = append(out, strconv.Itoa(min(100, (100*t.Count+t.Chances/2)/t.Chances))+"%")
	}
	if !some {
		return ""
	}
	return strings.Join(out, ", ")
}
