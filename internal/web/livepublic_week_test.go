package web

import (
	"context"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/store"
)

func weekServer(t *testing.T, now time.Time, ended int, lost bool) *Server {
	t.Helper()
	app, _ := tokenServer(t)
	app.Now = func() time.Time { return now }
	f := newFakeStats()
	f.days = []store.StatsDay{{Repo: "acme/app", Day: now.Add(-24 * time.Hour), TasksTaken: 1, MayBeIncomplete: lost},
		{Repo: "acme/app", Agent: "builder-a", Day: now.Add(-24 * time.Hour), Runs: 4, RunsIdle: 1}}
	for i := range ended {
		e := now.Add(-time.Duration(30+i) * time.Hour)
		p := store.StatsPull{Repo: "acme/app", PR: 10 + i, Opened: e.Add(-2 * time.Hour), Ended: e, Outcome: stats.OutcomeMerged}
		if i == 0 {
			p.ChangesAsked = 1
		}
		f.pulls = append(f.pulls, p)
	}
	app.Usage = f
	return app
}

// The live page's week is the headline's numbers for the same 7 days.
func TestLiveWeekIsTheHeadline(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	app := weekServer(t, now, 6, true)
	w, err := liveWeek(context.Background(), app, "acme/app", now)
	if err != nil || w == nil {
		t.Fatalf("week %+v, %v", w, err)
	}
	h, _ := app.headlineFor(context.Background(), "acme/app", now)
	if w.Merged != h.This.Merged || w.FirstTime != h.This.FirstTime || w.MainGreen != h.This.MainGreen ||
		w.RunsWasted != h.This.RunsWasted || w.Runs != h.This.Runs || w.MainBreaks != h.This.MainBreaks {
		t.Errorf("live %+v, headline %+v", w, h.This)
	}
	if !w.EventsLost || w.First.Format(time.DateOnly) != "2026-11-11" || w.Last.Format(time.DateOnly) != "2026-11-17" {
		t.Errorf("days or lost wrong: %+v", w)
	}
}

// Too few finished pull requests, or none: no week, never zeros.
func TestLiveWeekLeftOutWhenTooFew(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	for _, n := range []int{0, 2} {
		if w, err := liveWeek(context.Background(), weekServer(t, now, n, false), "acme/app", now); w != nil || err != nil {
			t.Errorf("%d ended: %+v, %v", n, w, err)
		}
	}
}
