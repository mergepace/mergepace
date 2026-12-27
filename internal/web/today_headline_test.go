package web

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/digest"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/store"
)

// Today's "This week" and the digest's carry the same six values for the
// same week, from one function (headlineFor), and each tile opens its part
// of the Report.
func TestTodayAndDigestShowTheSameHeadline(t *testing.T) {
	t.Parallel()

	app, _ := tokenServer(t)
	now := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	app.Now = func() time.Time { return now }
	f := newFakeStats()
	f.days = []store.StatsDay{{Repo: "acme/app", Day: now.Add(-24 * time.Hour), TasksTaken: 1},
		{Repo: "acme/app", Agent: "builder-a", Day: now.Add(-24 * time.Hour), Runs: 4, RunsIdle: 1}}
	for i := range 6 { // this week: 6 merged, one needed changes
		ended := now.Add(-time.Duration(30+i) * time.Hour)
		p := store.StatsPull{Repo: "acme/app", PR: 10 + i, Opened: ended.Add(-2 * time.Hour), Ended: ended, Outcome: stats.OutcomeMerged}
		if i == 0 {
			p.ChangesAsked = 1
		}
		f.pulls = append(f.pulls, p)
	}
	app.Usage = f

	ctx := context.Background()
	w := app.weekFor(ctx, "acme/app")
	h, ok := app.headlineFor(ctx, "acme/app", now)
	if !ok {
		t.Fatal("headline not read")
	}
	rows := digest.HeadlineRows(h)
	if len(w.Tiles) != 6 || len(rows) != 6 {
		t.Fatalf("tiles %d, rows %d, want 6 each", len(w.Tiles), len(rows))
	}
	for i, r := range rows {
		if got, want := w.Tiles[i].Label+": "+w.Tiles[i].Num, r.Label+": "+r.Value; got != want {
			t.Errorf("tile %d is %q, the digest's is %q", i, got, want)
		}
		if !strings.HasPrefix(w.Tiles[i].Href, "/r/acme/app/report?days=7&open=rp") {
			t.Errorf("tile %d opens %q", i, w.Tiles[i].Href)
		}
	}
	if rows[0].Value != "0.9 a day" || !strings.Contains(rows[1].Value, "usual") {
		t.Errorf("rows %+v", rows[:2])
	}
	if rows[2].Value != "83%" || rows[3].Value != "25%" {
		t.Errorf("first time %q, wasted %q, want 83%% and 25%%", rows[2].Value, rows[3].Value)
	}
	// The digest's "This week" carries the same six values (what the
	// builder saw: a week with numbers).
	wk, ok := app.digestWeek(ctx, "acme/app", false, func(h string) string { return h })
	if !ok || len(wk.Numbers) != 6 {
		t.Fatalf("digest week: %+v, %v", wk, ok)
	}
	for i, wr := range wk.Numbers {
		if !strings.HasPrefix(wr.This, w.Tiles[i].Num) || wr.Label != w.Tiles[i].Label {
			t.Errorf("digest line %d is %+v, Today's tile %q %q", i, wr, w.Tiles[i].Label, w.Tiles[i].Num)
		}
	}
}

// Under 5 ended pull requests numbers 2 to 5 read "Too few yet (N)" and no
// arrow shows.
func TestHeadlineTooFewYet(t *testing.T) {
	t.Parallel()

	app, _ := tokenServer(t)
	now := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	app.Now = func() time.Time { return now }
	f := newFakeStats()
	f.days = []store.StatsDay{{Repo: "acme/app", Day: now.Add(-24 * time.Hour), TasksTaken: 1}}
	for i := range 2 {
		ended := now.Add(-time.Duration(30+i) * time.Hour)
		f.pulls = append(f.pulls, store.StatsPull{Repo: "acme/app", PR: 10 + i, Opened: ended.Add(-time.Hour), Ended: ended, Outcome: stats.OutcomeMerged})
	}
	app.Usage = f
	h, ok := app.headlineFor(context.Background(), "acme/app", now)
	if !ok {
		t.Fatal("headline not read")
	}
	rows := digest.HeadlineRows(h)
	for _, r := range rows[1:5] {
		if r.Value != "Too few yet (2)" || r.Change != "" {
			t.Errorf("%s: %q, change %q", r.Label, r.Value, r.Change)
		}
	}
}

// The biggest wait is a sentence, so its tile reads at text size; the
// numbers beside it, and a wait with nothing to say, don't.
func TestBiggestWaitTileReadsAsWords(t *testing.T) {
	t.Parallel()
	h := stats.HeadlineNumbers{Wait: &stats.BiggestWait{Sentence: "Waiting for an agent: 94% of waiting", Share: 94}}
	tiles := headlineTiles("acme/app", h)
	if last := tiles[len(tiles)-1]; !last.Words || last.Num != h.Wait.Sentence {
		t.Errorf("biggest wait: %+v, want its sentence as words", last)
	}
	if tiles[0].Words || headlineTiles("acme/app", stats.HeadlineNumbers{})[5].Words {
		t.Error("a number, or no wait at all, reads as words")
	}
}

// savedMain is a usage store that also keeps saved events (MainEventReader).
type savedMain struct {
	*fakeStats
	main []events.Event
	err  error
}

func (f savedMain) MainEvents(_ context.Context, _ string, from, to time.Time) ([]events.Event, error) {
	return f.main, f.err
}

// Main green counts every time main broke in the week, not only the ones
// still in memory: a busy repository keeps a few hours there, so four days
// red read "99.6%, 1 break" on Today and the Report.
func TestMainGreenCountsSavedEvents(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	f := newFakeStats()
	for i := range 6 {
		ended := now.Add(-time.Duration(30+i) * time.Hour)
		f.pulls = append(f.pulls, store.StatsPull{Repo: "acme/app", PR: 10 + i, Opened: ended.Add(-2 * time.Hour), Ended: ended, Outcome: stats.OutcomeMerged})
	}
	red := func(from, to time.Duration) []events.Event {
		return []events.Event{{Kind: events.MainRed, Repo: "acme/app", At: now.Add(-from)}, {Kind: events.MainGreen, Repo: "acme/app", At: now.Add(-to)}}
	}
	saved := append(red(120*time.Hour, 72*time.Hour), red(60*time.Hour, 48*time.Hour)...)

	for name, tc := range map[string]struct {
		usage  UsageStore
		breaks int
	}{
		"saved":        {savedMain{fakeStats: f, main: saved}, 3},
		"can't read":   {savedMain{fakeStats: f, err: errors.New("down")}, 1},
		"memory alone": {f, 1},
	} {
		app, _ := tokenServer(t)
		app.Now = func() time.Time { return now }
		app.Usage = tc.usage
		for _, e := range red(2*time.Hour, time.Hour) {
			app.Events.Add(e)
		}
		h, ok := app.headlineFor(t.Context(), "acme/app", now)
		if !ok || h.This.MainBreaks != tc.breaks {
			t.Errorf("%s: %d breaks (%v), want %d", name, h.This.MainBreaks, ok, tc.breaks)
		}
		if name == "saved" && (h.This.MainGreen > 0.65 || h.This.MainGreen < 0.55) {
			t.Errorf("main green %.3f, want about 0.64: 61 of 168 hours red", h.This.MainGreen)
		}
	}
}
