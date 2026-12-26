package levels

import (
	"fmt"

	"github.com/mergepace/mergepace/internal/config"
)

// MustReadNotReceived is "When it wasn't received" (docs/design/mustread/
// README.md, "What it is", "What a person sees"; #1226): what happens when
// an agent didn't read a reference marked must-read, one choice for each
// level. A ranked choice, strictest first (Block the merge, Send it back,
// Warn), so the strictest of the levels above wins where one is set
// stricter, and a lock holds. Not set is Send it back; a value Mergepace
// can't read counts as Block the merge, never as not set. Any move
// towards Warn asks "Looser:" first (mustReadLines).
const MustReadNotReceived Setting = "must_read.not_received"

// mustReadDefs are its settings, added to defs after the others.
var mustReadDefs = []Def{
	rankedDef(MustReadNotReceived, "When a must-read wasn't received", "must_read.not_received in the server's .mergepace.yml",
		"block_merge, send_back or warn", "block_merge, then send_back, then warn: repositories can only move towards block_merge",
		config.MustReadNotReceivedChoices, config.CleanMustReadNotReceived),
}

// mustReadValue is a side of a change as Mergepace reads it: not set is
// the default, Send it back.
func mustReadValue(r Resolved) string {
	if !r.Set {
		return config.MustReadNotReceivedDefault
	}
	s, _ := r.Value.(string)
	return config.CleanMustReadNotReceived(s)
}

// mustReadLines adds the lines of a change of MustReadNotReceived: the
// "Looser:" line for a move towards Warn, else one line saying what it
// was and is.
func mustReadLines(c *change, d Def, b, a Resolved) {
	was, now := mustReadValue(b), mustReadValue(a)
	if was == now {
		return // the same in force, written differently
	}
	if lines := config.MustReadNotReceivedLooser(was, now); len(lines) > 0 {
		for _, l := range lines {
			c.looserLine(l)
		}
		return
	}
	c.other = append(c.other, fmt.Sprintf("%s: was %q, now %q.", d.Name, config.MustReadNotReceivedTitle(was), config.MustReadNotReceivedTitle(now)))
}
