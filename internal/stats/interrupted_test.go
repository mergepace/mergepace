package stats

import (
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
)

func TestInterruptedLines(t *testing.T) {
	t.Parallel()
	from := time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)
	to := from.AddDate(0, 0, 7)
	ev := func(kind, task, detail string, after time.Duration) events.Event {
		return events.Event{Kind: kind, Task: task, Detail: detail, At: from.Add(after)}
	}
	evs := []events.Event{
		ev(events.RunInterrupted, "#5", "4", time.Hour),
		ev(events.ClaimGranted, "#5", "", 2*time.Hour),
		ev(events.RunInterrupted, "#6", "8", time.Hour),
		ev(events.ClaimGranted, "#6", "", 2*time.Hour),
		ev(events.RunInterrupted, "#6", "0", 3*time.Hour), // stopped again, and nobody took it since
		ev(events.RunInterrupted, "#7", "?", time.Hour),   // not known: the task counts, the minutes don't
		ev(events.ClaimGranted, "#7", "", 30*time.Minute), // before it stopped
		ev(events.RunInterrupted, "#8", "90", -time.Hour), // the period before
		ev(events.CreditsBack, "", "3", time.Hour),
		ev(events.CreditsBack, "", "9", 2*time.Hour),
		ev(events.CreditsBack, "", "5", 3*time.Hour),
	}
	got := InterruptedLines(evs, from, to)
	if len(got) != 2 {
		t.Fatalf("%d lines, want 2: %+v", len(got), got)
	}
	if l := got[0]; l.Key != MoreInterrupted || l.Value != "3" || l.Of != "1 continued · 12 min of work lost" {
		t.Errorf("interrupted: %+v", l)
	}
	if l := got[1]; l.Key != MoreCreditsBack || l.Value != "5 min" || l.Of != "the middle of 3 resets" {
		t.Errorf("back at work: %+v", l)
	}
	if got := InterruptedLines(evs[1:2], from, to); len(got) != 0 {
		t.Errorf("a period with no stop shows %+v", got)
	}
	one := InterruptedLines([]events.Event{evs[4], ev(events.CreditsBack, "", "0", time.Hour)}, from, to)
	if len(one) != 2 || !strings.Contains(one[0].Of, "under 1 min of work lost") || one[1].Of != "after 1 reset" {
		t.Errorf("one stop: %+v", one)
	}
}
