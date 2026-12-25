package stats

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/events"
)

// When main's tests failed, from every red and green (#946). The events a
// refresh reads hold all of a pull request's, whatever their age, so a red
// that named one weeks ago is in them; the green that ended it names none,
// and is in them only from Recent on. Taken as they are, the old red would
// last until the next green they hold and count into yesterday and today.

// MainDayStore is what a WorkerStore may also offer: correcting the main
// numbers of days already saved. Without it they stay until the days leave
// the period shown.
type MainDayStore interface {
	// SaveMainDays sets MainBreaks, MainRedSeconds and
	// MainRedSecondsAfterMerge on repo's saved rows of days, and saves
	// breaks. A day with no saved row gets none.
	SaveMainDays(ctx context.Context, repo string, days []Day, breaks []Break) error
}

// repairDays is how many days back the main numbers are corrected: the
// longest period the Report shows, and today.
const repairDays = 31

// withMain is evs with main's reds and greens replaced by all of them, from
// the oldest red in evs or since, whichever is older, to now. Without a
// MainStore it is evs.
func (w *Worker) withMain(ctx context.Context, repo string, evs []Event, since, own, now time.Time) ([]Event, error) {
	ms, ok := w.Store.(MainStore)
	if !ok {
		return evs, nil
	}
	for _, e := range evs {
		if e.Kind == events.MainRed && e.At.Before(since) {
			since = e.At
		}
	}
	saved, err := ms.MainEvents(ctx, repo, since, now)
	if err != nil {
		return nil, err
	}
	out := slices.DeleteFunc(slices.Clone(evs), isMainTurn)
	turns := slices.DeleteFunc(plainEvents(saved), func(e Event) bool { return !isMainTurn(e) })
	return append(out, ownEvents(turns, own)...), nil
}

// isMainTurn reports whether e is main turning red or green.
func isMainTurn(e Event) bool { return e.Kind == events.MainRed || e.Kind == events.MainGreen }

// plainEvents are evs as the numbers here read them.
func plainEvents(evs []events.Event) []Event {
	out := make([]Event, len(evs))
	for i, e := range evs {
		out[i] = Event{Event: e}
	}
	return out
}

// repairMain corrects the main numbers of repo's days before the ones a
// refresh works out (today and yesterday), once per repository in this
// process: days saved by an earlier version may count an old break again,
// or a merge whose tests passed on a re-run. It is safe to repeat. Days
// up to the first event still saved are left as they are, since events may
// be deleted sooner than the days made from them; not the day the
// repository was created, which has them all and may hold the breaks of an
// older repository with its name. A failure is reported and tried again on the next refresh.
func (w *Worker) repairMain(ctx context.Context, repo string, own, now time.Time) {
	ms, ok := w.Store.(MainStore)
	ds, can := w.Store.(MainDayStore)
	if !ok || !can {
		return
	}
	key := strings.ToLower(repo)
	w.mu.Lock()
	done := w.repaired[key]
	w.mu.Unlock()
	if done {
		return
	}
	yesterday := dayOf(now).AddDate(0, 0, -1)
	from := yesterday.AddDate(0, 0, -(repairDays - 2))
	saved, err := ms.MainEvents(ctx, repo, from, now)
	if err == nil {
		if evs := ownEvents(plainEvents(saved), own); len(evs) > 0 {
			if first := dayOf(evs[0].At); !first.Before(from) {
				from = first
				if !first.Equal(dayOf(own)) {
					from = first.AddDate(0, 0, 1)
				}
			}
			days, breaks := mainDays(repo, evs, from, yesterday, now)
			err = ds.SaveMainDays(ctx, repo, days, breaks)
		}
	}
	if err != nil {
		w.warn("stats: couldn't correct when main's tests failed on the days before; will try again on the next refresh", "repo", repo, "err", err)
		return
	}
	w.mu.Lock()
	if w.repaired == nil {
		w.repaired = map[string]bool{}
	}
	w.repaired[key] = true
	w.mu.Unlock()
}

// mainDays are the main numbers of each day from from up to before, zero
// for a day main never failed on, and the breaks of evs.
func mainDays(repo string, evs []Event, from, before, now time.Time) ([]Day, []Break) {
	by := map[time.Time]Day{}
	for _, d := range AddBreaks(nil, evs, now) {
		by[d.Date] = d
	}
	var days []Day
	for at := from; at.Before(before); at = at.AddDate(0, 0, 1) {
		d := by[at]
		d.Repo, d.Date = repo, at
		days = append(days, d)
	}
	return days, Breaks(evs)
}
