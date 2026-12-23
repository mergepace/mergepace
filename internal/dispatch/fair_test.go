package dispatch

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func TestOrgOf(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{"Acme/App": "acme", "acme/app": "acme", "solo": "solo", "": ""} {
		if got := orgOf(in); got != want {
			t.Errorf("orgOf(%q) = %q, want %q", in, got, want)
		}
	}
}

// The next free slot goes to the organization with the fewest runs going,
// not to whoever asked first.
func TestFairSlotsFewestRunsGoingFirst(t *testing.T) {
	t.Parallel()
	f := newFairSlots(2)
	ctx := context.Background()
	first, second := f.acquire(ctx, "big"), f.acquire(ctx, "big")
	if !first || !second {
		t.Fatal("free slots weren't given at once")
	}
	got := make(chan string, 10)
	wait := func(org string) {
		go func() {
			if f.acquire(ctx, org) {
				got <- org
			}
		}()
		waitFor(t, func() bool {
			f.mu.Lock()
			defer f.mu.Unlock()
			n := 0
			for _, q := range f.queued {
				n += len(q)
			}
			return n > 0 && len(f.queued[org]) > 0
		})
	}
	// Five more of big's runs ask first, then small's.
	for range 5 {
		wait("big")
	}
	wait("small")
	f.release("big")
	if org := <-got; org != "small" {
		t.Fatalf("the first free slot went to %s, want small", org)
	}
	// big has one going, small one: they tie, and big asked first.
	f.release("small")
	if org := <-got; org != "big" {
		t.Fatalf("the next slot went to %s, want big", org)
	}
}

// Organizations that tie take turns.
func TestFairSlotsTakeTurns(t *testing.T) {
	t.Parallel()
	f := newFairSlots(1)
	ctx := context.Background()
	if !f.acquire(ctx, "x") {
		t.Fatal("a free slot wasn't given")
	}
	var mu sync.Mutex
	var order []string
	var wg sync.WaitGroup
	// Queue a, a, a, b, b, c in that order, one at a time.
	seq := []string{"a", "a", "a", "b", "b", "c"}
	for i, org := range seq {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if f.acquire(ctx, org) {
				mu.Lock()
				order = append(order, org)
				mu.Unlock()
				f.release(org)
			}
		}()
		waitFor(t, func() bool {
			f.mu.Lock()
			defer f.mu.Unlock()
			return countQueued(f) == i+1
		})
	}
	f.release("x")
	wg.Wait()
	want := []string{"a", "b", "c", "a", "b", "a"}
	if fmt.Sprint(order) != fmt.Sprint(want) {
		t.Fatalf("order %v, want %v", order, want)
	}
}

func countQueued(f *fairSlots) int {
	n := 0
	for _, q := range f.queued {
		n += len(q)
	}
	return n
}

// A run that stops waiting (the loop ends) leaves the queue, and a slot
// handed to it just then goes on to the next run.
func TestFairSlotsCancelledWaitLeaves(t *testing.T) {
	t.Parallel()
	f := newFairSlots(1)
	if !f.acquire(context.Background(), "a") {
		t.Fatal("a free slot wasn't given")
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan bool)
	go func() { done <- f.acquire(ctx, "b") }()
	waitFor(t, func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return countQueued(f) == 1
	})
	cancel()
	if <-done {
		t.Fatal("a cancelled wait got a slot")
	}
	f.mu.Lock()
	left, turns := countQueued(f), len(f.turns)
	f.mu.Unlock()
	if left != 0 || turns != 0 {
		t.Fatalf("after the cancel: %d queued, %d turns", left, turns)
	}
	f.release("a")
	if !f.acquire(context.Background(), "c") {
		t.Fatal("the slot didn't come back")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.free != 0 || f.going["c"] != 1 || f.going["a"] != 0 {
		t.Fatalf("free %d, going %v", f.free, f.going)
	}
}

// The simulator's case for dispatcher time (#722): one organization with
// many repositories due at once (the dispatcher's share of its 5,000
// waits: 50 repositories at 100 each, and more besides) next to ten small
// organizations. Each small organization's run starts within a few runs'
// time of its kick, instead of behind all of the large one's.
func TestLoopSmallOrganizationsKeepTheirStartLatency(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t)
		const bigRepos, runFor = 400, 5 * time.Millisecond
		var mu sync.Mutex
		// started holds each repository's place in the order its run started,
		// so the check below counts runs, not wall-clock time (CI machines vary).
		started := map[string]int{}
		// No launchers: each run notes the repository's plan and ends.
		h.runner.NotePlan = func(_ context.Context, repo string) {
			mu.Lock()
			if _, ok := started[repo]; !ok {
				started[repo] = len(started)
			}
			mu.Unlock()
			time.Sleep(runFor)
		}
		h.runner.KickDelay = time.Millisecond
		h.runner.second = time.Hour // no backstop: only the kicks below run
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := make(chan struct{})
		go func() {
			h.runner.Loop(ctx, func(context.Context) []string { return nil })
			close(done)
		}()
		waitFor(t, func() bool {
			h.runner.mu.Lock()
			defer h.runner.mu.Unlock()
			return h.runner.loopCtx != nil
		})
		for i := range bigRepos {
			h.runner.Kick(fmt.Sprintf("big/repo-%d", i))
		}
		// The large organization's runs are queued before the small ones ask.
		waitFor(t, func() bool {
			h.runner.slots.mu.Lock()
			defer h.runner.slots.mu.Unlock()
			return countQueued(h.runner.slots) >= bigRepos/2
		})
		var small []string
		for i := range 10 {
			repo := fmt.Sprintf("small-%d/app", i)
			small = append(small, repo)
			h.runner.Kick(repo)
		}
		waitFor(t, func() bool {
			mu.Lock()
			defer mu.Unlock()
			for _, r := range small {
				if _, ok := started[r]; !ok {
					return false
				}
			}
			return true
		})
		mu.Lock()
		lastSmall := 0
		for _, r := range small {
			lastSmall = max(lastSmall, started[r])
		}
		bigBefore := 0
		for i := range bigRepos {
			if at, ok := started[fmt.Sprintf("big/repo-%d", i)]; ok && at < lastSmall {
				bigBefore++
			}
		}
		mu.Unlock()
		// Behind all of the large organization's runs, the last small one would
		// start after about bigRepos runs. Fairly shared, it starts after about
		// 10 runs of its own and the few already running (MaxRuns): so at most
		// a quarter of the large organization's runs may start before it.
		if bigBefore > bigRepos/4 {
			t.Errorf("%d of the large organization's runs started before the last small organization's run (want at most %d): the small ones didn't go first", bigBefore, bigRepos/4)
		}
		cancel()
		<-done
	})
}
