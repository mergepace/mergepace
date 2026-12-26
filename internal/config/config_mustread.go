package config

import (
	"fmt"
	"slices"
	"strings"

	"github.com/mergepace/mergepace/internal/agentrules"
)

// What happens when a must-read reference wasn't received
// (docs/design/mustread/README.md, "What it is", "What counts as
// received"; #1226): one choice for each level, with the names principles
// use. The strictest of the levels above wins.
//
// The values are ranked strictest first (MustReadNotReceivedChoices):
// Block the merge, then Send it back, then Warn. Left out is Send it back
// (the design's start); a value Mergepace can't read counts as Block the
// merge, never as not set (fail closed).
var MustReadNotReceivedChoices = []string{agentrules.BlockMerge, agentrules.SendBack, agentrules.Warn}

// MustReadNotReceivedDefault is the value left out means.
const MustReadNotReceivedDefault = agentrules.SendBack

// CleanMustReadNotReceived reads v as one of MustReadNotReceivedChoices,
// ignoring case and spaces: left out is MustReadNotReceivedDefault, and a
// value Mergepace can't read is the strictest.
func CleanMustReadNotReceived(v string) string {
	if strings.TrimSpace(v) == "" {
		return MustReadNotReceivedDefault
	}
	return cleanChoice(MustReadNotReceivedChoices, v)
}

// MustReadNotReceivedIn is c's must_read.not_received as Mergepace acts on
// it.
func (c Config) MustReadNotReceivedIn() string {
	return CleanMustReadNotReceived(c.MustRead.NotReceived)
}

// MustReadNotReceivedTitle is a value as people read it: "Block the
// merge", "Send it back" or "Warn". A value Mergepace can't read is read
// as it acts on it.
func MustReadNotReceivedTitle(v string) string {
	switch CleanMustReadNotReceived(v) {
	case agentrules.BlockMerge:
		return "Block the merge"
	case agentrules.Warn:
		return "Warn"
	}
	return "Send it back"
}

// MustReadNotReceivedError says what is wrong with v as
// must_read.not_received, or nil: one of its values, or left out.
func MustReadNotReceivedError(v string) error {
	if v == "" || knownChoice(MustReadNotReceivedChoices, v) {
		return nil
	}
	return fmt.Errorf("must_read.not_received must be one of %s, not %q. Leave it out for %s", strings.Join(MustReadNotReceivedChoices, ", "), v, MustReadNotReceivedDefault)
}

// MustReadNotReceivedLooser says what gets looser when
// must_read.not_received goes from was to now, each read as Mergepace acts
// on it: one "Looser:" line for any move towards Warn (Block the merge to
// Send it back, or either to Warn), none for a move the other way or none.
func MustReadNotReceivedLooser(was, now string) []string {
	w, n := CleanMustReadNotReceived(was), CleanMustReadNotReceived(now)
	if slices.Index(MustReadNotReceivedChoices, n) <= slices.Index(MustReadNotReceivedChoices, w) {
		return nil
	}
	var what string
	switch n {
	case agentrules.Warn:
		what = "a pull request whose agent didn't read a must-read reference is no longer held: the check only warns"
	default:
		what = "a pull request whose agent didn't read a must-read reference goes back to the agent, and no longer needs an admin to waive it"
	}
	return []string{fmt.Sprintf("Looser: when a must-read wasn't received, was %q, now %q: %s.", MustReadNotReceivedTitle(w), MustReadNotReceivedTitle(n), what)}
}
