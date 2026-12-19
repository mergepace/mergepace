package config

import (
	"fmt"
	"slices"
	"strings"

	"github.com/mergepace/mergepace/internal/integration"
)

// Recovery's settings (docs/design/recovery/README.md, "Modes", "Who works
// it out", "Cost"; #153): recovery.mode, recovery.helper and
// recovery.connection, recovery.after_minutes, recovery.actions_a_day and
// recovery.checks_a_month.
type Recovery struct {
	// Mode is RecoveryOff, RecoveryTell (the default) or RecoveryFix. A
	// value Mergepace can't read counts as RecoveryTell, never as fix
	// (RecoveryMode).
	Mode string `yaml:"mode"`
	// Helper is who works out the cause: RecoveryRules (the default),
	// RecoveryHosted, RecoveryModel or RecoveryAgent; Connection names the
	// model or agent connection those two use. A value Mergepace can't
	// read counts as RecoveryRules (RecoveryHelper).
	Helper     string `yaml:"helper"`
	Connection string `yaml:"connection"`
	// AfterMinutes is "Recover after", in minutes (0: the default).
	AfterMinutes int `yaml:"after_minutes"`
	// ActionsADay is the most actions a day per repository (0: the
	// default); fewer is stricter.
	ActionsADay int `yaml:"actions_a_day"`
	// ChecksAMonth is the most checks a month per model connection (0:
	// the default); fewer is stricter.
	ChecksAMonth int `yaml:"checks_a_month"`
}

// The recovery.mode values, strictest first: off does nothing, tell only
// tells, fix acts.
const (
	RecoveryOff  = "off"
	RecoveryTell = "tell"
	RecoveryFix  = "fix"
)

// RecoveryModes lists recovery.mode's values, strictest first.
var RecoveryModes = []string{RecoveryOff, RecoveryTell, RecoveryFix}

// The recovery.helper values.
const (
	RecoveryRules  = "rules"
	RecoveryHosted = "hosted"
	RecoveryModel  = "model"
	RecoveryAgent  = "agent"
)

// RecoveryHelpers lists recovery.helper's values; rules first, the one a
// value Mergepace can't read counts as.
var RecoveryHelpers = []string{RecoveryRules, RecoveryHosted, RecoveryModel, RecoveryAgent}

// Recovery's limits.
const (
	DefaultRecoveryAfter        = 30
	MinRecoveryAfter            = 10
	MaxRecoveryAfter            = 24 * 60
	DefaultRecoveryActionsADay  = 10
	MaxRecoveryActionsADay      = 50
	DefaultRecoveryChecksAMonth = 300
	MaxRecoveryChecksAMonth     = 100000
)

// CleanRecoveryMode is v as one of RecoveryModes, ignoring case and spaces:
// RecoveryTell for anything else, so a value Mergepace can't read never
// turns acting on (fail closed) and never turns telling off.
func CleanRecoveryMode(v string) string {
	if v = strings.ToLower(strings.TrimSpace(v)); slices.Contains(RecoveryModes, v) {
		return v
	}
	return RecoveryTell
}

// KnownRecoveryMode reports whether v is one of RecoveryModes.
func KnownRecoveryMode(v string) bool { return knownChoice(RecoveryModes, v) }

// CleanRecoveryHelper is v as one of RecoveryHelpers: RecoveryRules for
// anything else.
func CleanRecoveryHelper(v string) string { return cleanChoice(RecoveryHelpers, v) }

// KnownRecoveryHelper reports whether v is one of RecoveryHelpers.
func KnownRecoveryHelper(v string) bool { return knownChoice(RecoveryHelpers, v) }

// RecoveryMode is recovery.mode in force: c.Recovery.Mode, or RecoveryTell
// when it can't be read.
func (c Config) RecoveryMode() string { return CleanRecoveryMode(c.Recovery.Mode) }

