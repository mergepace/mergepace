package runner

import (
	"encoding/json"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/learn"
)

// The trial states the runner reads and writes (the store's own, by
// value: this package doesn't import the database).
const (
	stateTrying   = "trying"
	stateWatching = "watching"
	stateKept     = "kept"
	stateDropped  = "dropped"
	stateStopped  = "stopped"
)

// day is one UTC day.
const day = 24 * time.Hour

// FirstDay is when t's day 0 starts: its end less learn.TrialDays days.
// Both come from the saved trial, so a restart or another server copy
// counts the same days.
func FirstDay(t learn.Trial) time.Time { return t.Ends.UTC().Add(-learn.TrialDays * day) }

// DayOf is the trial day now is in (0 to 13), -1 before day 0 and
// learn.TrialDays or more after the last.
func DayOf(t learn.Trial, now time.Time) int {
	d := now.UTC().Sub(FirstDay(t))
	if d < 0 {
		return -1
	}
	return int(d / day)
}

// Value is the value of "Reviewers at once" in force for t's repository at
// now, saved being the value saved in its settings. It is the trial's new
// value only on its new days while it is trying, and only while the saved
// value is still the one the trial started from: before day 0, after the
// end, on an old day, for an ended trial, a trial of another setting, an
// unreadable value or a saved value changed since the start (an admin
// changed the setting), it is saved. The organization's cap and the daily
// start budget are applied after it, so they still win.
func Value(t learn.Trial, saved int, now time.Time) int {
	if t.State != stateTrying || t.Setting != config.TrialReviewParallel || !now.Before(t.Ends) {
		return saved
	}
	old, ok := intOf(t.Old)
	if !ok || old != saved {
		return saved
	}
	v, ok := intOf(t.New)
	if !ok || v < 1 || v > config.MaxTrialReviewParallel {
		return saved
	}
	if learn.DaySide(t.Seed, DayOf(t, now)) != learn.SideNew {
		return saved
	}
	return v
}

// intOf is a saved value read as a whole number.
func intOf(raw json.RawMessage) (int, bool) {
	var v int
	if len(raw) == 0 || json.Unmarshal(raw, &v) != nil {
		return 0, false
	}
	return v, true
}
