package levels

import (
	"fmt"
	"slices"
	"strings"

	"github.com/mergepace/mergepace/internal/config"
)

// Recovery's settings (docs/design/recovery/README.md; #153), as level
// settings:
//   - RecoveryMode: off, then tell, then fix; off is the strictest, and a
//     value Mergepace can't read counts as tell, never fix (fail closed);
//   - RecoveryHelper: who works it out, as one value: "rules", "hosted",
//     or "model:<connection>" / "agent:<connection>". No stricter
//     direction: open or locked. A value Mergepace can't read counts as
//     rules;
//   - RecoveryAfter: "Recover after" in minutes. No stricter direction;
//   - RecoveryActions and RecoveryChecks: the most actions a day per
//     repository and checks a month per model connection; fewer is
//     stricter.
const (
	RecoveryMode    Setting = "recovery.mode"
	RecoveryHelper  Setting = "recovery.helper"
	RecoveryAfter   Setting = "recovery.after_minutes"
	RecoveryActions Setting = "recovery.actions_a_day"
	RecoveryChecks  Setting = "recovery.checks_a_month"
)

// HelperValue is recovery.helper's level value for helper and connection
// (config.Config.RecoveryHelper).
func HelperValue(helper, connection string) string {
	switch helper {
	case config.RecoveryModel, config.RecoveryAgent:
		return helper + ":" + connection
	}
	return helper
}

// SplitHelper reads a recovery.helper level value back into helper and
// connection, as config.Config.RecoveryHelper reads them: a model or agent
// helper with no connection counts as rules.
func SplitHelper(v string) (helper, connection string) {
	h, conn, _ := strings.Cut(strings.TrimSpace(v), ":")
	return config.Config{Recovery: config.Recovery{Helper: h, Connection: conn}}.RecoveryHelper()
}

func helperOK(v string) bool {
	h, conn, has := strings.Cut(strings.TrimSpace(v), ":")
	if !config.KnownRecoveryHelper(h) {
		return false
	}
	model := h == config.RecoveryModel || h == config.RecoveryAgent
	if !model {
		return !has
	}
	return config.RecoveryError(config.Recovery{Connection: conn}) == nil && conn != ""
}

// recoveryDefs are recovery's settings, added to defs after the others.
var recoveryDefs = []Def{
	{Setting: RecoveryMode, Name: "When work gets stuck", Today: "none: new",
		allowed:     "off, tell or fix",
		StricterWay: "off, then tell, then fix: lower levels can only move towards off", zero: "",
		ok: func(v any) bool { return slices.Contains(config.RecoveryModes, v.(string)) },
		// A value Mergepace can't read counts as tell (as
		// config.Config.RecoveryMode reads it), never as fix or not set.
		fix:     func(v any) any { return config.CleanRecoveryMode(v.(string)) },
		combine: func(floor, v any) any { return lowerRank(config.RecoveryModes, floor.(string), v.(string)) }},
	{Setting: RecoveryHelper, Name: "Who works it out", Today: "none: new", zero: "",
		allowed: "rules, hosted, or model or agent followed by \":\" and a connection's ID",
		ok:      func(v any) bool { return helperOK(v.(string)) },
		fix:     func(any) any { return config.RecoveryRules }},
	{Setting: RecoveryAfter, Name: "Recover after", Today: "none: new", zero: 0,
		allowed: fmt.Sprintf("a whole number of minutes from %d to %d", config.MinRecoveryAfter, config.MaxRecoveryAfter),
		ok:      func(v any) bool { n := v.(int); return n >= config.MinRecoveryAfter && n <= config.MaxRecoveryAfter },
		fix:     func(any) any { return config.DefaultRecoveryAfter }},
	{Setting: RecoveryActions, Name: "Most actions a day", Today: "none: new",
		allowed:     fmt.Sprintf("a whole number from 1 to %d", config.MaxRecoveryActionsADay),
		StricterWay: "fewer: lower levels can only lower it", zero: 0,
		ok:      func(v any) bool { n := v.(int); return n >= 1 && n <= config.MaxRecoveryActionsADay },
		fix:     func(any) any { return 1 },
		combine: func(floor, v any) any { return min(floor.(int), v.(int)) }, unsetFloor: config.DefaultRecoveryActionsADay},
	{Setting: RecoveryChecks, Name: "Most checks a month", Today: "none: new",
		allowed:     fmt.Sprintf("a whole number from 1 to %d", config.MaxRecoveryChecksAMonth),
		StricterWay: "fewer: lower levels can only lower it", zero: 0,
		ok:      func(v any) bool { n := v.(int); return n >= 1 && n <= config.MaxRecoveryChecksAMonth },
		fix:     func(any) any { return 1 },
		combine: func(floor, v any) any { return min(floor.(int), v.(int)) }, unsetFloor: config.DefaultRecoveryChecksAMonth},
}
