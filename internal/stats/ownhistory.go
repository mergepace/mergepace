package stats

import (
	"context"
	"strings"
	"time"
)

// HistoryStore is what a WorkerStore may also offer: deleting repo's saved
// rows from before since, which can't be its own (#481).
type HistoryStore interface {
	DeleteBefore(ctx context.Context, repo string, since time.Time) error
}

// ownSince is the earliest time an event can be repo's own: events from
// before the repository was created belong to an older repository that had
// the name. A zero time means nothing is cut: HistorySince is not set, the
// creation time isn't known yet, or it is zero (nothing is dropped then).
// A renamed or transferred repository keeps its creation time, so it keeps
// its history.
func (w *Worker) ownSince(repo string) time.Time {
	if w.HistorySince == nil {
		return time.Time{}
	}
	since, known := w.HistorySince(repo)
	if !known {
		return time.Time{}
	}
	return since
}

// ownEvents keeps the events at or after since (all of them when since is
// zero).
func ownEvents(evs []Event, since time.Time) []Event {
	if since.IsZero() {
		return evs
	}
	out := make([]Event, 0, len(evs))
	for _, e := range evs {
		if !e.At.Before(since) {
			out = append(out, e)
		}
	}
	return out
}

// forgetOlder deletes the rows saved from events before since, once for each
// creation time per repository in this process (the delete is safe to repeat,
// so a restart or another server copy that does it again changes nothing).
// A failure is reported and tried again on the next refresh.
func (w *Worker) forgetOlder(ctx context.Context, repo string, since time.Time) {
	hs, ok := w.Store.(HistoryStore)
	if !ok || since.IsZero() {
		return
	}
	key := strings.ToLower(repo)
	w.mu.Lock()
	done := w.cleaned[key].Equal(since)
	w.mu.Unlock()
	if done {
		return
	}
	if err := hs.DeleteBefore(ctx, repo, since); err != nil {
		w.warn("stats: couldn't remove the numbers of an older repository with this name; will try again on the next refresh", "repo", repo, "err", err)
		return
	}
	w.mu.Lock()
	if w.cleaned == nil {
		w.cleaned = map[string]time.Time{}
	}
	w.cleaned[key] = since
	w.mu.Unlock()
}
