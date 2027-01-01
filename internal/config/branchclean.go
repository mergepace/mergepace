package config

import (
	"fmt"
	"strings"
	"time"
)

// leftover_branches (#1647): whether Mergepace deletes an agent's branch
// that was left over once its task ended (internal/branchclean), and how
// long after. It deletes from the repository, so it is off until an admin
// turns it on, and a value Mergepace can't read is off (fail closed).
const (
	LeftoverOff = "off"
	Leftover30  = "30 days"
	Leftover14  = "14 days"
	Leftover7   = "7 days"
	// LeftoverOn is the word for "on, with the usual wait": read as
	// Leftover7.
	LeftoverOn = "on"
)

// LeftoverChoices are leftover_branches' values, strictest first: off
// deletes nothing, and a longer wait deletes less.
var LeftoverChoices = []string{LeftoverOff, Leftover30, Leftover14, Leftover7}

// CleanLeftover reads v as one of LeftoverChoices, ignoring case and
// spaces; "on" is Leftover7. Anything else, left out included, is off.
func CleanLeftover(v string) string {
	v = strings.Join(strings.Fields(strings.ToLower(v)), " ")
	if v == LeftoverOn {
		return Leftover7
	}
	return cleanChoice(LeftoverChoices, v)
}

// LeftoverWait is how long after its last push an agent's leftover branch
// is kept under v, read as CleanLeftover reads it: 0 when it is off.
func LeftoverWait(v string) time.Duration {
	switch CleanLeftover(v) {
	case Leftover30:
		return 30 * 24 * time.Hour
	case Leftover14:
		return 14 * 24 * time.Hour
	case Leftover7:
		return 7 * 24 * time.Hour
	}
	return 0
}

// LeftoverError says what is wrong with v as leftover_branches, or nil:
// one of LeftoverChoices, on, or left out.
func LeftoverError(v string) error {
	if strings.TrimSpace(v) == "" || CleanLeftover(v) != LeftoverOff || strings.EqualFold(strings.TrimSpace(v), LeftoverOff) {
		return nil
	}
	return fmt.Errorf("leftover_branches must be off, on, 7 days, 14 days or 30 days, not %q. Leave it out for off", v)
}

// LeftoverLooser says what gets looser when leftover_branches goes from
// was to now: one "Looser:" line when it is turned on or its wait gets
// shorter, nil otherwise. Both are read as CleanLeftover reads them.
func LeftoverLooser(was, now string) []string {
	w, n := LeftoverWait(was), LeftoverWait(now)
	switch {
	case n == 0 || w == n:
		return nil
	case w == 0:
		return []string{"Looser: Mergepace deletes agents' branches whose task ended, " + CleanLeftover(now) + " after their last push. Each delete is in the history with its last commit."}
	case n < w:
		return []string{"Looser: agents' leftover branches are deleted sooner, " + CleanLeftover(now) + " after their last push instead of " + CleanLeftover(was) + "."}
	}
	return nil
}
