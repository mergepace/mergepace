package slot

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// burst sends n pieces of work of a second each to 8 places at once and
// says how many were turned away and the most that ran together.
func burst(t *testing.T, n int, wait time.Duration) (refused, most int32) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		slots := make(chan struct{}, 8)
		var no, now, peak atomic.Int32
		var wg sync.WaitGroup
		for range n {
			wg.Go(func() {
				release, ok := Take(t.Context(), slots, wait)
				if !ok {
					no.Add(1)
					return
				}
				defer release()
				c := now.Add(1)
				for p := peak.Load(); c > p && !peak.CompareAndSwap(p, c); p = peak.Load() {
				}
				time.Sleep(time.Second)
				now.Add(-1)
			})
		}
		wg.Wait()
		refused, most = no.Load(), peak.Load()
		if len(slots) != 0 {
			t.Errorf("%d places still taken", len(slots))
		}
	})
	return refused, most
}

func TestTakeBurst(t *testing.T) {
	t.Parallel()

	if refused, _ := burst(t, 40, 0); refused != 32 {
		t.Errorf("without a wait %d of 40 were turned away, want 32", refused)
	}
	refused, most := burst(t, 40, 4500*time.Millisecond)
	if refused != 0 || most != 8 {
		t.Errorf("with a wait %d of 40 were turned away and %d ran at once, want 0 and 8", refused, most)
	}
	// The wait has an end: 8 a second for 4.5 seconds is 40.
	if refused, _ := burst(t, 60, 4500*time.Millisecond); refused != 20 {
		t.Errorf("%d of 60 were turned away, want 20", refused)
	}
}

func TestTakeStopsWaiting(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		slots := make(chan struct{}, 1)
		slots <- struct{}{}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		began := time.Now()
		if _, ok := Take(ctx, slots, time.Minute); ok {
			t.Error("took a place that isn't free")
		}
		if d := time.Since(began); d != time.Second {
			t.Errorf("waited %v after the caller left, want 1s", d)
		}
	})
}
