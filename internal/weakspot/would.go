package weakspot

import (
	"cmp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Would is a problem a task would have opened for, and the 7 days its count
// is from: the newest day on which it would have opened one.
type Would struct {
	Found
	// To is the end of those 7 days, a day after the last one counted.
	To time.Time
}

// LastDay is the last whole day the count of w is from.
func (w Would) LastDay() time.Time { return w.To.AddDate(0, 0, -1) }

// Current says the count is from the last 7 whole days before now.
func (w Would) Current(now time.Time) bool { return w.To.Equal(Today(now)) }

// WouldOpen is what each of the last n days would have opened a task for,
// each problem once with the days its count is from: those that would open
// one today first, then the others, the most recent first, and within a day
// the most costly first. It is what the operator reads before turning tasks on.
func WouldOpen(days []Day, now time.Time, n int) []Would {
	by := map[Spot]Would{}
	for i := range n {
		at := now.AddDate(0, 0, -i)
		for _, f := range Due(Decide(days, at)) {
			if _, ok := by[f.Spot]; !ok {
				by[f.Spot] = Would{Found: f, To: Today(at)}
			}
		}
	}
	out := make([]Would, 0, len(by))
	for _, w := range by {
		out = append(out, w)
	}
	slices.SortFunc(out, func(a, b Would) int {
		return cmp.Or(b.To.Compare(a.To), cmp.Compare(b.cost(), a.cost()), cmp.Compare(a.Spot.Kind, b.Spot.Kind), cmp.Compare(a.Spot.What, b.Spot.What))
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
