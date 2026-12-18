package setupcheck

import (
	"slices"
	"testing"
	"testing/synctest"
	"time"
)

func TestChangedTenEventsMakeOneCheck(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := &fakeHost{repos: []string{"o/a"}}
		clock := &manualClock{t: time.Date(2026, 11, 23, 10, 0, 0, 0, time.UTC)}
		g := &gate{}
		defer func() { g.release(); synctest.Wait() }() // let the waiting asks end
		r := &Runner{Host: h, Now: clock.Now, After: g.After}
		for range 10 {
			r.Changed("o/a")
		}
		waitUntil(t, "the check waits", func() bool { return g.count() == 1 })
		if h.readCount() != 0 {
			t.Fatalf("read before the burst settled: %d reads", h.readCount())
		}
		g.release()
		waitUntil(t, "one check", func() bool { return h.readCount() == 1 })
		// The check's time is saved after its read.
		waitUntil(t, "its rows", func() bool { _, _, ok := r.Latest("o/a"); return ok })
		// Events in the next minute wait for the gap since that check.
		r.Changed("o/a")
		waitUntil(t, "the next ask waits", func() bool { return g.count() == 2 })
		g.mu.Lock()
		wait := g.waits[1]
		g.mu.Unlock()
		if wait < eventGap {
			t.Fatalf("a second check was asked %v after the first; want at least %v", wait, eventGap)
		}
	})
}

func TestChangedLeavesUnlistedAlone(t *testing.T) {
	t.Parallel()
	h := &fakeHost{repos: []string{"o/a"}}
	g := &gate{}
	r := &Runner{Host: h, After: g.After}
	r.keepOnly(h.repos)
	r.Changed("o/other")
	if g.count() != 0 {
		t.Fatal("an unlisted repository was scheduled")
	}
}

func TestOpenedChecksOnlyStaleRows(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := &fakeHost{repos: []string{"o/a"}}
		clock := &manualClock{t: time.Date(2026, 11, 23, 10, 0, 0, 0, time.UTC)}
		g := &gate{}
		defer func() { g.release(); synctest.Wait() }() // let the waiting asks end
		r := &Runner{Host: h, Now: clock.Now, After: g.After}
		// Never checked: opening checks.
		r.Opened("o/a")
		waitUntil(t, "the first check", func() bool { return h.readCount() == 1 })
		waitUntil(t, "its rows", func() bool { _, _, ok := r.Latest("o/a"); return ok })
		// Fresh rows: nothing more.
		clock.Advance(visitStale - time.Second)
		r.Opened("o/a")
		// Older rows: checked again, once.
		clock.Advance(2 * time.Second)
		r.Opened("o/a")
		waitUntil(t, "the second check", func() bool { return h.readCount() == 2 })
		if n := h.readCount(); n != 2 {
			t.Fatalf("%d checks; the fresh visit must not read", n)
		}
	})
}

// #5126: an event after a long quiet checks the repository as a visit
// does (Opened): once, and not again while its rows are fresh.
func TestWokenChecksAsAVisit(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := &fakeHost{repos: []string{"o/a"}}
		clock := &manualClock{t: time.Date(2026, 11, 23, 10, 0, 0, 0, time.UTC)}
		g := &gate{}
		defer func() { g.release(); synctest.Wait() }() // let the waiting asks end
		r := &Runner{Host: h, Now: clock.Now, After: g.After}
		r.Woken("o/a")
		waitUntil(t, "the check", func() bool { return h.readCount() == 1 })
		waitUntil(t, "its rows", func() bool { _, _, ok := r.Latest("o/a"); return ok })
		for range 10 {
			r.Woken("o/a")
		}
		if n := h.readCount(); n != 1 {
			t.Fatalf("%d checks; events while the rows are fresh must not read", n)
		}
	})
}

// #5126: in requests mode (Wake set) an event after a long quiet wakes the
// repository's job, which makes the check: the runner reads nothing itself.
func TestWokenWakesTheJobInRequestsMode(t *testing.T) {
	t.Parallel()
	h := &fakeHost{repos: []string{"o/a"}}
	var woke []string
	r := &Runner{Host: h, After: (&gate{}).After, Wake: func(repo string) { woke = append(woke, repo) }}
	r.Woken("o/a")
	if !slices.Equal(woke, []string{"o/a"}) {
		t.Fatalf("woke %v, want o/a once", woke)
	}
	if n := h.readCount(); n != 0 {
		t.Fatalf("%d reads; the woken job makes the check", n)
	}
}
