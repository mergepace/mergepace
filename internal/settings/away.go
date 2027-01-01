package settings

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"
)

// Away mode (launch design, "A ready-made team (amendment, 2026-11-07)",
// "Away mode"; #861): "I'm away until <date>", at most MaxAwayFor ahead,
// set or ended by any admin. It ends by itself at its date, decided from
// the saved date whenever it is read (Away.On), never by a timer. While it
// is on, only urgent notifications go out (internal/notify, AwayKeeps).
//
// It never makes anything looser: merge rules, budgets and the planner and
// ideas settings don't change. Its two optional choices are stricter and
// use the existing settings, so they show and work as those do: "Pause
// everything while I'm away" is Pause everything (Paused) until away mode's
// day (#1815), and "Only people
// merge" is the mode Hand out work (ModeHandOut) when the mode was looser
// (Full). Both stay when away ends: nothing loosens until an admin does it
// (AwayLooser lists what would).

// MaxAwayFor is how far ahead away mode's date may be.
const MaxAwayFor = 60 * 24 * time.Hour

// Away is one "I'm away until <date>": who set it, since when and until
// when, and which stricter choices it made itself.
type Away struct {
	By    string    `json:"by"`
	Since time.Time `json:"since"`
	Until time.Time `json:"until"`
	// Paused: away mode paused everything (Pause new work), where nothing
	// was paused until a person resumes.
	Paused bool `json:"paused,omitempty"`
	// HandOut: away mode set the mode to Hand out work (Only people
	// merge), where it was Full.
	HandOut bool `json:"hand_out,omitempty"`
	// PauseEnd is the "until" of the pause away mode made (Paused): the
	// day it ends on. The pause is away mode's only while it still has
	// exactly this end (a person who pauses again, or changes the end,
	// makes it theirs). Zero once away mode ended: the pause then stays
	// until a person resumes.
	PauseEnd time.Time `json:"pause_end,omitempty"`
	// Zone is the time zone of the person who left (ZoneName), so the day
	// it ends on is read on their clock.
	Zone string `json:"zone,omitempty"`
}

// MaxZoneName is the longest Zone kept.
const MaxZoneName = 64

// ZoneName is how a time zone is saved with away mode: its IANA name, or
// its offset ("UTC+02:00") for a zone without a name. "" for UTC.
func ZoneName(loc *time.Location) string {
	if loc == nil || loc == time.UTC || loc.String() == "UTC" {
		return ""
	}
	if name := loc.String(); name != "" && name != "Local" {
		return name
	}
	_, off := time.Unix(0, 0).In(loc).Zone()
	sign := '+'
	if off < 0 {
		sign, off = '-', -off
	}
	return fmt.Sprintf("UTC%c%02d:%02d", sign, off/3600, off%3600/60)
}

// Location is the time zone the person who left is in; UTC when none was
// saved or it can't be read.
func (a *Away) Location() *time.Location {
	if a == nil || a.Zone == "" {
		return time.UTC
	}
	if rest, ok := strings.CutPrefix(a.Zone, "UTC"); ok && rest != "" {
		if t, err := time.Parse("-07:00", rest); err == nil {
			_, off := t.Zone()
			return time.FixedZone("", off)
		}
		return time.UTC
	}
	if loc, err := time.LoadLocation(a.Zone); err == nil {
		return loc
	}
	return time.UTC
}

// PauseIsMine reports whether p, the pause in force at now, is the one
// away mode made and nobody changed since: it has the end away mode gave it.
func (a *Away) PauseIsMine(p *Pause, now time.Time) bool {
	return a != nil && a.Paused && p.On(now) && p.Until.Equal(a.PauseEnd)
}

// end is when away mode ends: its Until, never later than MaxAwayFor after
// Since, so a saved date further ahead (not one Mergepace saved) still ends
// in time. A date it can't read (zero, or not after Since) has ended.
func (a *Away) end() time.Time {
	if a.Until.IsZero() || !a.Until.After(a.Since) {
		return a.Since
	}
	if most := a.Since.Add(MaxAwayFor); a.Until.After(most) {
		return most
	}
	return a.Until
}

// On reports whether away mode is in force at now: set, and its date not
// reached. A nil one is never on.
func (a *Away) On(now time.Time) bool {
	return a != nil && now.Before(a.end())
}

// Ended reports whether away mode was set and its date has passed (or it
// was ended early).
func (a *Away) Ended(now time.Time) bool {
	return a != nil && !now.Before(a.end())
}

// Ends is when away mode ends (or ended): the saved date, read as On reads
// it. Zero for nil.
func (a *Away) Ends() time.Time {
	if a == nil {
		return time.Time{}
	}
	return a.end()
}

// clean makes a saved away readable without dropping it: who set it is cut
// or cleared as a pause's is. Its dates are read by On (end), which fails
// closed: a date it can't read has ended, so urgent and other
// notifications go out again.
func (a *Away) clean() *Away {
	if a == nil {
		return nil
	}
	c := *a
	c.By = cleanText(c.By, MaxPauseBy)
	if len(c.Zone) > MaxZoneName {
		c.Zone = ""
	}
	return &c
}

