package dispatch

import (
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/interrupted"
)

// A stop for credits that came while no server copy ran, longer ago than a
// few hours, still holds its account at the next run (#1499).
func TestAnOldCreditStopStillHolds(t *testing.T) {
	t.Parallel()
	h, cs := creditHarness(t, "l-octo000000a")
	now := h.clock.Now()
	h.store.mu.Lock()
	h.store.starts[0].At = now.Add(-21 * time.Hour)
	h.store.mu.Unlock()
	cs.stop(interrupted.AccountHold{Account: "octo", Repo: "acme/app", Start: "s-0000000c00", Since: now.Add(-20 * time.Hour), ResetsAt: now.Add(2 * time.Hour)})
	before := len(h.store.made(0))
	h.run()
	if got := h.sentSince(before); len(got) != 0 {
		t.Fatalf("started %v while octo has no credits", got)
	}
	if hold, ok := cs.Hold("octo"); !ok || hold.Freed() {
		t.Fatalf("hold: %+v, %v", hold, ok)
	}
}
