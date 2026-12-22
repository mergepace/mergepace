package web

import (
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/stats"
)

// A revert counts when it merged (or when Mergepace made it); one that never
// merged, or has no number, doesn't.
func TestRevertsOf(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 10, 9, 0, 0, 0, time.UTC)
	got := revertsOf([]events.Event{
		{Kind: events.PRMerged, PR: 30, At: at},
		{Kind: events.PRReverts, PR: 30, Detail: "12"},
		{Kind: events.PRReverts, PR: 31, Detail: "13"},   // never merged
		{Kind: events.PRReverts, PR: 30, Detail: "text"}, // not a number
		{Kind: events.AutoReverted, PR: 14, Detail: "51", At: at.Add(time.Hour)},
	})
	want := []stats.Revert{{Undone: 12, At: at}, {Undone: 14, At: at.Add(time.Hour)}}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("reverts = %v, want %v", got, want)
	}
}

// The Report has the More lines under Numbers: needed a person, and tokens
// per merged by tier when 70% of the runs reported.
func TestReportMoreLines(t *testing.T) {
	t.Parallel()
	body := usageReport(t, usageRows())
	inBodyOrder(t, body, `aria-label="More numbers"`, "Undone within 7 days:", "Needed a person:",
		"Tokens per merged:", "Standard about 300k")
	if strings.Contains(body, "Not known: ") {
		t.Errorf("tokens not known though 10 of 12 runs report:\n%s", body)
	}
}

// Under 70% of runs reporting, tokens say how many report and send to setup.
func TestReportMoreTokensNotKnown(t *testing.T) {
	t.Parallel()
	f := usageRows()
	for i := range f.udays {
		if f.udays[i].Agent == "builder-a" {
			f.udays[i].RunsReported, f.udays[i].RunsNotKnown = 1, 5
		}
	}
	body := usageReport(t, f)
	inBodyOrder(t, body, "Tokens per merged:", "Not known: 5 of 12 runs report", "Set up usage reports")
}