// tooLong refuses away mode set or changed (from was) with a date more
// than MaxAwayFor after it was set: Update checks it, whatever the edit
// did. A saved one is read as ending in time instead (end).
func (a *Away) tooLong(was *Away) error {
	if a == nil || reflect.DeepEqual(a, was) || !a.Until.After(a.Since.Add(MaxAwayFor)) {
		return nil
	}
	return awayTooLong(a.Since)
}

// AwayChoices are the stricter choices made with away mode.
type AwayChoices struct {
	// PauseNewWork pauses everything until away mode's day (Paused), which
	// stops merging too.
	PauseNewWork bool
	// OnlyPeopleMerge sets the mode Hand out work (agents take tasks,
	// people merge) when the mode is Full; merge rules stay as they are.
	OnlyPeopleMerge bool
	// Zone is the person's time zone (ZoneName), saved with away mode.
	Zone string
}

// Errors from SetAway.
var (
	ErrAwayPast = errors.New("Pick a date after now for “I'm away until”.")
	// ErrAwayTooLong's text names the latest date allowed (awayTooLong).
	ErrAwayTooLong = errors.New("Away mode lasts at most 60 days.")
)

// awayTooLong is ErrAwayTooLong saying the latest date allowed from now.
func awayTooLong(now time.Time) error {
	return fmt.Errorf("%w Pick a date on or before %s.", ErrAwayTooLong, now.Add(MaxAwayFor).UTC().Format("Mon 2 Jan 2006"))
}

// SetAway sets away mode on st until until, by by, at now, with the
// stricter choices in c, and changes nothing else: never the merge rules,
// budgets, or the planner and ideas settings. A date not after now, or more
// than MaxAwayFor ahead, is refused in plain words and st is left as it was.
// Setting it again while it is on (a new date) keeps the choices it made
// before. A choice already in force (paused until a person resumes, or a
// mode as strict) isn't away's doing, so ending away won't list it.
func SetAway(st *Settings, by string, until time.Time, c AwayChoices, now time.Time) error {
	if !until.After(now) {
		return ErrAwayPast
	}
	if until.After(now.Add(MaxAwayFor)) {
		return awayTooLong(now)
	}
	a := &Away{By: cleanText(by, MaxPauseBy), Since: now.UTC(), Until: until.UTC(), Zone: c.Zone}
	if len(a.Zone) > MaxZoneName {
		a.Zone = ""
	}
	if old := st.Away; old != nil {
		// The choices it made before still count while what they set is
		// still in force: ending this one lists them too.
		if old.PauseIsMine(st.Paused, now) {
			a.Paused, a.PauseEnd = true, a.Until
			p := *st.Paused
			p.Until = a.Until // its pause ends on the new day
			st.Paused = &p
		}
		a.HandOut = old.HandOut && st.ModeNow() == ModeHandOut
	}
	if c.PauseNewWork && !a.Paused {
		mine := &Pause{By: a.By, Since: a.Since, Until: a.Until}
		// A pause a person made that is stricter (no end, or a later one)
		// stays as it is and isn't away mode's.
		if st.Paused = StricterPause(st.Paused, mine, now); st.Paused == mine {
			a.Paused, a.PauseEnd = true, a.Until
		}
	}
	if c.OnlyPeopleMerge && ModeRank(st.Mode) > ModeRank(ModeHandOut) {
		st.Mode = ModeHandOut
		a.HandOut = true
	}
	st.Away = a
	return nil
}

// EndAway ends away mode at now ("I'm back"), keeping the record of what it
// chose so AwayLooser still lists it. Nothing loosens: a pause or mode it
// set stays. It says whether away mode was on.
func EndAway(st *Settings, now time.Time) bool {
	if !st.Away.On(now) {
		return false
	}
	a := *st.Away
	a.Until = now.UTC() // not after Since or not, it has ended (end)
	if a.PauseIsMine(st.Paused, now) {
		// Coming back early loosens nothing: its pause stays until a
		// person resumes, and AwayLooser lists it.
		p := *st.Paused
		p.Until, a.PauseEnd = time.Time{}, time.Time{}
		st.Paused = &p
	}
	st.Away = &a
	return true
}

// The lines of "You're back. Looser: …" (AwayLooser).
const (
	AwayLooserResume = "resume new work"
	AwayLooserMerge  = "agents merge again"
)

// AwayLooser is what would get looser once away mode has ended, if an admin
// undid the stricter choices it made: AwayLooserResume while the pause it
// set is still on, AwayLooserMerge while the mode it set is still Hand out
// work. None while away mode is on, when it made no choice, or when what it
// set was changed since.
func (st Settings) AwayLooser(now time.Time) []string {
	if !st.Away.Ended(now) {
		return nil
	}
	var out []string
	if st.Away.PauseIsMine(st.Paused, now) {
		out = append(out, AwayLooserResume)
	}
	if st.Away.HandOut && st.ModeNow() == ModeHandOut {
		out = append(out, AwayLooserMerge)
	}
	return out
}

// AwayOn is the away mode in force at now, else nil.
func (st Settings) AwayOn(now time.Time) *Away {
	if st.Away.On(now) {
		return st.Away
	}
	return nil
}
