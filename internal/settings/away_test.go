package settings

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/mergerule"
)

var awayT0 = time.Date(2026, 11, 26, 9, 0, 0, 0, time.UTC)

// Away mode lasts at most 60 days: a date further ahead, or not after now,
// is refused in plain words and nothing changes; it ends by itself at its
// date, read from the saved date (a fake clock, no timer).
func TestSetAwayLimits(t *testing.T) {
	t.Parallel()
	st := good("acme/app", awayT0)
	for _, until := range []time.Time{awayT0, awayT0.Add(-time.Hour), awayT0.Add(MaxAwayFor + time.Second), awayT0.AddDate(0, 3, 0)} {
		c := st
		err := SetAway(&c, "octo", until, AwayChoices{PauseNewWork: true, OnlyPeopleMerge: true}, awayT0)
		if err == nil || !reflect.DeepEqual(c, st) {
			t.Errorf("until %v: err %v, settings %+v: want refused and unchanged", until, err, c)
		}
		if until.After(awayT0) && (!errors.Is(err, ErrAwayTooLong) || !strings.Contains(err.Error(), "Pick a date on or before Mon 25 Jan 2027.")) {
			t.Errorf("until %v: %v", until, err)
		}
	}
	until := awayT0.Add(MaxAwayFor)
	if err := SetAway(&st, "octo", until, AwayChoices{}, awayT0); err != nil {
		t.Fatalf("60 days refused: %v", err)
	}
	if a := st.Away; a == nil || a.By != "octo" || !a.Since.Equal(awayT0) || !a.Until.Equal(until) || a.Paused || a.HandOut {
		t.Fatalf("away = %+v", st.Away)
	}
	for at, on := range map[time.Time]bool{awayT0: true, until.Add(-time.Second): true, until: false, until.Add(time.Hour): false} {
		if st.Away.On(at) != on || st.Away.Ended(at) == on || (st.AwayOn(at) != nil) != on {
			t.Errorf("at %v: on %v, want %v", at, st.Away.On(at), on)
		}
	}
	var none *Away
	if none.On(awayT0) || none.Ended(awayT0) || !none.Ends().IsZero() {
		t.Error("no away mode counted")
	}
}

// A saved date Mergepace can't read, or further ahead than allowed (not
// one it saved), fails closed: away mode has ended, or ends 60 days after
// it was set, so notifications go out again.
func TestAwaySavedDates(t *testing.T) {
	t.Parallel()
	for _, a := range []Away{{Since: awayT0}, {Since: awayT0, Until: awayT0.Add(-time.Hour)}} {
		if a.On(awayT0) || !a.Ended(awayT0) {
			t.Errorf("%+v is on", a)
		}
	}
	far := Away{Since: awayT0, Until: awayT0.AddDate(1, 0, 0)}
	if !far.On(awayT0.Add(MaxAwayFor-time.Second)) || far.On(awayT0.Add(MaxAwayFor)) || !far.Ends().Equal(awayT0.Add(MaxAwayFor)) {
		t.Errorf("a date a year ahead ends at %v", far.Ends())
	}
	st := Settings{Away: &Away{By: "octo\x00 ", Since: awayT0, Until: awayT0.Add(time.Hour)}}.Clean()
	if st.Away == nil || st.Away.By != "octo" {
		t.Errorf("clean: %+v", st.Away)
	}
}

// Saving checks the cap whatever the edit does: an Update that writes away
// mode more than 60 days ahead is refused and nothing is saved.
func TestAwayUpdateRefusesTooLong(t *testing.T) {
	t.Parallel()
	s := &Store{Base: config.Default()}
	_, _, err := s.Update("acme/app", func(st *Settings) {
		st.Away = &Away{By: "octo", Since: awayT0, Until: awayT0.Add(MaxAwayFor + time.Minute)}
	})
	if !errors.Is(err, ErrAwayTooLong) {
		t.Fatalf("err %v, want ErrAwayTooLong", err)
	}
	if _, ok := s.Get("acme/app"); ok {
		t.Fatal("saved anyway")
	}
	if _, _, err := s.Update("acme/app", func(st *Settings) {
		if err := SetAway(st, "octo", awayT0.Add(7*24*time.Hour), AwayChoices{}, awayT0); err != nil {
			t.Error(err)
		}
	}); err != nil {
		t.Fatal(err)
	}
	if st, _ := s.Get("acme/app"); !st.Away.On(awayT0) {
		t.Fatalf("away not saved: %+v", st.Away)
	}
}

