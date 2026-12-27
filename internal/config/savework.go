package config

import (
	"fmt"
	"strings"
)

// save_work (docs/design/resume/README.md, section 1; #1471): whether
// Mergepace names a saved branch for each claim, which a small script then
// saves the run's edits to as it goes (internal/savework). It writes to the
// repository, so it is off until an admin turns it on, and a value Mergepace
// can't read is off (fail closed).
const (
	SaveWorkOff = "off"
	SaveWorkOn  = "on"
)

// SaveWorkChoices are save_work's values, strictest first: off writes
// nothing.
var SaveWorkChoices = []string{SaveWorkOff, SaveWorkOn}

// CleanSaveWork reads v as one of SaveWorkChoices, ignoring case and spaces:
// off for anything else, left out included.
func CleanSaveWork(v string) string { return cleanChoice(SaveWorkChoices, v) }

// SaveWorkIn reports whether save_work is on in c.
func (c Config) SaveWorkIn() bool { return CleanSaveWork(c.SaveWork) == SaveWorkOn }

// SaveWorkError says what is wrong with v as save_work, or nil: on, off, or
// left out.
func SaveWorkError(v string) error {
	if strings.TrimSpace(v) == "" || knownChoice(SaveWorkChoices, v) {
		return nil
	}
	return fmt.Errorf("save_work must be on or off, not %q. Leave it out for off", v)
}

// SaveWorkLooser says what gets looser when save_work goes from was to now:
// one "Looser:" line when it is turned on, nil otherwise. Both are read as
// CleanSaveWork reads them.
func SaveWorkLooser(was, now string) []string {
	if CleanSaveWork(was) == SaveWorkOff && CleanSaveWork(now) == SaveWorkOn {
		return []string{"Looser: agents' unfinished edits are pushed to branches of their own in this repository, under mergepace/saved/. On a public repository anyone can read them."}
	}
	return nil
}