// RecoveryHelper is recovery.helper in force and the connection it uses
// ("" for rules and hosted). A model or agent helper with no connection
// named counts as rules: there is nothing to ask.
func (c Config) RecoveryHelper() (helper, connection string) {
	h := CleanRecoveryHelper(c.Recovery.Helper)
	conn := strings.TrimSpace(c.Recovery.Connection)
	switch h {
	case RecoveryModel, RecoveryAgent:
		if conn == "" {
			return RecoveryRules, ""
		}
		return h, conn
	}
	return h, ""
}

// RecoveryAfterMinutes is "Recover after" in force: the default for 0,
// and kept in range.
func (c Config) RecoveryAfterMinutes() int {
	return clampOr(c.Recovery.AfterMinutes, DefaultRecoveryAfter, MinRecoveryAfter, MaxRecoveryAfter)
}

// RecoveryActionsADay is the most actions a day in force.
func (c Config) RecoveryActionsADay() int {
	return clampOr(c.Recovery.ActionsADay, DefaultRecoveryActionsADay, 1, MaxRecoveryActionsADay)
}

// RecoveryChecksAMonth is the most checks a month per model connection.
func (c Config) RecoveryChecksAMonth() int {
	return clampOr(c.Recovery.ChecksAMonth, DefaultRecoveryChecksAMonth, 1, MaxRecoveryChecksAMonth)
}

func clampOr(n, def, lo, hi int) int {
	if n == 0 {
		return def
	}
	return min(max(n, lo), hi)
}

// RecoveryError says what is wrong with r, or nil.
func RecoveryError(r Recovery) error {
	switch {
	case r.Mode != "" && !KnownRecoveryMode(r.Mode):
		return fmt.Errorf("recovery.mode must be one of %s, not %q. Leave it out for %s", strings.Join(RecoveryModes, ", "), r.Mode, RecoveryTell)
	case r.Helper != "" && !KnownRecoveryHelper(r.Helper):
		return fmt.Errorf("recovery.helper must be one of %s, not %q. Leave it out for %s", strings.Join(RecoveryHelpers, ", "), r.Helper, RecoveryRules)
	case r.Connection != "" && !integration.ValidName(strings.ToLower(r.Connection)) && !connectionID(r.Connection):
		return fmt.Errorf("recovery.connection must be a connection's ID, not %q", r.Connection)
	case r.AfterMinutes != 0 && (r.AfterMinutes < MinRecoveryAfter || r.AfterMinutes > MaxRecoveryAfter):
		return fmt.Errorf("recovery.after_minutes must be from %d to %d (the default is %d)", MinRecoveryAfter, MaxRecoveryAfter, DefaultRecoveryAfter)
	case r.ActionsADay != 0 && (r.ActionsADay < 1 || r.ActionsADay > MaxRecoveryActionsADay):
		return fmt.Errorf("recovery.actions_a_day must be from 1 to %d (the default is %d)", MaxRecoveryActionsADay, DefaultRecoveryActionsADay)
	case r.ChecksAMonth != 0 && (r.ChecksAMonth < 1 || r.ChecksAMonth > MaxRecoveryChecksAMonth):
		return fmt.Errorf("recovery.checks_a_month must be from 1 to %d (the default is %d)", MaxRecoveryChecksAMonth, DefaultRecoveryChecksAMonth)
	}
	return nil
}

// connectionID reports whether s looks like a connection's ID: letters,
// digits and - _ . only, at most 80 characters.
func connectionID(s string) bool {
	if s == "" || len(s) > 80 {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.') {
			return false
		}
	}
	return true
}

// RecoveryLooser says what gets looser when recovery's settings go from
// was to now: only turning on Fix (the design's "Looser:" line). Nil when
// nothing gets looser.
func RecoveryLooser(was, now Config) []string {
	if was.RecoveryMode() != RecoveryFix && now.RecoveryMode() == RecoveryFix {
		return []string{"Looser: Mergepace may hand out tasks again, pause a connection, update a branch, run checks again, end a dead claim and start one extra fixer without asking you."}
	}
	return nil
}
