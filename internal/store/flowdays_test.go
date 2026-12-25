package store

import (
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/stats"
)

func TestFlowDays(t *testing.T) {
	t.Parallel()
	d1 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	d2 := d1.AddDate(0, 0, 1)
	whole := []StatsDay{{Day: d1, Parts: map[string]StatsDayPart{
		stats.PartReviewAgent: {Seconds: 600, Starts: 3},
		stats.PartWorking:     {Seconds: 1000, Starts: 1},
	}, MainBreaks: 1, PRsReviewed: 4, PRsChangesAsked: 2}}
	agents := []StatsDay{
		{Day: d1.Add(5 * time.Hour), Agent: "a", Merged: 2},
		{Day: d1, Agent: "octo", Account: true, Merged: 7},
		{Day: d2, Agent: "b", Merged: 1},
	}
	got := FlowDays(whole, agents)
	want := []FlowDay{
		{Day: d1, Whole: true, Waits: 3, WaitSeconds: 600, FlowSeconds: 1600, Merged: 2, Breaks: 1, Reviewed: 4, Asked: 2},
		{Day: d2, Merged: 1},
	}
	if len(got) != len(want) {
		t.Fatalf("FlowDays = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("day %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}
