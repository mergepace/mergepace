package stats

import (
	"testing"

	"github.com/mergepace/mergepace/internal/events"
)

func emptyGroup(detail string, n int) PreventedGroup {
	return PreventedGroup{Kind: events.StartEmpty, Detail: detail, Events: n}
}

// The item shows only with at least 10 empty starts and more than 10% of
// the week's starts; each limit is tested on both sides.
func TestEmptyRunsOver(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name          string
		starts, empty int
		want          bool
	}{
		{"nine is under the minimum", 20, 9, false},
		{"ten of 99 is over", 99, 10, true},
		{"ten of 100 is exactly 10%", 100, 10, false},
		{"eleven of 100 is over", 100, 11, true},
		{"no starts known", 0, 12, false},
		{"back under the share", 767, 76, false},
		{"the share seen here", 767, 120, true},
	} {
		e := EmptyRuns{Starts: c.starts, Empty: c.empty}
		if got := e.Over(); got != c.want {
			t.Errorf("%s: Over = %v, want %v", c.name, got, c.want)
		}
	}
}

// Only new-work starts and ones with no rule saved count; the most common
// answer is named, and a tie goes to the first by name.
func TestEmptyRunsOfCounts(t *testing.T) {
	t.Parallel()
	groups := []PreventedGroup{
		emptyGroup(events.StartEmptyDetailFor("-", "-", nil, "new_work", "no_free_task"), 5),
		emptyGroup(events.StartEmptyDetailFor("-", "-", nil, "new_work", "pace_reached"), 3),
		emptyGroup(events.StartEmptyDetailFor("-", "-", nil, "merge", "no_free_task"), 40),
		{Kind: events.StartEmpty, Detail: "light files 4:files:pr7", Events: 2},
		{Kind: "other_kind", Detail: "x", Events: 99},
	}
	e := EmptyRunsOf(groups, 50)
	if e.Starts != 50 || e.Empty != 10 || e.TopWhy != "no_free_task" || e.TopCount != 5 {
		t.Fatalf("EmptyRunsOf = %+v", e)
	}
	if !e.Over() {
		t.Error("10 of 50 should be over")
	}
}
