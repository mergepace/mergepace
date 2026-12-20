package setupcheck

import (
	"context"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func TestNeverMoreThanParallelAtOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var repos []string
		for i := 0; i < 10; i++ {
			repos = append(repos, "acme/r"+string(rune('a'+i)))
		}
		c := &fakeClock{now: runAt}
		h := &fakeHost{repos: repos, hold: make(chan struct{})}
		r := &Runner{Host: h, Parallel: 3}
		wait := startFor(t, r, h, c, 1)
		synctest.Wait() // three checks run and the rest wait: a fourth would have started by now
		if n := h.inFlightNow(); n != 3 {
			t.Fatalf("%d checks at once before any finished, want 3", n)
		}
		close(h.hold)
		wait()
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.most != 3 {
			t.Fatalf("at most %d checks at once, want 3", h.most)
		}
		if len(h.reads) < len(repos) {
			t.Fatalf("%d reads, want every repository checked", len(h.reads))
		}
	})
}

func TestRoundDoesntCheckARepositoryBeingRefreshed(t *testing.T) {
	t.Parallel()
	started, release := make(chan struct{}, 2), make(chan struct{})
	waiting := make(chan string, 1)
	c := &fakeClock{now: runAt}
	h := &fakeHost{repos: []string{"acme/a"}, onRead: func(string) { started <- struct{}{}; <-release }}
	r := &Runner{Host: h, Now: c.Now, onLockWait: func(repo string) { waiting <- repo }}
	refreshed := make(chan error, 1)
	go func() {
		_, err := r.Refresh(context.Background(), "acme/a")
		refreshed <- err
	}()
	<-started // Refresh's read is under way
	wait := startFor(t, r, h, c, 1)
	select {
	case <-waiting: // the round reached the repository's lock and waits there
	case <-time.After(10 * time.Second): // only a broken run gets here
		t.Fatal("the round never waited for the repository's lock")
	}
	close(release)
	wait()
	if err := <-refreshed; err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.overlap {
		t.Fatal("one repository was read twice at once")
	}
	if len(h.reads) < 2 {
		t.Fatalf("%d reads, want Refresh's and the round's", len(h.reads))
	}
}

func TestCancelStopsEveryWorker(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := &fakeHost{repos: []string{"acme/a", "acme/b", "acme/c", "acme/d", "acme/e"}, hold: make(chan struct{})}
		c := &fakeClock{now: runAt, stopAfter: 100}
		r := &Runner{Host: h, Parallel: 4, Now: c.Now, After: c.After}
		noStart(r)
		ctx, cancel := context.WithCancel(context.Background())
		var wg sync.WaitGroup
		wg.Go(func() { r.Run(ctx) })
		synctest.Wait()
		if n := h.inFlightNow(); n != 4 {
			t.Fatalf("%d checks running, want 4 before the cancel", n)
		}
		cancel()
		wg.Wait() // Run returns: no worker is left
		if n := h.inFlightNow(); n != 0 {
			t.Fatalf("%d checks still running after Run returned", n)
		}
	})
}
