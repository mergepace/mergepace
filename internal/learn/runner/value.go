package runner

import (
	"encoding/json"
	"time"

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

// sideNow is the side of t in force at now; ok is false when no side is:
// t isn't trying, or now is before its day 0 or after its end.
func sideNow(t learn.Trial, now time.Time) (learn.Side, bool) {
	if t.State != stateTrying || !now.Before(t.Ends) {
		return learn.SideOld, false
	}
	n := DayOf(t, now)
	if n < 0 || n >= learn.TrialDays {
		return learn.SideOld, false
	}
	return learn.DaySide(t.Seed, n), true
}

// base is the value t's saved setting must hold for t to be laid over it:
// the old value, or for a look again the kept (new) one.
func base(t learn.Trial) json.RawMessage {
	if lookAgain(t) {
		return t.New
	}
	return t.Old
}

// Value is the value of number in force for t's repository at now, saved
// being the value saved in its settings. A trial of number lays its new
// value over it on its new days while it is trying (a look again lays the
// value before the kept one on its old days), and only while the saved
// value is still the one the trial started from: before day 0, after the
// end, on the other days, for an ended trial, a trial of another setting,
// an unreadable value or a saved value changed since the start (an admin
// changed the setting), it is saved. The organization's cap and the daily
// start budget are applied after it, so they still win.
func Value(t learn.Trial, number string, saved int, now time.Time) int {
	if t.Setting != number || !IsNumber(number) {
		return saved
	}
	side, ok := sideNow(t, now)
	if !ok {
		return saved
	}
	if b, ok := intOf(base(t)); !ok || b != saved {
		return saved
	}
	laid := t.New
	if lookAgain(t) {
		if side == learn.SideNew {
			return saved
		}
		laid = t.Old
	} else if side != learn.SideNew {
		return saved
	}
	v, ok := intOf(laid)
	if !ok || !inLimits(number, v) {
		return saved
	}
	return v
}

// On reports whether t lays its change of setting (one of the changes
// Mergepace already makes: routing.folders_first on, or a file added to
// routing.one_at_a_time) over the saved settings at now: only on its new
// days while it is trying. path is the file for routing.one_at_a_time.
// The change only holds work or reorders it, so laying it is never looser
// than the saved settings.
func On(t learn.Trial, setting string, now time.Time) (path string, on bool) {
	if t.Setting != setting || !isAuto(setting) {
		return "", false
	}
	side, ok := sideNow(t, now)
	if !ok || side != learn.SideNew {
		return "", false
	}
	if setting == SettingOneAtATime {
		tg := targetOf(t)
		if tg.Path == "" {
			return "", false
		}
		return tg.Path, true
	}
	return "", true
}

// intOf is a saved value read as a whole number.
func intOf(raw json.RawMessage) (int, bool) {
	var v int
	if len(raw) == 0 || json.Unmarshal(raw, &v) != nil {
		return 0, false
	}
	return v, true
}