// Away mode changes nothing but itself and its stricter choices: the merge
// rules, budgets and the planner and ideas settings stay as they are. "Pause
// new work" is Pause everything with no until; "Only people merge" is Hand
// out work, only where the mode was Full.
func TestSetAwayChangesNothingElse(t *testing.T) {
	t.Parallel()
	pol := mergerule.Policy{Rules: []mergerule.Rule{{Name: "Web", When: mergerule.Cond{Touches: []string{"web/**"}}, Then: mergerule.Outcome{Kind: mergerule.AgentMerges}}}, Default: mergerule.Outcome{Kind: mergerule.People, People: 1}}
	st := good("acme/app", awayT0)
	st.Merge = &pol
	st.DailyStarts, st.MaxAgents, st.ReviewParallel = 40, 6, 3
	st.Planner, st.PlannerDaily, st.Ideas, st.Improver = config.PlannerAll, 4, "decide", "on"
	st.MergepaceMerges = new(bool)
	*st.MergepaceMerges = true
	before := st
	if err := SetAway(&st, "octo", awayT0.Add(14*24*time.Hour), AwayChoices{PauseNewWork: true, OnlyPeopleMerge: true}, awayT0); err != nil {
		t.Fatal(err)
	}
	if end := awayT0.Add(14 * 24 * time.Hour); st.Paused == nil || !st.Paused.On(awayT0) || !st.Paused.Until.Equal(end) || st.Paused.By != "octo" {
		t.Errorf("pause = %+v, want everything paused until %s", st.Paused, end)
	}
	if st.ModeNow() != ModeHandOut || !st.Away.Paused || !st.Away.HandOut {
		t.Errorf("mode %s, away %+v", st.ModeNow(), st.Away)
	}
	rest := st
	rest.Away, rest.Paused, rest.Mode = nil, nil, ""
	if !reflect.DeepEqual(rest, before) {
		t.Errorf("away mode changed other settings:\n%+v\nwant\n%+v", rest, before)
	}
	if !reflect.DeepEqual(*st.Merge, pol) {
		t.Error("merge rules changed")
	}
	// Ending it changes nothing but its date: the pause and mode stay.
	ended := st
	if !EndAway(&ended, awayT0.Add(time.Hour)) || ended.Away.On(awayT0.Add(time.Hour)) {
		t.Fatalf("EndAway: %+v", ended.Away)
	}
	if !ended.Paused.Until.IsZero() || ended.Paused.By != st.Paused.By || ended.Mode != st.Mode || !reflect.DeepEqual(ended.Merge, st.Merge) {
		t.Error("ending away mode loosened something")
	}
	if EndAway(&ended, awayT0.Add(2*time.Hour)) {
		t.Error("ended twice")
	}

	// A stricter mode stays as it is; Watch only is never made Hand out.
	watch := good("acme/app", awayT0)
	watch.Mode = ModeWatch
	if err := SetAway(&watch, "octo", awayT0.Add(time.Hour), AwayChoices{OnlyPeopleMerge: true}, awayT0); err != nil || watch.ModeNow() != ModeWatch || watch.Away.HandOut {
		t.Errorf("watch only: %v, mode %s, away %+v", err, watch.ModeNow(), watch.Away)
	}
	// A shorter pause of a person's is replaced by one that lasts to
	// away mode's day; one already until a person resumes, or lasting
	// longer, is a person's, not away mode's, and keeps its end.
	timed := good("acme/app", awayT0)
	timed.Paused = &Pause{By: "hubot", Since: awayT0, Until: awayT0.Add(time.Hour)}
	if err := SetAway(&timed, "octo", awayT0.Add(48*time.Hour), AwayChoices{PauseNewWork: true}, awayT0); err != nil || !timed.Paused.Until.Equal(awayT0.Add(48*time.Hour)) || !timed.Away.Paused {
		t.Errorf("timed pause: %v, %+v, %+v", err, timed.Paused, timed.Away)
	}
	longer := good("acme/app", awayT0)
	longer.Paused = &Pause{By: "hubot", Since: awayT0, Until: awayT0.Add(72 * time.Hour)}
	if err := SetAway(&longer, "octo", awayT0.Add(48*time.Hour), AwayChoices{PauseNewWork: true}, awayT0); err != nil || longer.Paused.By != "hubot" || longer.Away.Paused {
		t.Errorf("longer pause: %v, %+v, %+v", err, longer.Paused, longer.Away)
	}
	held := good("acme/app", awayT0)
	held.Paused = &Pause{By: "hubot", Since: awayT0}
	if err := SetAway(&held, "octo", awayT0.Add(48*time.Hour), AwayChoices{PauseNewWork: true}, awayT0); err != nil || held.Paused.By != "hubot" || held.Away.Paused {
		t.Errorf("held pause: %v, %+v, %+v", err, held.Paused, held.Away)
	}
}

