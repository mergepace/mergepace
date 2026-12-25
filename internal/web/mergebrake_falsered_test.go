package web

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/settings"
)

// The commit main failed on, as main_red recorded it, and another one.
const (
	falseRedCommit = "bad0bad0bad0"
	otherCommit    = "good11good11"
)

// falseRedSite is approvedSite with a stop after #41's merge saved, from
// main failing on falseRedCommit an hour before now, which app.Now gives.
// stopAfter is merge.stop_after_break ("" for the default, until_green).
func falseRedSite(t *testing.T, stopAfter string) (*Server, time.Time) {
	t.Helper()
	app, _ := approvedSite(t, true)
	if stopAfter != "" {
		setBrake(t, app, 0, stopAfter)
	}
	now := time.Now()
	app.Now = func() time.Time { return now }
	since := now.Add(-time.Hour)
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) {
		st.MergeStop = &settings.MergeStop{PR: 41, Commit: falseRedCommit, Since: since}
	}); err != nil {
		t.Fatal(err)
	}
	app.Events.Add(events.Event{At: since, Repo: "acme/app", Kind: events.MainRed, PR: 41, Detail: falseRedCommit})
	return app, now
}

// mainTurn adds a main_red or main_green on commit, ago before now.
func mainTurn(app *Server, now time.Time, kind, commit string, ago time.Duration) {
	app.Events.Add(events.Event{At: now.Add(-ago), Repo: "acme/app", Kind: kind, Detail: commit})
}

// stopKept fails t unless repo's stop still holds, with no false red told.
func stopKept(t *testing.T, app *Server) {
	t.Helper()
	if stop, known := app.mergeStop("acme/app", policyOf(t, app, "acme/app")); !known || stop == nil {
		t.Fatalf("stop ended: %+v (known %v)", stop, known)
	}
	if got := kindEvents(app, events.MergeFalseRed); len(got) != 0 {
		t.Fatalf("false red told: %+v", got)
	}
}

// When the commit that failed on main passes on a re-run, and no other
// commit failed since the stop began, the stop ends at once, as the 30
// minutes end it: held pull requests are checked again, and Today says so.
func TestStopEndsWhenSameCommitPasses(t *testing.T) {
	t.Parallel()

	app, now := falseRedSite(t, "")
	app.noteHeld("acme/app", 42)
	mainTurn(app, now, events.MainGreen, falseRedCommit, time.Minute)
	if ans, _ := canMergeNow(t, app); !ans.Allowed {
		t.Fatalf("the same commit passed: %+v", ans)
	}
	st, _ := app.Settings.Get("acme/app")
	if m := st.MergeStop; m.On() || m.EndedBy != "" || !m.Ended.Equal(now) {
		t.Fatalf("saved stop: %+v", m)
	}
	told := kindEvents(app, events.MergeFalseRed)
	if len(told) != 1 || told[0].PR != 41 || told[0].Detail != falseRedCommit {
		t.Fatalf("false red events: %+v", told)
	}
	if got, want := eventText(told[0]), "Merging started again: main's failure passed when it was run again."; got != want {
		t.Fatalf("Today says %q, want %q", got, want)
	}
	if n := len(kindEvents(app, events.MergeHoldEnded)); n != 0 {
		t.Fatalf("%d hold events among the newest: stats only", n)
	}
	app.brakeRecheck(context.Background(), "")
	if !queuedPRs(app)[42] {
		t.Fatal("the held pull request wasn't checked again")
	}
	// Told once: later decisions find it ended.
	if ans, _ := canMergeNow(t, app); !ans.Allowed || len(kindEvents(app, events.MergeFalseRed)) != 1 {
		t.Fatalf("again: %+v, %d told", ans, len(kindEvents(app, events.MergeFalseRed)))
	}
}

// A pass on another commit keeps the 30 minutes: it may be a real fix.
func TestStopKeptOnAnotherCommit(t *testing.T) {
	t.Parallel()

	app, now := falseRedSite(t, "")
	mainTurn(app, now, events.MainGreen, otherCommit, time.Minute)
	stopKept(t, app)
	// The 30 minutes still end it, and it isn't told as a false red.
	app.Now = func() time.Time { return now.Add(mergerule.BreakGreenFor) }
	if ans, _ := canMergeNow(t, app); !ans.Allowed {
		t.Fatalf("green 30 minutes: %+v", ans)
	}
	if got := kindEvents(app, events.MergeFalseRed); len(got) != 0 {
		t.Fatalf("told a false red after 30 minutes: %+v", got)
	}
}

