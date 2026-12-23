// Package slot takes one of a fixed number of places for work at once,
// waiting a short time for one when all are taken.
package slot

import (
	"context"
	"time"
)

// Take takes a place in slots, whose capacity is the number of places. It
// takes a free one at once and otherwise waits up to wait for one, or until
// ctx ends. ok says whether it got one; release then gives it back and must
// be called once.
func Take(ctx context.Context, slots chan struct{}, wait time.Duration) (release func(), ok bool) {
	release = func() { <-slots }
	select {
	case slots <- struct{}{}:
		return release, true
	default:
	}
	if wait <= 0 {
		return nil, false
	}
	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case slots <- struct{}{}:
		return release, true
	case <-t.C:
	case <-ctx.Done():
	}
	return nil, false
}