// "You're back. Looser: …" lists only what away mode set and is still on,
// and only once it has ended.
func TestAwayLooser(t *testing.T) {
	t.Parallel()
	st := good("acme/app", awayT0)
	until := awayT0.Add(72 * time.Hour)
	if err := SetAway(&st, "octo", until, AwayChoices{PauseNewWork: true, OnlyPeopleMerge: true}, awayT0); err != nil {
		t.Fatal(err)
	}
	if l := st.AwayLooser(until.Add(-time.Second)); l != nil {
		t.Errorf("while away: %v", l)
	}
	// Its pause ends by itself on the day, so only the mode is left.
	if l := st.AwayLooser(until); !slices.Equal(l, []string{AwayLooserMerge}) {
		t.Errorf("after: %v", l)
	}
	// Coming back early keeps the pause until a person resumes.
	early := st
	if !EndAway(&early, awayT0.Add(time.Hour)) || !early.Paused.Until.IsZero() {
		t.Fatalf("early: %+v", early.Paused)
	}
	if l := early.AwayLooser(until.Add(24 * time.Hour)); !slices.Equal(l, []string{AwayLooserResume, AwayLooserMerge}) {
		t.Errorf("early: %v", l)
	}
	resumed := early
	resumed.Paused = nil
	until = awayT0.Add(time.Hour)
	if l := resumed.AwayLooser(until); !slices.Equal(l, []string{AwayLooserMerge}) {
		t.Errorf("resumed: %v", l)
	}
	resumed.Mode = ModeFull
	if l := resumed.AwayLooser(until); l != nil {
		t.Errorf("all undone: %v", l)
	}
	// Set again while on: the choices made before still count.
	again := st
	if err := SetAway(&again, "hubot", awayT0.Add(96*time.Hour), AwayChoices{}, awayT0.Add(time.Hour)); err != nil || !again.Away.Paused || !again.Away.HandOut {
		t.Errorf("set again: %v, %+v", err, again.Away)
	}
	plain := good("acme/app", awayT0)
	_ = SetAway(&plain, "octo", until, AwayChoices{}, awayT0)
	if l := plain.AwayLooser(until); l != nil {
		t.Errorf("no choices: %v", l)
	}
}

