package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/safe"
)

// webhookKey is a delivery's key in the list of those handled: the SHA-256
// of its event header and body. The delivery ID isn't signed, so it isn't
// part of it: the same signed body sent with a new ID is the same delivery.
func webhookKey(event string, body []byte) string {
	h := sha256.New()
	h.Write([]byte(event))
	h.Write([]byte{0})
	h.Write(body)
	return hex.EncodeToString(h.Sum(nil))
}

// hookReply answers a delivery that changed nothing on purpose: 200, so
// GitHub doesn't count it as failed, with why.
func hookReply(w http.ResponseWriter, msg string) { hookReplyCode(w, http.StatusOK, msg) }

// hookReplyCode is hookReply with another status.
func hookReplyCode(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(code)
	fmt.Fprintln(w, msg)
}

// errHookRetry: part of a state-changing delivery couldn't be checked or
// saved, so it isn't remembered as handled and can be redelivered.
var errHookRetry = errors.New("Mergepace couldn't check or save this delivery just now, so nothing more changed. Redeliver it from the app's Advanced settings on GitHub in a few minutes.")

// WebhookSeenStore remembers, across server copies and restarts, the
// state-changing webhook deliveries claimed and handled
// (store.DB.ClaimWebhookSeen, #1648, #1808). A claim never marked handled
// (its server copy stopped) can be taken over after
// store.WebhookClaimFor; a delivery marked handled can't (#1819). The launcher store implements
// it when the server has a database; while that can't be reached it
// returns ErrNoDatabase, and no state changes. Without one, each copy
// keeps a bounded list in memory.
type WebhookSeenStore interface {
	// ClaimWebhookSeen claims key at now: true when this call claimed it,
	// false when it was claimed or handled already.
	ClaimWebhookSeen(ctx context.Context, key string, now time.Time) (bool, error)
	// ForgetWebhookSeen gives back the claim made on key at now.
	ForgetWebhookSeen(ctx context.Context, key string, now time.Time) error
	// DoneWebhookSeen marks key handled at now.
	DoneWebhookSeen(ctx context.Context, key string, now time.Time) error
}

// webhookSeenWait caps one database call about the deliveries handled.
const webhookSeenWait = 2 * time.Second

// hookSeenKept is how long, and hookSeenMax how many, deliveries a server
// copy remembers in memory (as the database does: 4 days). The oldest go
// first once full.
const (
	hookSeenKept = 4 * 24 * time.Hour
	hookSeenMax  = 10000
)

// claimWebhook claims the delivery with key before it is handled: in this
// copy's memory, then in the database when there is one. claimed is false
// when this or another copy claimed or handled it already. An error means
// the database can't say: the delivery must change nothing. at is the
// claim's time, for unclaimWebhook.
func (s *Server) claimWebhook(ctx context.Context, key string) (at time.Time, claimed bool, err error) {
	at = s.Now()
	seen := s.hooksSeen()
	if !seen.claim(key, at) {
		return at, false, nil
	}
	st, _ := s.Launch.Store.(WebhookSeenStore)
	if st == nil {
		return at, true, nil
	}
	ctx, cancel := context.WithTimeout(ctx, webhookSeenWait)
	defer cancel()
	claimed, err = st.ClaimWebhookSeen(ctx, key, at)
	if err != nil || !claimed {
		// Not this copy's to handle: if the copy that claimed it gives it
		// back, a redelivery here must act.
		seen.forget(key)
	}
	return at, claimed, err
}

// unclaimWebhook gives back the claim made at at on the delivery with key,
// whose handling failed, so a redelivery acts. A claim that can't be given
// back is logged: the delivery then reads as already handled until
// hookSeenKept has passed.
func (s *Server) unclaimWebhook(key string, at time.Time) {
	s.hooksSeen().forget(key)
	st, _ := s.Launch.Store.(WebhookSeenStore)
	if st == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), webhookSeenWait)
	defer cancel()
	if err := st.ForgetWebhookSeen(ctx, key, at); err != nil {
		s.Log.Warn("webhook: couldn't give back the claim on a delivery that failed; redelivering it will say it was already handled", "err", err)
	}
}

// doneTries is how many times doneWebhook tries to mark a delivery
// handled, and doneRetryWait the wait before the second try (doubled
// before each later one), so a database that drops one call right after
// the delivery acted doesn't let a later redelivery act again (#1830).
// doneAtOnce bounds the deliveries being marked at once on one copy.
const (
	doneTries  = 3
	doneAtOnce = 256
)

var doneRetryWait = 100 * time.Millisecond

