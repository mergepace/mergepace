package stats

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
)

// dayStore is a mainStore that also takes corrected days.
type dayStore struct {
	mainStore
	days   *[][]Day
	failed error
}

func (d dayStore) SaveMainDays(_ context.Context, _ string, days []Day, _ []Break) error {
	if d.failed != nil {
		return d.failed
	}
	*d.days = append(*d.days, days)
	return nil
}

// oldBreak is a repository whose #5 broke main for 20 minutes 5 days ago
// and is named again today, when main failed for 10 minutes: evs is what a
// refresh reads (the green that ended the old break isn't in it), main
// every red and green.
func oldBreak() (evs []Event, main []events.Event) {
	ev := func(at time.Time, kind string, pr int, detail string) events.Event {
		return events.Event{At: at, Repo: "acme/app", Kind: kind, PR: pr, Detail: detail}
	}
	then, today := wnow.Add(-5*24*time.Hour), wnow.Add(-time.Hour)
	main = []events.Event{
		ev(then, events.MainRed, 5, "aaa"), ev(then.Add(20*time.Minute), events.MainGreen, 0, "bbb"),
		ev(today, events.MainRed, 6, "ccc"), ev(today.Add(10*time.Minute), events.MainGreen, 0, "ddd"),
	}
	for i, e := range []events.Event{main[0], ev(wnow.Add(-2*time.Hour), events.PRReverts, 5, ""), main[2], main[3]} {
		evs = append(evs, Event{ID: int64(i + 1), Event: e})
	}
	return evs, main
}

// An old break doesn't count into yesterday and today again: main failed 10
// minutes today, after one merge (#946).
func TestOldBreakDoesNotCountAgain(t *testing.T) {
	t.Parallel()

	evs, main := oldBreak()
	f := &fakeStore{evs: map[string][]Event{"acme/app": evs}}
	w, _ := newWorker(f)
	w.Store = mainStore{fakeStore: f, main: main}
	if err := w.Refresh(context.Background(), "acme/app", wnow); err != nil {
		t.Fatal(err)
	}
	if got := MainTotalsOf(f.saved[0].Days); got != (MainTotals{Merges: 1, Red: 10 * time.Minute, RedAfterMerge: 10 * time.Minute}) {
		t.Fatalf("main failed %+v, want 10 minutes after 1 merge", got)
	}
}

// The days before yesterday are corrected once, zero where main never
// failed; those before the first red still saved are left alone. A save
// that fails is tried again on the next refresh.
func TestSavedMainDaysAreCorrectedOnce(t *testing.T) {
	t.Parallel()

	evs, main := oldBreak()
	// Main failed 7 days ago too: the first red still saved, so that day
	// may be missing earlier ones and isn't touched.
	first := wnow.Add(-7 * 24 * time.Hour)
	main = append([]events.Event{
		{At: first, Repo: "acme/app", Kind: events.MainRed, Detail: "eee"},
		{At: first.Add(time.Minute), Repo: "acme/app", Kind: events.MainGreen, Detail: "eee"},
	}, main...)
	f := &fakeStore{evs: map[string][]Event{"acme/app": evs}}
	w, _ := newWorker(f)
	var saved [][]Day
	d := dayStore{mainStore: mainStore{fakeStore: f, main: main}, days: &saved, failed: errors.New("down")}
	refresh := func() {
		t.Helper()
		w.Store = d
		if err := w.Refresh(context.Background(), "acme/app", wnow); err != nil {
			t.Fatal(err)
		}
	}
	refresh()
	d.failed = nil
	refresh()
	refresh()
	if len(saved) != 1 {
		t.Fatalf("corrected %d times, want once", len(saved))
	}
	today := dayOf(wnow)
	if days := saved[0]; len(days) != 5 || !days[0].Date.Equal(today.AddDate(0, 0, -6)) || !days[4].Date.Equal(today.AddDate(0, 0, -2)) {
		t.Fatalf("days %+v, want from 6 to 2 days ago", days)
	}
	for _, day := range saved[0] {
		breaks, secs := 0, 0.0
		if day.Date.Equal(today.AddDate(0, 0, -5)) {
			breaks, secs = 1, 1200
		}
		if day.MainBreaks != breaks || day.MainRedSeconds != secs || day.MainRedSecondsAfterMerge != secs {
			t.Errorf("%s: %d breaks, %v s, %v s after a merge; want %d and %v s", day.Date.Format(time.DateOnly), day.MainBreaks, day.MainRedSeconds, day.MainRedSecondsAfterMerge, breaks, secs)
		}
	}
}

// A repository created within the days corrected: its creation day is too,
// from its own events only, though it is the first day with any saved.
func TestCreationDayIsCorrected(t *testing.T) {
	t.Parallel()

	evs, main := oldBreak()
	created := main[0].At.Add(-time.Hour)
	main = append([]events.Event{ // an older repository with the same name
		{At: created.Add(-2 * time.Hour), Repo: "acme/app", Kind: events.MainRed, PR: 900, Detail: "old"},
	}, main...)
	f := &fakeStore{evs: map[string][]Event{"acme/app": evs}}
	w, _ := newWorker(f)
	w.HistorySince = func(string) (time.Time, bool) { return created, true }
	var saved [][]Day
	w.Store = dayStore{mainStore: mainStore{fakeStore: f, main: main}, days: &saved}
	if err := w.Refresh(context.Background(), "acme/app", wnow); err != nil {
		t.Fatal(err)
	}
	if len(saved) != 1 || len(saved[0]) != 4 {
		t.Fatalf("corrected %+v, want the 4 days from the creation day on", saved)
	}
	if d := saved[0][0]; !d.Date.Equal(dayOf(created)) || d.MainBreaks != 1 || d.MainRedSeconds != 1200 {
		t.Errorf("the creation day is %+v, want 1 break of 20 minutes", d)
	}
}