// A save of other settings, or "Use the server's settings", never sets or
// ends away mode: only Update does.
func TestAwayKeptBySetAndReset(t *testing.T) {
	t.Parallel()
	s := &Store{Base: config.Default()}
	if _, _, err := s.Update("acme/app", func(st *Settings) {
		_ = SetAway(st, "octo", awayT0.Add(24*time.Hour), AwayChoices{}, awayT0)
	}); err != nil {
		t.Fatal(err)
	}
	saved, _ := s.Get("acme/app")
	stale := good("acme/app", awayT0)
	stale.MaxAgents = 3
	if err := s.Set(stale); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get("acme/app"); !reflect.DeepEqual(got.Away, saved.Away) || got.MaxAgents != 3 {
		t.Errorf("Set: away %+v, max %d", got.Away, got.MaxAgents)
	}
	if err := s.Reset("acme/app", awayT0); err != nil {
		t.Fatal(err)
	}
	if got, ok := s.Get("acme/app"); !ok || !reflect.DeepEqual(got.Away, saved.Away) {
		t.Errorf("Reset dropped away mode: %+v", got.Away)
	}
	// Set never adds away mode where none is saved.
	other := good("acme/web", awayT0)
	other.Away = &Away{By: "octo", Since: awayT0, Until: awayT0.Add(time.Hour)}
	if err := s.Set(other); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get("acme/web"); got.Away != nil {
		t.Errorf("Set added away mode: %+v", got.Away)
	}
}

// The pause away mode makes ends on the day picked, by itself; an end a
// person set for another pause meanwhile is left alone: changing the day
// doesn't move it, and it is no longer away mode's to list.
func TestAwayPauseEndsOnItsDay(t *testing.T) {
	t.Parallel()
	st := good("acme/app", awayT0)
	until := awayT0.Add(72 * time.Hour)
	if err := SetAway(&st, "octo", until, AwayChoices{PauseNewWork: true}, awayT0); err != nil {
		t.Fatal(err)
	}
	if st.PausedAt(until.Add(-time.Second)) == nil {
		t.Fatal("not paused before the day ends")
	}
	if st.PausedAt(until) != nil {
		t.Fatal("still paused when the day ended")
	}
	// Setting a new day moves its pause's end with it.
	moved := st
	later := awayT0.Add(96 * time.Hour)
	if err := SetAway(&moved, "octo", later, AwayChoices{}, awayT0.Add(time.Hour)); err != nil || !moved.Paused.Until.Equal(later) || !moved.Away.Paused {
		t.Fatalf("moved: %v, %+v", err, moved.Paused)
	}
	// A person pauses again with another end: away mode leaves it alone.
	mine := st
	mine.Paused = &Pause{By: "hubot", Since: awayT0.Add(time.Hour), Until: awayT0.Add(200 * time.Hour)}
	if err := SetAway(&mine, "octo", later, AwayChoices{}, awayT0.Add(2*time.Hour)); err != nil || !mine.Paused.Until.Equal(awayT0.Add(200*time.Hour)) || mine.Away.Paused {
		t.Fatalf("person's pause: %v, %+v, %+v", err, mine.Paused, mine.Away)
	}
	if EndAway(&mine, awayT0.Add(3*time.Hour)); !mine.Paused.Until.Equal(awayT0.Add(200 * time.Hour)) {
		t.Fatalf("I'm back changed a person's pause: %+v", mine.Paused)
	}
}

// The zone saved with away mode reads back as the same clock, a named one
// or a plain offset, and a zone it can't read is UTC.
func TestAwayZoneRoundTrip(t *testing.T) {
	t.Parallel()
	toronto, err := time.LoadLocation("America/Toronto")
	if err != nil {
		t.Skip("no zone data")
	}
	for _, c := range []struct {
		loc  *time.Location
		want string
		off  int
	}{
		{toronto, "America/Toronto", -5 * 3600},
		{time.FixedZone("", 5*3600+1800), "UTC+05:30", 5*3600 + 1800},
		{time.FixedZone("", -8*3600), "UTC-08:00", -8 * 3600},
		{time.UTC, "", 0},
	} {
		name := ZoneName(c.loc)
		if name != c.want {
			t.Errorf("ZoneName = %q, want %q", name, c.want)
		}
		_, off := time.Date(2027, 1, 15, 12, 0, 0, 0, time.UTC).In((&Away{Zone: name}).Location()).Zone()
		if off != c.off {
			t.Errorf("%q reads back as offset %d, want %d", name, off, c.off)
		}
	}
	if (&Away{Zone: "Nowhere/Land"}).Location() != time.UTC || (&Away{Zone: "UTCjunk"}).Location() != time.UTC {
		t.Error("an unreadable zone isn't UTC")
	}
}
