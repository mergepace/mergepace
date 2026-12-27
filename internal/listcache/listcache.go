// Package listcache keeps one slow-to-build list (such as "your
// repositories") fresh without letting page loads pile up on it: one fetch
// at a time, with its own deadline; callers wait at most as long as their
// own request allows and otherwise get the previous list; failures are
// remembered briefly so a broken listing isn't retried on every page load.
package listcache

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/safe"
)

// errPanic is the failure kept when a fetch panicked (logged by safe.Do).
var errPanic = errors.New("reading the list stopped unexpectedly")

// Cache holds one list.
type Cache struct {
	TTL     time.Duration // how long a list is fresh
	FailTTL time.Duration // how long a failure is remembered
	Timeout time.Duration // how long one fetch may take
	Now     func() time.Time

	mu      sync.Mutex
	list    []string
	at      time.Time
	failAt  time.Time
	err     error
	loading chan struct{}
	gen     uint64
}

// Reset drops the list; a fetch in flight won't store its (older) answer.
func (c *Cache) Reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.list, c.at, c.failAt, c.err = nil, time.Time{}, time.Time{}, nil
	c.gen++
}

// ResetIf is Reset when the list is one that old says may be out of date, or
// when there is none yet (one being fetched may be).
func (c *Cache) ResetIf(old func(list []string) bool) {
	c.mu.Lock()
	kept := c.list != nil && !old(c.list)
	c.mu.Unlock()
	if !kept {
		c.Reset()
	}
}

func (c *Cache) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

// Get returns the list, fetching it if it's stale. While a fetch runs past
// ctx, it returns the previous list (possibly nil) and no error.
func (c *Cache) Get(ctx context.Context, fetch func(context.Context) ([]string, error)) ([]string, error) {
	out, _, err := c.GetLoaded(ctx, fetch)
	return out, err
}

// GetLoaded is Get that also says whether the list was loaded: false when
// no fetch has finished well since the cache was made or reset (ctx ended
// before the first one did, or it failed), so an empty list isn't mistaken
// for "nothing there". It can also say false to a caller whose ctx is still
// alive: when Reset runs during the first fetch, that fetch's answer is
// dropped and the waiting caller sees an empty cache.
func (c *Cache) GetLoaded(ctx context.Context, fetch func(context.Context) ([]string, error)) ([]string, bool, error) {
	c.mu.Lock()
	now := c.now()
	if c.list != nil && now.Sub(c.at) < c.TTL {
		out := append([]string(nil), c.list...)
		c.mu.Unlock()
		return out, true, nil
	}
	if c.err != nil && now.Sub(c.failAt) < c.FailTTL {
		out, loaded, err := c.copyLocked(), c.list != nil, c.err
		c.mu.Unlock()
		return out, loaded, err
	}
	wait := c.loading
	if wait == nil {
		wait = make(chan struct{})
		c.loading = wait
		gen := c.gen
		go c.load(fetch, wait, gen)
	}
	c.mu.Unlock()

	select {
	case <-wait:
	case <-ctx.Done():
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	out, loaded := c.copyLocked(), c.list != nil
	if c.err != nil && c.now().Sub(c.failAt) < c.FailTTL {
		return out, loaded, c.err
	}
	return out, loaded, nil
}

// copyLocked copies the list, nil when there is none; c.mu is held.
func (c *Cache) copyLocked() []string {
	if c.list == nil {
		return nil
	}
	return append([]string(nil), c.list...)
}

func (c *Cache) load(fetch func(context.Context) ([]string, error), done chan struct{}, gen uint64) {
	ctx, cancel := context.WithTimeout(context.Background(), c.Timeout)
	defer cancel()
	var list []string
	var err error
	// A fetch that panics counts as a failed one: whoever waits is let go,
	// and the next call after FailTTL loads again.
	if safe.Do("list cache", func() { list, err = fetch(ctx) }) {
		list, err = nil, errPanic
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	defer close(done)
	c.loading = nil
	if c.gen != gen {
		return // reset meanwhile
	}
	if err != nil {
		c.err, c.failAt = err, c.now()
		return
	}
	if list == nil {
		list = []string{}
	}
	c.list, c.at, c.err = list, c.now(), nil
}
