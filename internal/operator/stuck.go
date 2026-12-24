package operator

import (
	"cmp"
	"slices"
	"time"

	"github.com/mergepace/mergepace/internal/recovery"
)

// StuckDue returns the stuck things that become a case at now: still
// stuck StuckAfter after recovery's turn (since + recoverAfter). A kind
// only a person can clear (recovery.PersonOnly) and an item with no
// since time are never due. due is sorted by kind, then ref. next is
// when the earliest item not yet due will be, zero for none.
func StuckDue(items []recovery.Item, recoverAfter time.Duration, now time.Time) (due []Found, next time.Time) {
	for _, it := range items {
		if it.Since.IsZero() || recovery.PersonOnly(it.Kind) {
			continue
		}
		at := it.Since.Add(recoverAfter + StuckAfter)
		if at.After(now) {
			if next.IsZero() || at.Before(next) {
				next = at
			}
			continue
		}
		due = append(due, Found{Kind: it.Kind, Ref: it.Ref, Since: it.Since})
	}
	slices.SortFunc(due, func(a, b Found) int {
		return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Ref, b.Ref))
	})
	return due, next
}