// doneMarks are the deliveries whose handled mark is being saved, by key:
// at most one goroutine each (#1850).
type doneMarks struct {
	mu      sync.Mutex
	running map[string]bool
	wg      sync.WaitGroup
}

// doneMarks is s's own (perServer.hookDone; its zero value is ready).
func (s *Server) doneMarks() *doneMarks { return &s.per.hookDone }

// stopping is closed when the server shuts down (StopWaits).
func (s *Server) stopping() <-chan struct{} {
	h := &s.hub
	h.mu.Lock()
	defer h.mu.Unlock()
	h.init()
	return h.stop
}

// doneWebhook marks the delivery with key handled, after it acted, so it
// is never taken over as a claim its server copy left (#1819). In this
// copy's memory it stays claimed, which reads the same. The mark is saved
// in the background, so a slow database doesn't hold up the delivery's
// answer (#1850): one goroutine per delivery at most, doneAtOnce on a
// copy. Once the server starts shutting down, the try under way (or the
// first one) still runs, but no try waits to run again. A mark that
// can't be saved after doneTries tries (or isn't tried) is logged: the
// claim then holds for store.WebhookClaimFor, and a redelivery after that
// acts again (today's handlers are safe to repeat).
func (s *Server) doneWebhook(key string) {
	st, _ := s.Launch.Store.(WebhookSeenStore)
	if st == nil {
		return
	}
	dm, now, stop := s.doneMarks(), s.Now(), s.stopping()
	dm.mu.Lock()
	switch {
	case dm.running[key]:
		dm.mu.Unlock()
		return
	case len(dm.running) >= doneAtOnce:
		dm.mu.Unlock()
		s.Log.Warn("webhook: too many deliveries being marked handled at once; redelivering this one more than a few minutes from now acts again")
		return
	}
	if dm.running == nil {
		dm.running = map[string]bool{}
	}
	dm.running[key] = true
	dm.wg.Add(1)
	dm.mu.Unlock()
	safe.Go("webhook: mark handled", func() {
		defer func() {
			dm.mu.Lock()
			delete(dm.running, key)
			dm.mu.Unlock()
			dm.wg.Done()
		}()
		wait := doneRetryWait
		var err error
		for try := range doneTries {
			if try > 0 {
				t := time.NewTimer(wait)
				select {
				case <-t.C:
				case <-stop:
					t.Stop()
					s.Log.Warn("webhook: shutting down before a delivery could be marked handled; redelivering it more than a few minutes from now acts again", "err", err)
					return
				}
				wait *= 2
			}
			ctx, cancel := context.WithTimeout(context.Background(), webhookSeenWait)
			err = st.DoneWebhookSeen(ctx, key, now)
			cancel()
			if err == nil {
				return
			}
		}
		s.Log.Warn("webhook: couldn't mark a delivery handled; redelivering it more than a few minutes from now acts again", "tries", doneTries, "err", err)
	})
}

// seenHooks is a bounded list of deliveries claimed or handled, by key.
type seenHooks struct {
	mu    sync.Mutex
	at    map[string]time.Time // zero: given back
	order []string             // a ring of the keys in at, oldest at next
	next  int
}

// hooksSeen is s's own (perServer.hookSeen; its zero value is ready).
func (s *Server) hooksSeen() *seenHooks { return &s.per.hookSeen }

func (h *seenHooks) has(key string, now time.Time) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.hasLocked(key, now)
}

func (h *seenHooks) hasLocked(key string, now time.Time) bool {
	at, ok := h.at[key]
	return ok && !at.IsZero() && !at.Before(now.Add(-hookSeenKept))
}

// claim notes key at now and returns true, unless key was claimed or
// handled within hookSeenKept: then it returns false.
func (h *seenHooks) claim(key string, now time.Time) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.hasLocked(key, now) {
		return false
	}
	h.noteLocked(key, now)
	return true
}

func (h *seenHooks) note(key string, now time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.noteLocked(key, now)
}

func (h *seenHooks) noteLocked(key string, now time.Time) {
	if h.at == nil {
		h.at = map[string]time.Time{}
	}
	if _, ok := h.at[key]; !ok {
		if len(h.order) < hookSeenMax {
			h.order = append(h.order, key)
		} else {
			delete(h.at, h.order[h.next])
			h.order[h.next] = key
			h.next = (h.next + 1) % hookSeenMax
		}
	}
	h.at[key] = now
}

// forget gives key's claim back. Its place in the ring is kept (the time
// is zeroed), so claiming it again doesn't list it twice.
func (h *seenHooks) forget(key string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.at[key]; ok {
		h.at[key] = time.Time{}
	}
}
