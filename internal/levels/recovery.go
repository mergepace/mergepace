package levels

import (
	"fmt"
	"strings"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/recovery"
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
	case string(recovery.HelperModel), string(recovery.HelperAgent):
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
	model := h == string(recovery.HelperModel) || h == string(recovery.HelperAgent)
	if !model {
		return !has
	}
	return config.RecoveryError(config.Recovery{Connection: conn}) == nil && conn != ""
}

// recoveryDefs are recovery's settings, added to defs after the others.
var recoveryDefs = []Def{
	// A value Mergepace can't read counts as tell (as
	// config.Config.RecoveryMode reads it), never as fix or not set.
	rankedDef(RecoveryMode, "Work gets stuck", "none: new", "off, tell or fix",
		"off, then tell, then fix: repositories can only move towards off", config.RecoveryModes, config.CleanRecoveryMode),
	{Setting: RecoveryHelper, Name: "AI helper", Today: "none: new", zero: "",
		allowed: "rules, hosted, or model or agent followed by \":\" and a connection's ID",
		ok:      func(v any) bool { return helperOK(v.(string)) },
		fix:     func(any) any { return string(recovery.HelperRules) }},
	{Setting: RecoveryAfter, Name: "Stuck means", Today: "none: new", zero: 0,
		allowed: fmt.Sprintf("a whole number of minutes from %d to %d", config.MinRecoveryAfter, config.MaxRecoveryAfter),
		ok:      func(v any) bool { n := v.(int); return n >= config.MinRecoveryAfter && n <= config.MaxRecoveryAfter },
		fix:     func(any) any { return config.DefaultRecoveryAfter }},
	fewerDef(RecoveryActions, "Most safe steps a day", recovery.MaxActionsADay, recovery.DefaultActionsADay),
	fewerDef(RecoveryChecks, "Times the AI helper may be asked", config.MaxRecoveryChecksAMonth, config.DefaultRecoveryChecksAMonth),
}
