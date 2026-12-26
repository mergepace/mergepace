package stuck

import (
	"fmt"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
)

// A test that failed at random leaves the list once enough pull requests
// merged since its newest failure, and is back when it fails again.
func TestFlakyEndsAfterQuietMerges(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	failed := now.Add(-20 * time.Hour)
	flaky := func(at time.Time, detail string) events.Event {
		return events.Event{At: at, Repo: "acme/app", Kind: events.Flaky, PR: 1, Detail: detail}
	}
	merges := func(n int, from time.Time) []time.Time {
		var evs []events.Event
		for i := range n {
			e := events.Event{At: from.Add(time.Duration(i+1) * time.Minute), Repo: "acme/app", Kind: events.PRMerged, PR: 100 + i}
			evs = append(evs, e, e) // recorded twice: counts once
		}
		return MergeTimes(evs)
	}
	one, group := flaky(failed, "aaa111 test :: TestRace"), flaky(failed, "bbb222 test :: TestA | TestB | TestC")
	for name, c := range map[string]struct {
		evs    []events.Event
		merges []time.Time
		want   int
		last   time.Time
	}{
		"no merges":              {[]events.Event{one, group}, nil, 2, failed},
		"one merge too few":      {[]events.Event{one, group}, merges(FlakyQuietMerges-1, failed), 2, failed},
		"enough merges":          {[]events.Event{one, group}, merges(FlakyQuietMerges, failed), 0, time.Time{}},
		"merges before it":       {[]events.Event{one}, merges(FlakyQuietMerges, failed.Add(-time.Hour)), 1, failed},
		"failed again after all": {[]events.Event{one, flaky(now.Add(-time.Hour), "ccc333 test :: TestRace")}, merges(FlakyQuietMerges, failed), 1, now.Add(-time.Hour)},
	} {
		got := Find(Facts{Now: now, Repo: "acme/app", Events: c.evs, Merges: c.merges})
		if len(got) != c.want {
			t.Errorf("%s: %d items, want %d: %+v", name, len(got), c.want, got)
			continue
		}
		for _, it := range got {
			if !it.Since.Equal(c.last) {
				t.Errorf("%s: %s since %s, want its last failure, %s", name, it.Ref, it.Since, c.last)
			}
		}
	}
}

func TestNoRush(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		it   Item
		want bool
	}{
		{Item{Kind: FlakyTest, Fix: copyTaskFix + "\"Fix it.\""}, true},
		{Item{Kind: FlakyTest, Fix: beingFixedFix + "#42"}, false},
		{Item{Kind: MainRed}, false},
		{Item{Kind: NeedsAnswer}, false},
		{Item{Kind: Held}, false},
	} {
		if got := c.it.NoRush(); got != c.want {
			t.Errorf("%s, %s: NoRush = %v, want %v", c.it.Kind, fmt.Sprintf("%.12q", c.it.Fix), got, c.want)
		}
	}
}
