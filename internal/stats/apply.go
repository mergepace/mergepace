package stats

import (
	"time"

	"github.com/mergepace/mergepace/internal/config"
)

// Applying an auto suggestion (design, "Suggestions that act", kind 2).
// Decide is pure: the background worker reads the facts, asks Decide on
// each tick and applies only what it allows (AutoApplies, build step 3).
const (
	// ApplyHeldFor is how far apart the two ticks in a row must be on which
	// the suggestion's condition held.
	ApplyHeldFor = 15 * time.Minute
	// ApplyQuietFor is how long after an admin set the setting by hand at a
	// level, or after the same rule was undone there, Mergepace doesn't
	// apply it there again (it shows as ask meanwhile).
	ApplyQuietFor = 30 * 24 * time.Hour
	// FirstFor is how long rule 10 hands the blocker out first
	// (routing.first, at most config.MaxFirstDays).
	FirstFor = config.MaxFirstDays * 24 * time.Hour
)

// The settings an auto suggestion changes, by their names in the levels
// and the server's file.
const (
	TargetOneAtATime = "routing.one_at_a_time" // rule 9: add the file
	TargetFirst      = "routing.first"         // rule 10: hand the blocker out first
	// TargetFoldersFirst is rule 21: turn tasks in free folders first back on.
	TargetFoldersFirst = "routing.folders_first"
)

// AutoTarget is the change an auto suggestion makes: the setting and what
// it adds there. No change is ever looser: a longer routing.one_at_a_time
// list, one more task handed out first, or routing.folders_first turned on
// only holds work or reorders it.
type AutoTarget struct {
	Setting string // TargetOneAtATime, TargetFirst or TargetFoldersFirst
	// Path is the file added to routing.one_at_a_time (TargetOneAtATime).
	Path string
	// Ref is the task handed out first (TargetFirst), as routing.first keeps
	// it (config.NormalFirstRef); it is handed out first for FirstFor.
	Ref string
}

// Key is what tells this change from another of the same rule: its file or
// task, and "on" for routing.folders_first, which has neither.
func (t AutoTarget) Key() string {
	if t.Setting == TargetFoldersFirst {
		return "on"
	}
	return t.Path + t.Ref
}

// Target is the change s makes when it is applied; ok is false when s
// isn't one of the three auto rows (rule 9 for a file that isn't generated,
// rule 10 for a task, rule 21), or its file or task can't be read: then a person
// decides (fail closed).
func Target(s Suggestion) (AutoTarget, bool) {
	if s.Kind != KindAuto {
		return AutoTarget{}, false
	}
	switch s.ID {
	case SuggestFileClash:
		p := numberOf(s, "File")
		if p == "" || config.OneAtATimeError([]string{p}) != nil {
			return AutoTarget{}, false
		}
		return AutoTarget{Setting: TargetOneAtATime, Path: p}, true
	case SuggestWaitsOnTask:
		// routing.first holds tasks: a pull request the tasks wait on is
		// never handed out, so a person gets it reviewed and merged.
		if s.HostLink != HostTask {
			return AutoTarget{}, false
		}
		ref := config.NormalFirstRef(s.HostRef)
		if config.FirstRefError(ref) != nil {
			return AutoTarget{}, false
		}
		return AutoTarget{Setting: TargetFirst, Ref: ref}, true
	case SuggestFolderQueue:
		return AutoTarget{Setting: TargetFoldersFirst}, true
	}
	return AutoTarget{}, false
}

// numberOf is the value of s's number labelled label, or "".
func numberOf(s Suggestion, label string) string {
	for _, n := range s.Numbers {
		if n.Label == label {
			return n.Value
		}
	}
	return ""
}

