package ghapp

import (
	"context"
	"net/http"
	"sync"
	"time"
)

// MaxDeliveries is how many of the newest webhook deliveries are read: one
// page, never more.
const MaxDeliveries = 100

// Delivery is one webhook delivery from the app's hook to Mergepace.
type Delivery struct {
	ID          int64     `json:"id"`
	GUID        string    `json:"guid"`
	DeliveredAt time.Time `json:"delivered_at"`
	Redelivery  bool      `json:"redelivery"`
	Status      string    `json:"status"`      // "OK", or what went wrong
	StatusCode  int       `json:"status_code"` // Mergepace's answer; 0 when there was none
	Event       string    `json:"event"`
	RepoID      int64     `json:"repository_id"` // 0 for events about no repository
}

// Failed reports whether Mergepace didn't accept the delivery (no answer,
// or an answer other than 2xx).
func (d Delivery) Failed() bool { return d.StatusCode < 200 || d.StatusCode > 299 }

// HookDeliveries reads the app hook's newest deliveries (GET
// /app/hook/deliveries, as the app), newest first: one page of at most
// MaxDeliveries, so the cost stays the same however busy the hook is.
func (a *App) HookDeliveries(ctx context.Context) ([]Delivery, error) {
	var out []Delivery
	if _, err := a.call(ctx, http.MethodGet, "/app/hook/deliveries?per_page=100", &out); err != nil {
		return nil, err
	}
	if len(out) > MaxDeliveries {
		out = out[:MaxDeliveries]
	}
	return out, nil
}

// Newest is the delivery with the latest DeliveredAt (false: the list is
// empty), whatever the order of the list.
func Newest(list []Delivery) (Delivery, bool) {
	var best Delivery
	for i, d := range list {
		if i == 0 || d.DeliveredAt.After(best.DeliveredAt) {
			best = d
		}
	}
	return best, len(list) > 0
}

// HookHealth sums up deliveries for the repository repoID (0: every
// delivery): Last is the newest delivery Mergepace accepted (zero: none in
// the list), and FailedToday counts the deliveries since midnight UTC that
// failed and weren't later redelivered successfully.
func HookHealth(list []Delivery, repoID int64, now time.Time) (last time.Time, failedToday int) {
	day := now.UTC().Truncate(24 * time.Hour)
	okLater := map[string]bool{} // GUIDs delivered successfully at some point
	for _, d := range list {
		if repoID != 0 && d.RepoID != repoID {
			continue
		}
		if !d.Failed() {
			if d.GUID != "" {
				okLater[d.GUID] = true
			}
			if d.DeliveredAt.After(last) {
				last = d.DeliveredAt
			}
		}
	}
	counted := map[string]bool{}
	for _, d := range list {
		if repoID != 0 && d.RepoID != repoID {
			continue
		}
		if !d.Failed() || d.DeliveredAt.Before(day) {
			continue
		}
		if d.GUID != "" {
			if okLater[d.GUID] || counted[d.GUID] {
				continue
			}
			counted[d.GUID] = true
		}
		failedToday++
	}
	return last, failedToday
}

// HookTTL is how long a Hook reuses one read of the deliveries.
const HookTTL = time.Minute

// Hook reads the app hook's deliveries at most once per HookTTL and sums
// them up per repository, so checking many repositories costs one request
// a minute. The zero value needs App; it is safe for concurrent use.
type Hook struct {
	App *App
	Now func() time.Time // time.Now when nil

	mu   sync.Mutex
	list []Delivery
	at   time.Time
	ok   bool
}

// Health is HookHealth over the newest deliveries, for repoID.
func (h *Hook) Health(ctx context.Context, repoID int64, now time.Time) (last time.Time, failedToday int, err error) {
	clock := time.Now
	if h.Now != nil {
		clock = h.Now
	}
	at := clock()
	h.mu.Lock()
	list, fresh := h.list, h.ok && at.Sub(h.at) < HookTTL
	h.mu.Unlock()
	if !fresh {
		if list, err = h.App.HookDeliveries(ctx); err != nil {
			return time.Time{}, 0, err
		}
		h.mu.Lock()
		h.list, h.at, h.ok = list, at, true
		h.mu.Unlock()
	}
	last, failedToday = HookHealth(list, repoID, now)
	return last, failedToday, nil
}
