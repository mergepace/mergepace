package stats

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
)

// historyStore is a fakeStore that also deletes older rows (HistoryStore).
type historyStore struct {
	*fakeStore
	mu    sync.Mutex
	calls []time.Time
}

func (h *historyStore) DeleteBefore(_ context.Context, _ string, since time.Time) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls = append(h.calls, since)
	return nil
}

// oldAndNew is an older repository's pull request #5 (opened 36 days before
// the repository was created, still in the log) and this one's #6.
func oldAndNew() (*historyStore, *Worker, time.Time) {
	created := wnow.Add(-5 * 24 * time.Hour)
	ev := func(at time.Time, kind string, pr int, detail string) Event {
		return Event{ID: at.Unix(), Event: events.Event{At: at, Repo: "acme/app", Kind: kind, PR: pr, Detail: detail}}
	}
	f := &fakeStore{evs: map[string][]Event{"acme/app": {
		ev(created.Add(-36*24*time.Hour), events.PROpened, 5, "agent"),
		ev(wnow.Add(-3*time.Hour), events.PRPhase, 5, "tests abc 1 tests"),
		ev(wnow.Add(-2*time.Hour), events.PROpened, 6, "agent"),
		ev(wnow.Add(-time.Hour), events.PRMerged, 6, ""),
	}}}
	h := &historyStore{fakeStore: f}
	w, _ := newWorker(f)
	w.Store = h
	return h, w, created
}

func pullNumbers(r Rows) []int {
	var out []int
	for _, p := range r.Pulls {
		out = append(out, p.PR)
	}
	return out
}

func TestEventsBeforeCreationDontCount(t *testing.T) {
	t.Parallel()
	h, w, created := oldAndNew()
	w.HistorySince = func(string) (time.Time, bool) { return created, true }
	if err := w.Refresh(context.Background(), "acme/app", wnow); err != nil {
		t.Fatal(err)
	}
	for _, p := range h.saved[0].Pulls {
		if p.PR == 5 && p.Opened.Before(created) {
			t.Fatalf("pull request 5 opened %v, before the repository was created (%v), was counted", p.Opened, created)
		}
	}
	if got := pullNumbers(h.saved[0]); len(got) != 1 || got[0] != 6 {
		t.Fatalf("pulls = %v, want only 6", got)
	}
}

func TestUnknownCreationDropsNothing(t *testing.T) {
	t.Parallel()
	h, w, _ := oldAndNew()
	w.HistorySince = func(string) (time.Time, bool) { return time.Time{}, false }
	if err := w.Refresh(context.Background(), "acme/app", wnow); err != nil {
		t.Fatal(err)
	}
	if got := pullNumbers(h.saved[0]); len(got) != 2 {
		t.Fatalf("pulls = %v, want both 5 and 6", got)
	}
	if len(h.calls) != 0 {
		t.Fatalf("older rows deleted while the creation time is unknown: %v", h.calls)
	}
}

func TestOlderRowsAreDeletedOnce(t *testing.T) {
	t.Parallel()
	h, w, created := oldAndNew()
	w.HistorySince = func(string) (time.Time, bool) { return created, true }
	for range 3 {
		if err := w.Refresh(context.Background(), "acme/app", wnow); err != nil {
			t.Fatal(err)
		}
	}
	if len(h.calls) != 1 || !h.calls[0].Equal(created) {
		t.Fatalf("deletes = %v, want one for %v", h.calls, created)
	}
	// A new creation time (another repository took the name) is done again.
	later := created.Add(time.Hour)
	w.HistorySince = func(string) (time.Time, bool) { return later, true }
	if err := w.Refresh(context.Background(), "acme/app", wnow); err != nil {
		t.Fatal(err)
	}
	if len(h.calls) != 2 {
		t.Fatalf("deletes = %v, want a second for %v", h.calls, later)
	}
}

func TestZeroCreationCutsNothing(t *testing.T) {
	t.Parallel()
	h, w, _ := oldAndNew()
	w.HistorySince = func(string) (time.Time, bool) { return time.Time{}, true }
	if err := w.Refresh(context.Background(), "acme/app", wnow); err != nil {
		t.Fatal(err)
	}
	if got := pullNumbers(h.saved[0]); len(got) != 2 || len(h.calls) != 0 {
		t.Fatalf("pulls = %v, deletes = %v: want both pulls and no delete", got, h.calls)
	}
}

