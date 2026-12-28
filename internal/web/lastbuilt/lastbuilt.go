// Package lastbuilt keeps the last finished answer of something slow to work
// out, so a page shows it at once while a new one is made behind it (the
// Report's numbers). It is in this copy's memory only and bounded; what an
// answer depends on belongs in its key, so a change of it finds nothing kept.
package lastbuilt

import (
	"context"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/listcache"
)

// Kept is the last answer for each key, and the builds under way: at most
// one for a key. Make it with New.
type Kept[K comparable, V any] struct {
	last *listcache.LRU[K, Built[V]]
	mu   sync.Mutex
	runs map[K]*run[V]
}

// Built is an answer and when it was made.
type Built[V any] struct {
	V  V
	At time.Time
}

type run[V any] struct {
	done chan struct{}
	b    Built[V]
	ok   bool // set before done closes; false when the build crashed
}

// New keeps at most total answers, at most share of them in one group.
func New[K comparable, V any](total, share int, group func(K) string) *Kept[K, V] {
	return &Kept[K, V]{last: listcache.NewLRU[K, Built[V]](total, share, group), runs: map[K]*run[V]{}}
}

// Ask is one request for an answer.
type Ask[V any] struct {
	// Build makes the answer; keep is false for one not worth keeping (a read
	// that failed). It runs in Go, for at most Limit, and goes on when the
	// request that started it ends.
	Build func(ctx context.Context) (v V, keep bool)
	Go    func(func())
	Limit time.Duration
	Now   func() time.Time
	// Oldest is the oldest kept answer this request may get, and Late says
	// when it stops waiting for the new one and takes it.
	Oldest time.Duration
	Late   func() <-chan time.Time
}

// Get is key's new answer. When it takes longer than a.Late and one no older
// than a.Oldest is kept, it is that one, and the new one is kept when it is
// ready. ok is false when ctx ended first or the build crashed.
func (k *Kept[K, V]) Get(ctx context.Context, key K, a Ask[V]) (b Built[V], ok bool) {
	r := k.join(ctx, key, a)
	if old, has := k.last.Get(key); has && a.Now().Sub(old.At) <= a.Oldest {
		select {
		case <-r.done:
		case <-ctx.Done():
			return b, false
		case <-a.Late():
			return old, true
		}
		return r.b, r.ok
	}
	select {
	case <-r.done:
		return r.b, r.ok
	case <-ctx.Done():
		return b, false
	}
}

// join is the build of key under way, or a new one.
func (k *Kept[K, V]) join(ctx context.Context, key K, a Ask[V]) *run[V] {
	k.mu.Lock()
	defer k.mu.Unlock()
	if r := k.runs[key]; r != nil {
		return r
	}
	r := &run[V]{done: make(chan struct{})}
	k.runs[key] = r
	base := context.WithoutCancel(ctx)
	a.Go(func() {
		ctx, cancel := context.WithTimeout(base, a.Limit)
		defer cancel()
		defer func() { // however the build ends, a panic included
			k.mu.Lock()
			delete(k.runs, key)
			k.mu.Unlock()
			close(r.done)
		}()
		at := a.Now()
		v, keep := a.Build(ctx)
		r.b, r.ok = Built[V]{V: v, At: at}, true
		if keep {
			k.last.Put(key, r.b)
		}
	})
	return r
}
