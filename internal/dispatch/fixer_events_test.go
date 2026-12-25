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