// ApplyFacts are what Decide needs about the level the suggestion is for
// and the setting it changes (Target). The zero value is facts that
// couldn't be read: it gives ask.
type ApplyFacts struct {
	// Read is true when the facts below were read. False (they couldn't
	// be) gives ask.
	Read bool
	// Apply is suggestions.apply in force at the level: config.SuggestionsAsk,
	// config.SuggestionsAuto or config.SuggestionsTry (which makes the same
	// changes auto does); anything else counts as ask.
	Apply string
	// LockedAbove is true when a level above locks the setting Target
	// changes (locked or stricter: Mergepace never applies over a lock).
	LockedAbove bool
	// SetByHand is when an admin last set that setting by hand at this
	// level; zero when never.
	SetByHand time.Time
	// Undone is when the same rule was last undone at this level; zero when
	// never.
	Undone time.Time
	// Tried is true when try is in force and offered at the level: then
	// the two changes that can be switched by day (routing.one_at_a_time
	// and routing.folders_first) are measured by a trial first, which
	// makes them only when they help (learning design, "Numbers").
	Tried bool
}

// The reasons Decide gives, in plain words. Each one but WhyApplied says
// why the suggestion shows as ask.
const (
	WhyApplied      = "Mergepace made this change: it held on two checks 15 minutes apart."
	WhyNotAuto      = "A person decides this one."
	WhyNotRead      = "Mergepace couldn't read this level's settings, so a person decides."
	WhyAskSet       = "Apply suggestions is set to ask here, so a person decides."
	WhyLocked       = "A level above locks this setting, so a person decides."
	WhySetByHand    = "An admin changed this setting here in the last 30 days, so a person decides."
	WhyUndone       = "This change was undone here in the last 30 days, so a person decides."
	WhyNotHeldTwice = "Mergepace makes this change once it holds on two checks 15 minutes apart."
	WhyTried        = "Mergepace tries this change on half of 14 days first, and keeps it only if it helps."
	// NotMeasured is said of a task handed out first under try: it can't be
	// switched by day, so no trial measures it.
	NotMeasured = "Not measured: a task handed out first can't be switched on and off by day"
)

// Measured reports whether t's change is measured by a trial before it is
// made, under try: the two that can be switched by day.
func Measured(t AutoTarget) bool {
	return t.Setting == TargetOneAtATime || t.Setting == TargetFoldersFirst
}

// Decide says whether the auto suggestion s is applied now, at the level
// facts are about, and why. seen are the times of the ticks in a row on
// which s's condition held, oldest first, ending with this tick (a tick on
// which it didn't hold starts the list again). It applies only when s is
// one of the auto rows (Target), the facts were read, suggestions.apply
// in force is auto or try, the setting isn't locked above, no admin set it by hand
// at this level and the same rule wasn't undone there in the last
// ApplyQuietFor, under try the change isn't one a trial measures first
// (Measured), and the condition held on the last two ticks, at least
// ApplyHeldFor apart. Otherwise s shows as ask, with the reason. A time
// after now can't be trusted: it counts as recent (fail closed).
func Decide(s Suggestion, seen []time.Time, facts ApplyFacts, now time.Time) (apply bool, why string) {
	t, ok := Target(s)
	if !ok {
		return false, WhyNotAuto
	}
	switch {
	case !facts.Read:
		return false, WhyNotRead
	case !config.SuggestionsAct(facts.Apply):
		return false, WhyAskSet
	case facts.LockedAbove:
		return false, WhyLocked
	case within(facts.SetByHand, ApplyQuietFor, now):
		return false, WhySetByHand
	case within(facts.Undone, ApplyQuietFor, now):
		return false, WhyUndone
	case facts.Tried && Measured(t):
		return false, WhyTried
	}
	if n := len(seen); n < 2 || seen[n-1].After(now) || seen[n-1].Sub(seen[n-2]) < ApplyHeldFor {
		return false, WhyNotHeldTwice
	}
	return true, WhyApplied
}

// within reports whether t is set and less than d before now, or after now.
func within(t time.Time, d time.Duration, now time.Time) bool {
	return !t.IsZero() && now.Sub(t) < d
}
