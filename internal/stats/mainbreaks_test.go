package stats

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
)

// mainStore is a fakeStore that also gives main's reds and greens.
type mainStore struct {
	*fakeStore
	main []events.Event
	err  error
}

func (m mainStore) MainEvents(context.Context, string, time.Time, time.Time) ([]events.Event, error) {
	return m.main, m.err
}

// A merge that broke main 5 days ago is still among the events read, because
// its pull request is named again today; the green that ended it names none
// and isn't. The break keeps its real length instead of lasting until today.
func TestOldBreakKeepsItsLength(t *testing.T) {
	t.Parallel()
	broke := wnow.Add(-5 * 24 * time.Hour)
	red := events.Event{At: broke, Repo: "acme/app", Kind: events.MainRed, PR: 5, Detail: "abc"}
	green := events.Event{At: broke.Add(20 * time.Minute), Repo: "acme/app", Kind: events.MainGreen}
	today := events.Event{At: wnow.Add(-time.Hour), Repo: "acme/app", Kind: events.MainGreen}
	f := &fakeStore{evs: map[string][]Event{"acme/app": {
		{ID: 1, Event: red}, // whatever its age: #5 is named below
		{ID: 3, Event: events.Event{At: wnow.Add(-2 * time.Hour), Repo: "acme/app", Kind: events.PRReverts, PR: 5}},
		{ID: 4, Event: today},
	}}}
	w, _ := newWorker(f)
	m := mainStore{fakeStore: f, main: []events.Event{red, green, today}}
	w.Store = m
	if err := w.Refresh(context.Background(), "acme/app", wnow); err != nil {
		t.Fatal(err)
	}
	b := f.saved[0].Breaks
	if len(b) != 1 || b[0].PR != 5 || !b[0].To.Equal(green.At) {
		t.Fatalf("breaks = %+v, want #5 until %v", b, green.At)
	}

	// Greens that can't be read save nothing wrong: the refresh tries again.
	m.err = errors.New("down")
	w.Store = m
	if err := w.Refresh(context.Background(), "acme/app", wnow); err == nil || len(f.saved) != 1 {
		t.Fatalf("saved %d times, err %v; want an error and nothing saved", len(f.saved), err)
	}
}
