package web

import (
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/lease"
)

// A claim given back because its run stopped calling in (#62) shows on the
// board's history with the reason, and its run is told so in words.
func TestStalledClaimShowsReasonAndTellsTheRun(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC)
	s := &Server{Events: &events.Log{}, Now: func() time.Time { return now }}
	s.ClaimEvent(lease.StalledKind, lease.Lease{Repo: "acme/app", Agent: "octo/b1", Task: "#3"})
	r := s.Events.Recent("acme/app", 1)
	if len(r) != 1 || r[0].Kind != events.ClaimReleased {
		t.Fatalf("event %+v, want claim_released", r)
	}
	if got := eventText(r[0]); !strings.Contains(got, "given back: the run stopped calling in") {
		t.Errorf("history says %q", got)
	}
	if got := stopSentence(lease.EndStalled, "#3"); !strings.Contains(got, "stopped calling Mergepace") || !strings.Contains(got, "end this run") {
		t.Errorf("the run is told %q", got)
	}
}
