package listcache

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestOneFetchAtATime(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := &Cache{TTL: time.Minute, FailTTL: time.Minute, Timeout: time.Second}
		var calls atomic.Int32
		fetch := func(context.Context) ([]string, error) {
			calls.Add(1)
			time.Sleep(50 * time.Millisecond)
			return []string{"a/b"}, nil
		}
		var wg sync.WaitGroup
		for i := 0; i < 20; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if l, err := c.Get(context.Background(), fetch); err != nil || len(l) != 1 {
					t.Errorf("got %v %v", l, err)
				}
			}()
		}
		wg.Wait()
		if calls.Load() != 1 {
			t.Fatalf("%d fetches, want 1", calls.Load())
		}
	})
}

func TestFailuresAreRemembered(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := &Cache{TTL: time.Minute, FailTTL: time.Minute, Timeout: time.Second}
		var calls atomic.Int32
		fetch := func(context.Context) ([]string, error) { calls.Add(1); return nil, errors.New("down") }
		for i := 0; i < 5; i++ {
			if _, err := c.Get(context.Background(), fetch); err == nil {
				t.Fatal("no error")
			}
		}
		if calls.Load() != 1 {
			t.Fatalf("%d fetches after a failure, want 1", calls.Load())
		}
	})
}

func TestSlowFetchDoesntHoldTheRequest(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := &Cache{TTL: time.Minute, FailTTL: time.Minute, Timeout: 5 * time.Second}
		release := make(chan struct{})
		fetch := func(context.Context) ([]string, error) { <-release; return []string{"x/y"}, nil }
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()
		start := time.Now()
		if l, err := c.Get(ctx, fetch); l != nil || err != nil || time.Since(start) > time.Second {
			t.Fatalf("got %v %v after %v", l, err, time.Since(start))
		}
		close(release)
		synctest.Wait()
		if l, _ := c.Get(context.Background(), fetch); len(l) != 1 {
			t.Fatalf("the background fetch wasn't kept: %v", l)
		}
	})
}

func TestResetDropsAnswerInFlight(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := &Cache{TTL: time.Minute, FailTTL: time.Minute, Timeout: time.Second}
		release := make(chan struct{})
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
		defer cancel()
		c.Get(ctx, func(context.Context) ([]string, error) { <-release; return []string{"old/one"}, nil })
		c.Reset()
		close(release)
		synctest.Wait()
		l, _ := c.Get(context.Background(), func(context.Context) ([]string, error) { return []string{"new/one"}, nil })
		if len(l) != 1 || l[0] != "new/one" {
			t.Fatalf("got %v, want the list fetched after the reset", l)
		}
	})
}

// Issue #823: GetLoaded tells an empty list that was read from one that
// isn't known yet.
func TestGetLoaded(t *testing.T) {
	c := &Cache{TTL: time.Minute, FailTTL: time.Minute, Timeout: 5 * time.Second}
	release := make(chan struct{})
	slow := func(context.Context) ([]string, error) { <-release; return nil, nil }
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if l, loaded, err := c.GetLoaded(ctx, slow); l != nil || loaded || err != nil {
		t.Fatalf("before the first read: got %v %v %v, want not loaded", l, loaded, err)
	}
	close(release)
	if l, loaded, err := c.GetLoaded(context.Background(), slow); len(l) != 0 || !loaded || err != nil {
		t.Fatalf("after the first read: got %v %v %v, want an empty loaded list", l, loaded, err)
	}
	// A request that already ended still gets the loaded list.
	if l, loaded, err := c.GetLoaded(ctx, slow); len(l) != 0 || !loaded || err != nil {
		t.Fatalf("ended request: got %v %v %v, want an empty loaded list", l, loaded, err)
	}
	c.Reset()
	fail := func(context.Context) ([]string, error) { return nil, errors.New("down") }
	if _, loaded, err := c.GetLoaded(context.Background(), fail); loaded || err == nil {
		t.Fatalf("failed read after a reset: loaded %v, err %v", loaded, err)
	}
}

// A fetch that panics lets everyone waiting go, and the list is read again
// once the failure is forgotten.
func TestFetchThatPanics(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := &Cache{TTL: time.Minute, FailTTL: time.Minute, Timeout: time.Second}
		if _, loaded, err := c.GetLoaded(context.Background(), func(context.Context) ([]string, error) { panic("bad list") }); err == nil || loaded {
			t.Fatalf("got loaded %v, err %v; want a failure", loaded, err)
		}
		time.Sleep(2 * time.Minute)
		l, err := c.Get(context.Background(), func(context.Context) ([]string, error) { return []string{"a/b"}, nil })
		if err != nil || len(l) != 1 {
			t.Fatalf("after the failure: %v %v", l, err)
		}
	})
}