// Another commit failing on main since the stop began keeps the 30
// minutes, even when the commit that failed first then passes.
func TestStopKeptWhenRedAgain(t *testing.T) {
	t.Parallel()

	app, now := falseRedSite(t, "")
	mainTurn(app, now, events.MainRed, otherCommit, 40*time.Minute)
	mainTurn(app, now, events.MainGreen, falseRedCommit, time.Minute)
	stopKept(t, app)
}

// until_person still waits for a person, whatever passes.
func TestStopUntilPersonKept(t *testing.T) {
	t.Parallel()

	app, now := falseRedSite(t, mergerule.StopUntilPerson)
	mainTurn(app, now, events.MainGreen, falseRedCommit, time.Minute)
	stopKept(t, app)
	app.Now = func() time.Time { return now.Add(time.Hour) }
	stopKept(t, app)
}

// A green only read from main, with no main_green event, keeps the 30
// minutes; so does a green event while main can't be read, or once the
// stop's own main_red is gone from the log (fail closed).
func TestStopKeptWithNoEvent(t *testing.T) {
	t.Parallel()

	t.Run("read green", func(t *testing.T) {
		t.Parallel()
		app, _ := falseRedSite(t, "")
		greenMain(app)
		stopKept(t, app)
	})
	t.Run("main unread", func(t *testing.T) {
		t.Parallel()
		app, now := falseRedSite(t, "")
		app.Router.Src = brakeHost{Client: app.GitHub, err: errors.New("runs unavailable")}
		app.Router.Invalidate("acme/app")
		mainTurn(app, now, events.MainGreen, falseRedCommit, time.Minute)
		stopKept(t, app)
	})
	t.Run("red event gone", func(t *testing.T) {
		t.Parallel()
		stop := settings.MergeStop{PR: 41, Commit: falseRedCommit, Since: time.Unix(1000, 0)}
		green := events.Event{At: stop.Since.Add(time.Hour), Kind: events.MainGreen, Detail: falseRedCommit}
		if stopFalseRed([]events.Event{green}, stop) {
			t.Fatal("ended with the stop's own red gone")
		}
		red := events.Event{At: stop.Since, Kind: events.MainRed, Detail: falseRedCommit}
		if !stopFalseRed([]events.Event{green, red}, stop) {
			t.Fatal("not ended with the stop's own red there")
		}
	})
}

// The stop's own main_red read back from the database (after a restart, or
// on another server copy) has its time to the microsecond, while the saved
// stop keeps nanoseconds: it is still the stop's own red, and the stop ends.
func TestStopEndsWithRedReadBack(t *testing.T) {
	t.Parallel()

	since := time.Date(2026, 12, 25, 10, 21, 0, 123456789, time.UTC)
	stop := settings.MergeStop{PR: 41, Commit: falseRedCommit, Since: since}
	red := events.Event{At: since.Truncate(time.Microsecond), Kind: events.MainRed, PR: 41, Detail: falseRedCommit}
	green := events.Event{At: since.Add(time.Hour).Truncate(time.Microsecond), Kind: events.MainGreen, Detail: falseRedCommit}
	if !stopFalseRed([]events.Event{green, red}, stop) {
		t.Fatal("the stop's own red read back with microsecond time didn't end it")
	}
}

// Only the main_green right after the newest main_red counts: the same
// commit passing, failing again, then another commit passing keeps the
// stop, since the newest pass is on another commit.
func TestStopKeptWhenGreenAfterNewestRedIsAnother(t *testing.T) {
	t.Parallel()

	since := time.Unix(1000, 0)
	stop := settings.MergeStop{PR: 41, Commit: falseRedCommit, Since: since}
	turns := []events.Event{
		{At: since.Add(3 * time.Minute), Kind: events.MainGreen, Detail: otherCommit},
		{At: since.Add(2 * time.Minute), Kind: events.MainRed, Detail: falseRedCommit},
		{At: since.Add(time.Minute), Kind: events.MainGreen, Detail: falseRedCommit},
		{At: since, Kind: events.MainRed, PR: 41, Detail: falseRedCommit},
	}
	if stopFalseRed(turns, stop) {
		t.Fatal("ended on an older green, though the green after the newest red is on another commit")
	}
}
