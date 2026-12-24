package operator

import (
	"cmp"
	"slices"
	"time"

	"github.com/mergepace/mergepace/internal/recovery"
)

// noCase are the kinds of stuck work that never become a case, because
// there is nothing for an operator to do: flaky_test only tells a team
// about its own tests and holds nothing, and held is a wait Mergepace
// chose (a day's limit, quiet hours, a busy folder). Starts that can't
// happen, or are held with no reason, are kinds of their own
// (start_blocked, unnamed_hold), so those still open a case.
var noCase = map[string]bool{"flaky_test": true, "held": true}

// OpensCase reports whether stuck work of this kind can become a case: not
// one of noCase, nor one only a person there can clear
// (recovery.PersonOnly).
func OpensCase(kind string) bool { return !noCase[kind] && !recovery.PersonOnly(kind) }

// StuckDue returns the stuck things that become a case at now: still
// stuck StuckAfter after recovery's turn (since + recoverAfter). A kind
// that never opens one (OpensCase) and an item with no since time are
// never due. due is sorted by kind, then ref. next is
// when the earliest item not yet due will be, zero for none.
func StuckDue(items []recovery.Item, recoverAfter time.Duration, now time.Time) (due []Found, next time.Time) {
	for _, it := range items {
		if it.Since.IsZero() || !OpensCase(it.Kind) {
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
