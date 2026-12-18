package setupcheck

import (
	"context"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// slowReads makes the first n reads take d each.
func slowReads(c *fakeClock, n int, d time.Duration) func(string) {
	reads := 0
	return func(string) {
		reads++ // reads run one at a time (Parallel 1)
		if reads <= n {
			c.Advance(d)
		}
	}
}

func wantWaits(t *testing.T, name string, got []time.Duration, want ...time.Duration) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: waits %v, want %v", name, got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("%s: waits %v, want %v", name, got, want)
		}
	}
}

func TestSlowRoundLengthensTheNextAndShrinksBack(t *testing.T) {
	c := &fakeClock{now: runAt}
	h := &fakeHost{repos: []string{"acme/a", "acme/b", "acme/c"}}
	h.onRead = slowReads(c, 3, 10*time.Minute) // round 1: 30 minutes of checks
	var logs logBuffer
	r := &Runner{Host: h, Parallel: 1, Log: logs.logger()}
	runFor(t, r, h, c, 3)

	// Round 2 spreads its starts over 30 minutes (the clock doesn't move
	// while Run waits, so each wait is from the round's start).
	wantWaits(t, "round 2", c.round(1), 10*time.Minute, 20*time.Minute, 30*time.Minute)
	// Its checks were quick, so round 3 is back to 15 minutes.
	wantWaits(t, "round 3", c.round(2), 5*time.Minute, 10*time.Minute, 15*time.Minute)

	out := logs.String()
	if n := strings.Count(out, "each round now takes 30m0s"); n != 1 {
		t.Errorf("logged the longer round %d times, want once:\n%s", n, out)
	}
	if n := strings.Count(out, "fit in a round again"); n != 1 {
		t.Errorf("logged going back %d times, want once:\n%s", n, out)
	}
}

func TestLongerRoundIsCappedAndLoggedOnce(t *testing.T) {
	c := &fakeClock{now: runAt}
	h := &fakeHost{repos: []string{"acme/a", "acme/b", "acme/c"}}
	h.onRead = slowReads(c, 6, 40*time.Minute) // rounds 1 and 2: 2 hours of checks each
	var logs logBuffer
	r := &Runner{Host: h, Parallel: 1, Log: logs.logger()}
	runFor(t, r, h, c, 3)

	// At most 4 × 15 minutes.
	wantWaits(t, "round 3", c.round(2), 20*time.Minute, 40*time.Minute, time.Hour)
	out := logs.String()
	if n := strings.Count(out, "each round now takes 1h0m0s"); n != 1 {
		t.Errorf("logged the longer round %d times, want once across two slow rounds:\n%s", n, out)
	}
	// Only round 3's quick checks bring it back.
	if n := strings.Count(out, "fit in a round again"); n != 1 {
		t.Errorf("logged going back %d times, want once (after round 3):\n%s", n, out)
	}
}

func TestParallelChecksShareTheRound(t *testing.T) {
	// Four repositories, 20 minutes each, two at a time: 40 minutes.
	r := &Runner{Parallel: 2}
	if got, _ := r.nextRound(max(4*20*time.Minute/2, 20*time.Minute), false, 4); got != 40*time.Minute {
		t.Fatalf("round %s, want 40m", got)
	}
	if got, stretched := r.nextRound(15*time.Minute, true, 4); got != DefaultEvery || stretched {
		t.Fatalf("round %s (stretched %v), want 15m", got, stretched)
	}
	if got, _ := r.nextRound(15*time.Minute+time.Millisecond, false, 4); got != 15*time.Minute+time.Second {
		t.Fatalf("round %s, want rounded up to 15m1s", got)
	}
}

// twoSlotRound runs runRound over four repositories with two slots, on a
// manual clock, where each check takes each on the clock: the first two
// checks start at the same time and finish after each, then the other two
// start (when the slots free) and take each too. Reads are held until the
// test releases them, so the clock only moves between them.
func twoSlotRound(t *testing.T, each time.Duration) (needed time.Duration, ok bool) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) { needed, ok = twoSlotRoundIn(t, each) })
	return needed, ok
}

func twoSlotRoundIn(t *testing.T, each time.Duration) (needed time.Duration, ok bool) {
	t.Helper()
	repos := []string{"acme/a", "acme/b", "acme/c", "acme/d"}
	gates := map[string]chan struct{}{}
	for _, repo := range repos {
		gates[repo] = make(chan struct{})
	}
	h := &fakeHost{repos: repos, onRead: func(repo string) { <-gates[repo] }}
	clock := &manualClock{t: runAt}
	r := &Runner{
		Host:     h,
		Parallel: 2,
		Now:      clock.Now,
		After: func(time.Duration) <-chan time.Time { // the starts need no real pause
			ch := make(chan time.Time, 1)
			ch <- runAt
			return ch
		},
	}

	type outcome struct {
		needed time.Duration
		ok     bool
	}
	res := make(chan outcome, 1)
	var wg sync.WaitGroup
	go func() {
		n, ok := r.runRound(context.Background(), &wg, repos, DefaultEvery)
		res <- outcome{n, ok}
	}()

	// a and b start now.
	waitUntil(t, "a and b to start", func() bool { return h.inFlightNow() == 2 })
	clock.Advance(each)
	close(gates["acme/a"])
	close(gates["acme/b"])

	// c and d start once a and b have freed their slots, and take each too.
	waitUntil(t, "c and d to start", func() bool { return h.readCount() == 4 && h.inFlightNow() == 2 })
	clock.Advance(each)
	close(gates["acme/c"])
	close(gates["acme/d"])

	synctest.Wait()
	select {
	case got := <-res:
		return got.needed, got.ok
	default:
		t.Fatal("runRound didn't return")
		return 0, false
	}
}

func TestRunRoundSharesTheRoundOverTwoSlots(t *testing.T) {
	// Four checks of 20 minutes, two at a time: 80 minutes of work over two
	// slots is 40 minutes, longer than the longest check.
	needed, ok := twoSlotRound(t, 20*time.Minute)
	if !ok || needed != 40*time.Minute {
		t.Fatalf("needed %s (ok %v), want 40m", needed, ok)
	}
	r := &Runner{Parallel: 2}
	if got, _ := r.nextRound(needed, false, 4); got != 40*time.Minute {
		t.Fatalf("next round %s, want 40m", got)
	}
}

func TestRunRoundLongerRoundIsCappedAtFourTimesEvery(t *testing.T) {
	// Four checks of 2 hours, two at a time: 4 hours of work over two slots,
	// so the next round is capped at 4 × 15 minutes.
	needed, ok := twoSlotRound(t, 2*time.Hour)
	if !ok || needed != 4*time.Hour {
		t.Fatalf("needed %s (ok %v), want 4h", needed, ok)
	}
	r := &Runner{Parallel: 2}
	if got, stretched := r.nextRound(needed, false, 4); got != time.Hour || !stretched {
		t.Fatalf("next round %s (stretched %v), want 1h capped", got, stretched)
	}
}
