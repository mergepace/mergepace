package mergequeue

import (
	"slices"
	"time"
)

// LineOrder is the train's Order at now (Before): Ready's FixMain is never
// set, as the fix for a red main never joins a train.
func LineOrder(now time.Time, wait time.Duration) Order {
	return func(rs []Ready) []Ready {
		out := slices.Clone(rs)
		slices.SortStableFunc(out, func(a, b Ready) int { return Before(a.Place(), b.Place(), now, wait) })
		return out
	}
}

// Place is r's place in the merge line.
func (r Ready) Place() Place {
	return Place{Number: r.Number, Security: r.Security, Waiting: r.Waiting, Since: r.Since}
}
