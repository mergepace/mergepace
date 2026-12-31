package web

import (
	"context"
	"errors"
	"io"
	"log/slog"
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
		{Kind: events.MergeUndone, PR: 15, Detail: "52", At: at.Add(2 * time.Hour)}, // "Undo this merge": a revert opened as a pull request
	})
	want := []stats.Revert{{Undone: 12, At: at}, {Undone: 14, At: at.Add(time.Hour)}, {Undone: 15, At: at.Add(2 * time.Hour)}}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] || got[2] != want[2] {
		t.Errorf("reverts = %v, want %v", got, want)
	}
}

// The Report has the More lines under Numbers: needed a person, and tokens
// per merged by tier when 70% of the runs reported.
func TestReportMoreLines(t *testing.T) {
	t.Parallel()
	body := usageReport(t, usageRows())
	inBodyOrder(t, body, `aria-label="More numbers"`, "Undone within 7 days:", "Waited for a person to approve:",
		"Usage of a merged pull request:", "Standard about 300k")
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
	inBodyOrder(t, body, "Usage of a merged pull request:", "Not known <span class=\"hint\">only 5 of 12 runs reported usage</span>", "Set up usage reports")
}

// brokenEvents is a stats store whose saved events can't be read.
type brokenEvents struct{ *fakeMergeFlow }

func (brokenEvents) StatsEventsBetween(context.Context, string, time.Time, time.Time, []int, []string) ([]stats.Event, error) {
	return nil, errors.New("db down")
}

// The Report's reverts come from the saved events, not from the newest ones in
// memory, and a failed read says so (#1646).
func TestReportReadsSavedEvents(t *testing.T) {
	t.Parallel()
	saved := &fakeMergeFlow{evs: []stats.Event{{Event: events.Event{Repo: "acme/app", Kind: events.AutoReverted, PR: 14, Detail: "51", At: statsNow}}}}
	s := &Server{Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Usage: saved}
	from := statsNow.AddDate(0, 0, -7)
	if evs, read := savedEvents(t.Context(), s, "acme/app", from, statsNow); !read || len(revertsOf(evs)) != 1 {
		t.Errorf("saved events: %v, read %v; want the revert", evs, read)
	}
	s.Usage = brokenEvents{saved}
	if evs, read := savedEvents(t.Context(), s, "acme/app", from, statsNow); read || len(evs) != 0 {
		t.Errorf("a failed read: %v, read %v; want nothing, not read", evs, read)
	}
}
