package levels

import "github.com/mergepace/mergepace/internal/config"

// SaveWork is save_work, "Save work as it goes" (docs/design/resume/
// README.md, section 1; #1471), as a level setting: on or off, off the
// stricter, so a level above can keep it off below. Not set is off, and so
// is a value Mergepace can't read, never the one from above.
const SaveWork Setting = "save_work"

// saveWorkDefs are its settings, added to defs after the others.
var saveWorkDefs = []Def{saveWorkDef()}

func saveWorkDef() Def {
	d := rankedDef(SaveWork, "Save work as it goes", "save_work in the server's .mergepace.yml", "on or off",
		"off, then on: repositories can only turn it off", config.SaveWorkChoices, config.CleanSaveWork)
	// A value of another type is refused, not dropped for a looser one from
	// above: the reader then keeps it off.
	d.refuse = true
	return d
}

// saveWorkLines adds the lines of a change of SaveWork, each side as
// Mergepace reads it (not set is off).
func saveWorkLines(c *change, d Def, b, a Resolved) {
	read := func(r Resolved) string {
		v, _ := r.Value.(string)
		return config.CleanSaveWork(v)
	}
	switchLines(c, d, read(b), read(a), config.SaveWorkLooser)
}

// SaveWorkOn reports whether a repository's work is saved as it goes, eff
// its settings in force and cfg its config (the server file's save_work,
// when no level sets it). Not set, and a value Mergepace can't read, is off.
func SaveWorkOn(eff Effective, cfg config.Config) bool {
	if r := eff.Get(SaveWork); r.Set {
		v, _ := r.Value.(string)
		cfg.SaveWork = config.CleanSaveWork(v)
	}
	return cfg.SaveWorkIn()
}
