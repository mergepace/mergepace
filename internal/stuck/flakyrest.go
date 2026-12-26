package stuck

import (
	"slices"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/events"
)

// FlakyQuietMerges is how many pull requests must have merged since a test
// last failed at random for its flaky_test item to end before FlakyWindow
// does: agents merge that many in hours, and a test that still fails at
// random would have shown up among them. When it fails again, it is back.
const FlakyQuietMerges = 10

// MergeTimes is when each pull request in evs merged, once each, for
// Facts.Merges.
func MergeTimes(evs []events.Event) []time.Time {
	var out []time.Time
	seen := map[int]bool{}
	for _, e := range evs {
		if e.Kind == events.PRMerged && e.PR > 0 && !e.At.IsZero() && !seen[e.PR] {
			seen[e.PR] = true
			out = append(out, e.At)
		}
	}
	return out
}

// quietSince says that enough pull requests merged after last, a flaky
// test's newest failure, for its item to end.
func quietSince(merges []time.Time, last time.Time) bool {
	n := 0
	for _, at := range merges {
		if at.After(last) {
			n++
		}
	}
	return n >= FlakyQuietMerges
}

// lastFailed is when the newest of g's tests failed.
func lastFailed(g []*flakyUnit) time.Time {
	return slices.MaxFunc(g, func(a, b *flakyUnit) int { return a.last.Compare(b.last) }).last
}

// NoRush says that the item only reports: it holds no work, so it never
// counts as something that needs a person. A test that fails at random
// passed again on the same commit; one with a task is ByItself's.
func (it Item) NoRush() bool {
	return it.Kind == FlakyTest && !strings.HasPrefix(it.Fix, beingFixedFix)
}
