package groupconnect

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/integration/oauthclient"
	"github.com/mergepace/mergepace/internal/listcache"
)

const (
	ownsFor  = 5 * time.Minute // how long a page uses an answer, as the main host's
	ownsMost = 10000           // answers kept in all
	ownsEach = 100             // and for one session
)

// ownsKey is one question: does the person of the session own the group?
type ownsKey struct{ session, host, group string }

type ownsAnswer struct {
	yes bool
	at  time.Time
}

// owned keeps the answers a page may use.
type owned struct {
	once sync.Once
	kept *listcache.LRU[ownsKey, ownsAnswer]
	mu   sync.Mutex
	busy map[ownsKey]bool // reads under way: one for many visits
}

func (o *owned) answers() *listcache.LRU[ownsKey, ownsAnswer] {
	o.once.Do(func() {
		o.kept = listcache.NewLRU[ownsKey, ownsAnswer](ownsMost, ownsEach, func(k ownsKey) string { return k.session })
	})
	return o.kept
}

// Owns reports whether the person whose web session has this hash is Owner
// of the group with ID group on host, asked of that host with their own
// sign-in there: an ID of one host is never compared with another's. False,
// with no error, for someone who isn't signed in with it and for a host this
// server doesn't list. fresh asks the host again (every change); a page may
// use an answer up to ownsFor old. An error is a host that can't answer now:
// not an owner either.
func (h *Handler) Owns(ctx context.Context, session, host, group string, fresh bool) (bool, error) {
	if h == nil || h.Tokens == nil || session == "" || group == "" {
		return false, nil
	}
	for _, at := range h.Hosts {
		if at.ID != host || at.Owns == nil {
			continue
		}
		key := ownsKey{session, host, group}
		if a, ok := h.owned.answers().Get(key); ok && !fresh && h.now().Sub(a.at) < ownsFor {
			return a.yes, nil
		}
		token, err := h.Tokens.Token(ctx, session, host)
		if errors.Is(err, oauthclient.ErrSignInAgain) {
			return false, nil // not kept: they may sign in with it any moment
		}
		if err != nil {
			return false, err
		}
		yes, err := at.Owns(ctx, token, group)
		if err != nil {
			return false, err
		}
		h.owned.answers().Put(key, ownsAnswer{yes, h.now()})
		return yes, nil
	}
	return false, nil
}

// Kept is the answer Owns last got for this question, for a page that must
// not wait for the host: known is false when none is kept, stale when it is
// older than a page uses (ownsFor). It never asks the host.
func (h *Handler) Kept(session, host, group string) (yes, known, stale bool) {
	if h == nil || session == "" || group == "" {
		return false, false, false
	}
	a, ok := h.owned.answers().Get(ownsKey{session, host, group})
	if !ok {
		return false, false, false
	}
	return a.yes, true, h.now().Sub(a.at) >= ownsFor
}

// Refresh reads the answer again for run (the caller's background starter,
// e.g. Server.goBackground), without waiting: a read already under way for
// the same question is not started twice, so many visits make one read.
// wait bounds the read.
func (h *Handler) Refresh(run func(name string, fn func()), session, host, group string, wait time.Duration) {
	if h == nil || session == "" || group == "" {
		return
	}
	key := ownsKey{session, host, group}
	h.owned.mu.Lock()
	if h.owned.busy[key] {
		h.owned.mu.Unlock()
		return
	}
	if h.owned.busy == nil {
		h.owned.busy = map[ownsKey]bool{}
	}
	h.owned.busy[key] = true
	h.owned.mu.Unlock()
	run("groupconnect: read who owns an account", func() {
		defer func() {
			h.owned.mu.Lock()
			delete(h.owned.busy, key)
			h.owned.mu.Unlock()
		}()
		ctx, cancel := context.WithTimeout(context.Background(), wait)
		defer cancel()
		_, _ = h.Owns(ctx, session, host, group, true)
	})
}