// overlongStore is a historyStore that names pull request 7 as the one with
// a wait longer than the repository, and records the limit it was asked with.
type overlongStore struct {
	*historyStore
	asked []time.Duration
	list  []int
	err   error
}

func (o *overlongStore) OverlongPulls(_ context.Context, _ string, max time.Duration) ([]int, error) {
	o.asked = append(o.asked, max)
	return o.list, o.err
}

// withOldMerged adds pull request 7, merged 4 days ago: outside the recent
// window, so only a pull request named overlong is made again.
func withOldMerged(f *fakeStore, created time.Time) {
	at := wnow.Add(-4 * 24 * time.Hour)
	f.evs["acme/app"] = append(f.evs["acme/app"],
		Event{ID: 90, Event: events.Event{At: at, Repo: "acme/app", Kind: events.PROpened, PR: 7, Detail: "agent"}},
		Event{ID: 91, Event: events.Event{At: at.Add(time.Hour), Repo: "acme/app", Kind: events.PRMerged, PR: 7}},
	)
}

func TestOverlongPullIsMadeAgain(t *testing.T) {
	t.Parallel()
	h, w, created := oldAndNew()
	withOldMerged(h.fakeStore, created)
	o := &overlongStore{historyStore: h, list: []int{7}}
	w.Store = o
	w.HistorySince = func(string) (time.Time, bool) { return created, true }
	if err := w.Refresh(context.Background(), "acme/app", wnow); err != nil {
		t.Fatal(err)
	}
	if got := pullNumbers(h.saved[0]); len(got) != 2 || got[0] != 6 && got[1] != 6 {
		t.Fatalf("pulls = %v, want 6 and 7", got)
	}
	if len(o.asked) != 1 || o.asked[0] != wnow.Sub(created) {
		t.Fatalf("asked with %v, want the repository's age %v", o.asked, wnow.Sub(created))
	}
}

func TestNoOverlongPullIsLeftAlone(t *testing.T) {
	t.Parallel()
	h, w, created := oldAndNew()
	withOldMerged(h.fakeStore, created)
	o := &overlongStore{historyStore: h}
	w.Store = o
	w.HistorySince = func(string) (time.Time, bool) { return created, true }
	if err := w.Refresh(context.Background(), "acme/app", wnow); err != nil {
		t.Fatal(err)
	}
	if got := pullNumbers(h.saved[0]); len(got) != 1 || got[0] != 6 {
		t.Fatalf("pulls = %v, want only 6", got)
	}
}

func TestOverlongNotAskedWithoutCreationTime(t *testing.T) {
	t.Parallel()
	for name, since := range map[string]func(string) (time.Time, bool){
		"unknown": func(string) (time.Time, bool) { return time.Time{}, false },
		"zero":    func(string) (time.Time, bool) { return time.Time{}, true },
		"unset":   nil,
	} {
		h, w, created := oldAndNew()
		withOldMerged(h.fakeStore, created)
		o := &overlongStore{historyStore: h, list: []int{7}}
		w.Store = o
		w.HistorySince = since
		if err := w.Refresh(context.Background(), "acme/app", wnow); err != nil {
			t.Fatal(err)
		}
		if len(o.asked) != 0 {
			t.Errorf("%s: asked for pull requests to make again: %v", name, o.asked)
		}
		for _, p := range pullNumbers(h.saved[0]) {
			if p == 7 {
				t.Errorf("%s: pull request 7 made again", name)
			}
		}
	}
}

func TestOverlongFailureDoesNotStopRefresh(t *testing.T) {
	t.Parallel()
	h, w, created := oldAndNew()
	o := &overlongStore{historyStore: h, err: context.DeadlineExceeded}
	w.Store = o
	w.HistorySince = func(string) (time.Time, bool) { return created, true }
	if err := w.Refresh(context.Background(), "acme/app", wnow); err != nil {
		t.Fatal(err)
	}
	if len(h.saved) != 1 {
		t.Fatalf("saved %d times, want 1", len(h.saved))
	}
}
