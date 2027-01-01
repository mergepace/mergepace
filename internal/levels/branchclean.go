package levels

import (
	"time"

	"github.com/mergepace/mergepace/internal/config"
)

// LeftoverBranches is leftover_branches, "Delete leftover branches"
// (#1647), as a level setting: off, or how long after its last push an
// agent's leftover branch is deleted. Off is the strictest, then a longer
// wait, so a level above can keep it off, or keep the wait long, below.
// Not set is off, and so is a value Mergepace can't read, never the one
// from above.
const LeftoverBranches Setting = "leftover_branches"

// leftoverDefs are its settings, added to defs after the others.
var leftoverDefs = []Def{leftoverDef()}

func leftoverDef() Def {
	d := rankedDef(LeftoverBranches, "Delete leftover branches", "leftover_branches in the server's .mergepace.yml",
		"off, 30 days, 14 days or 7 days", "off, then a longer wait: repositories can only turn it off or wait longer",
		config.LeftoverChoices, config.CleanLeftover)
	// A value of another type is refused, not dropped for a looser one from
	// above: the reader then keeps it off.
	d.refuse = true
	return d
}

// leftoverLines adds the lines of a change of LeftoverBranches, each side
// as Mergepace reads it (not set is off).
func leftoverLines(c *change, d Def, b, a Resolved) {
	switchLines(c, d, leftoverOf(b), leftoverOf(a), config.LeftoverLooser)
}

// leftoverOf is r's value as Mergepace reads it.
func leftoverOf(r Resolved) string {
	v, _ := r.Value.(string)
	return config.CleanLeftover(v)
}

// LeftoverWait is how long after its last push an agent's leftover branch
// of a repository is kept before Mergepace deletes it, eff its settings in
// force and cfg its config (the server file's leftover_branches, when no
// level sets it): 0 when it is off. Not set, and a value Mergepace can't
// read, is off.
func LeftoverWait(eff Effective, cfg config.Config) time.Duration {
	if r := eff.Get(LeftoverBranches); r.Set {
		v, _ := r.Value.(string)
		return config.LeftoverWait(v)
	}
	return config.LeftoverWait(cfg.LeftoverBranches)
}
