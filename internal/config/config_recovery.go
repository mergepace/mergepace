package config

import (
	"fmt"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/recovery"
)

// Recovery's settings (docs/design/recovery/README.md, "Modes", "Who works
// it out", "Cost"; #153): recovery.mode, recovery.helper and
// recovery.connection, recovery.after_minutes, recovery.actions_a_day and
// recovery.checks_a_month.
type Recovery struct {
	// Mode is off, tell (the default) or fix (recovery.Mode). A value
	// Mergepace can't read counts as tell, never as fix (RecoveryMode).
	Mode string `yaml:"mode"`
	// Helper is who works out the cause (recovery.Helper): rules (the
	// default), hosted, model or agent; Connection names the model or
	// agent connection those two use. A value Mergepace can't read counts
	// as rules (RecoveryHelper).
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

// The values, defaults, limits and clamps come from internal/recovery,
// the runner's own package, so Settings checks against the same numbers
// the runner clamps with. Only what recovery lacks is kept here: the
// per-connection checks-a-month cap and the connection ID check.

// RecoveryModes lists recovery.mode's values, strictest first: off does
// nothing, tell only tells, fix acts.
var RecoveryModes = []string{string(recovery.ModeOff), string(recovery.ModeTell), string(recovery.ModeFix)}

// RecoveryHelpers lists recovery.helper's values; rules first, the one a
// value Mergepace can't read counts as.
var RecoveryHelpers = []string{string(recovery.HelperRules), string(recovery.HelperHosted), string(recovery.HelperModel), string(recovery.HelperAgent)}

// Recovery after's default and range in minutes, as recovery's durations.
var (
	DefaultRecoveryAfter = int(recovery.DefaultRecoverAfter / time.Minute)
	MinRecoveryAfter     = int(recovery.MinRecoverAfter / time.Minute)
	MaxRecoveryAfter     = int(recovery.MaxRecoverAfter / time.Minute)
)

// Most checks a month per model connection (design, "Cost": "most checks
// a month (default 300)"). The design sets no maximum: 100,000 is
// Mergepace's own bound, so a typo of extra digits is refused rather than
// taken as no limit.
const (
	DefaultRecoveryChecksAMonth = 300
	MaxRecoveryChecksAMonth     = 100000
)

// CleanRecoveryMode is v as one of RecoveryModes, ignoring case and spaces
// (recovery.ParseMode): tell for anything else, so a value Mergepace can't
// read never turns acting on (fail closed) and never turns telling off.
func CleanRecoveryMode(v string) string {
	return string(recovery.ParseMode(strings.ToLower(strings.TrimSpace(v))))
}

// KnownRecoveryMode reports whether v is one of RecoveryModes.
func KnownRecoveryMode(v string) bool { return knownChoice(RecoveryModes, v) }

// CleanRecoveryHelper is v as one of RecoveryHelpers: rules for anything
// else.
func CleanRecoveryHelper(v string) string { return cleanChoice(RecoveryHelpers, v) }

// KnownRecoveryHelper reports whether v is one of RecoveryHelpers.
func KnownRecoveryHelper(v string) bool { return knownChoice(RecoveryHelpers, v) }

// RecoveryMode is recovery.mode in force: c.Recovery.Mode, or tell when it
// can't be read.
func (c Config) RecoveryMode() string { return CleanRecoveryMode(c.Recovery.Mode) }

// RecoveryHelper is recovery.helper in force and the connection it uses
// ("" for rules and hosted). A model or agent helper with no connection
// named counts as rules: there is nothing to ask.
func (c Config) RecoveryHelper() (helper, connection string) {
	h := recovery.Helper(CleanRecoveryHelper(c.Recovery.Helper))
	conn := strings.TrimSpace(c.Recovery.Connection)
	switch h {
	case recovery.HelperModel, recovery.HelperAgent:
		if conn == "" {
			return string(recovery.HelperRules), ""
		}
		return string(h), conn
	}
	return string(h), ""
}

// RecoveryAfterMinutes is "Recover after" in force
// (recovery.ClampRecoverAfter): the default for 0, and kept in range.
func (c Config) RecoveryAfterMinutes() int {
	return int(recovery.ClampRecoverAfter(time.Duration(c.Recovery.AfterMinutes)*time.Minute) / time.Minute)
}

// RecoveryActionsADay is the most actions a day in force
// (recovery.ClampActionsADay).
func (c Config) RecoveryActionsADay() int { return recovery.ClampActionsADay(c.Recovery.ActionsADay) }

// RecoveryChecksAMonth is the most checks a month per model connection.
func (c Config) RecoveryChecksAMonth() int {
	if c.Recovery.ChecksAMonth == 0 {
		return DefaultRecoveryChecksAMonth
	}
	return min(max(c.Recovery.ChecksAMonth, 1), MaxRecoveryChecksAMonth)
}

// RecoveryError says what is wrong with r, or nil.
func RecoveryError(r Recovery) error {
	switch {
	case r.Mode != "" && !KnownRecoveryMode(r.Mode):
		return fmt.Errorf("recovery.mode must be one of %s, not %q. Leave it out for %s", strings.Join(RecoveryModes, ", "), r.Mode, recovery.ModeTell)
	case r.Helper != "" && !KnownRecoveryHelper(r.Helper):
		return fmt.Errorf("recovery.helper must be one of %s, not %q. Leave it out for %s", strings.Join(RecoveryHelpers, ", "), r.Helper, recovery.HelperRules)
	case r.Connection != "" && !integration.ValidName(strings.ToLower(r.Connection)) && !connectionID(r.Connection):
		return fmt.Errorf("recovery.connection must be a connection's ID, not %q", r.Connection)
	case r.AfterMinutes != 0 && (r.AfterMinutes < MinRecoveryAfter || r.AfterMinutes > MaxRecoveryAfter):
		return fmt.Errorf("recovery.after_minutes must be from %d to %d (the default is %d)", MinRecoveryAfter, MaxRecoveryAfter, DefaultRecoveryAfter)
	case r.ActionsADay != 0 && (r.ActionsADay < recovery.MinActionsADay || r.ActionsADay > recovery.MaxActionsADay):
		return fmt.Errorf("recovery.actions_a_day must be from %d to %d (the default is %d)", recovery.MinActionsADay, recovery.MaxActionsADay, recovery.DefaultActionsADay)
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
	fix := string(recovery.ModeFix)
	if was.RecoveryMode() != fix && now.RecoveryMode() == fix {
		return []string{"Looser: Mergepace may hand out tasks again, pause a connection, update a branch, run checks again, end a dead claim and start one extra fixer without asking you."}
	}
	return nil
}
