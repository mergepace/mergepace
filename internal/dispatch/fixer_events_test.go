package dispatch

import (
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
)

func TestFixerEvents(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	st := Start{ID: "s-1", Role: RoleBuilder, Rule: RuleCIFailing, PR: 7, Task: "#70", At: t0, Ended: true, EndedAt: t0.Add(20 * time.Minute)}
	got := FixerEvents("o/r", t0.Add(-time.Hour), []Start{st}, nil)
	if len(got) != 2 || got[0].Kind != events.FixerStarted || got[1].Kind != events.FixerEnded || got[1].Task != "#70" {
		t.Fatalf("started and ended without a push: %+v", got)
	}
	push := []events.Event{{Kind: events.PRPushed, PR: 7, At: t0.Add(10 * time.Minute)}}
	if got := FixerEvents("o/r", t0.Add(-time.Hour), []Start{st}, push); len(got) != 1 || got[0].Kind != events.FixerStarted {
		t.Fatalf("a push means no end line: %+v", got)
	}
	if got := FixerEvents("o/r", t0.Add(-time.Hour), []Start{st}, got2(FixerEvents("o/r", t0.Add(-time.Hour), []Start{st}, nil))); len(got) != 0 {
		t.Fatalf("recorded once: %+v", got)
	}
	if got := FixerEvents("o/r", t0.Add(time.Hour), []Start{st}, nil); len(got) != 0 {
		t.Fatalf("older starts read as before: %+v", got)
	}
	rev := st
	rev.Role, rev.Rule = RoleReviewer, RuleReview
	if got := FixerEvents("o/r", t0.Add(-time.Hour), []Start{rev}, nil); len(got) != 0 {
		t.Fatalf("a reviewer is no fixer: %+v", got)
	}
}

func got2(e []events.Event) []events.Event { return e }

// In a busy repository a fixer's events leave the kept events after
// events.KeepLongerFor. They must not be recorded again: each run did, and
// the copies filled the database.
func TestFixerEventsNotRecordedAgainOnceTheyLeaveTheList(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	since := now.Add(-events.KeepLongerFor)
	st := Start{ID: "s-1", Role: RoleBuilder, Rule: RuleCIFailing, PR: 7, At: since.Add(-time.Hour), Ended: true, EndedAt: since.Add(-time.Minute)}
	if got := FixerEvents("o/r", since, []Start{st}, nil); len(got) != 0 {
		t.Fatalf("both older than the list reaches: %+v", got)
	}
	st.EndedAt = since.Add(time.Minute)
	if got := FixerEvents("o/r", since, []Start{st}, nil); len(got) != 1 || got[0].Kind != events.FixerEnded {
		t.Fatalf("started before the list, ended within it: %+v, want only the end", got)
	}
}

// The recording and the event log together: a busy repository's log drops a
// fixer's events, and later runs add none.
func TestFixerEventsBusyRepository(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	log := &events.Log{}
	added := 0
	log.OnAdd = func(e events.Event) {
		if e.Kind == events.FixerStarted || e.Kind == events.FixerEnded {
			added++
		}
	}
	st := Start{ID: "s-1", Role: RoleBuilder, Rule: RuleCIFailing, PR: 7, At: t0, Ended: true, EndedAt: t0.Add(time.Minute)}
	record := func(now time.Time) { recordFixerEvents(log, "o/r", now, []Start{st}) }
	record(t0.Add(2 * time.Minute))
	for i := range 3 * events.KeepLongerPerRepo {
		log.Add(events.Event{At: t0.Add(4*time.Hour + time.Duration(i)*time.Second), Repo: "o/r", Kind: events.PRPushed, PR: i + 10})
	}
	for _, e := range log.KeptLonger("o/r") {
		if e.Kind == events.FixerStarted {
			t.Fatal("test setup: the fixer's event is still in the list")
		}
	}
	for i := range 5 {
		record(t0.Add(5*time.Hour + time.Duration(i)*time.Minute))
	}
	if added != 2 {
		t.Fatalf("recorded %d fixer events, want 2 (started, ended)", added)
	}
}
