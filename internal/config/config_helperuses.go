package config

import (
	"fmt"
	"strings"

	"github.com/mergepace/mergepace/internal/helperuse"
	"github.com/mergepace/mergepace/internal/recovery"
)

// The helper's other uses (docs/design/recovery/README.md, "Other uses of
// the helper"; #274): one switch per use under Rules › Advanced › "What
// the helper may do", as helper_uses.token_report, helper_uses.task_files,
// helper_uses.approver_summary and helper_uses.prompt_suggestions, and
// helper_uses.errors for errors from a team's own app
// (docs/design/errors/README.md, "What the helper does").
//
// Each is on or off, or left out: then it follows the helper, on where a
// helper is set (recovery.helper hosted, model or agent) and off with
// rules only. Rules only does none of them, even a use set to on: with no
// helper there is nothing to ask. A value Mergepace can't read counts as
// off (fail closed), and a saved value never changes on its own: a use
// set to off stays off when the helper changes.
type HelperUses struct {
	TokenReport       string `yaml:"token_report"`
	TaskFiles         string `yaml:"task_files"`
	ApproverSummary   string `yaml:"approver_summary"`
	PromptSuggestions string `yaml:"prompt_suggestions"`
	Errors            string `yaml:"errors"`
}

// The values of a helper_uses switch, off first: the one a value
// Mergepace can't read counts as.
const (
	HelperUseOff = "off"
	HelperUseOn  = "on"
)

// HelperUseLevels lists a helper_uses switch's values, off first.
var HelperUseLevels = []string{HelperUseOff, HelperUseOn}

// value is u's switch as saved ("" when left out, or for a use h has no
// switch for).
func (h HelperUses) value(u helperuse.Use) string {
	switch u {
	case helperuse.TokenReport:
		return h.TokenReport
	case helperuse.TaskFiles:
		return h.TaskFiles
	case helperuse.ApproverSummary:
		return h.ApproverSummary
	case helperuse.PromptSuggestions:
		return h.PromptSuggestions
	case helperuse.Errors:
		return h.Errors
	}
	return ""
}

// HelperUse reports whether the helper may do u for c: never with rules
// only or for a use Mergepace doesn't know; otherwise on when the switch
// is on or left out, off when it is off or can't be read.
func (c Config) HelperUse(u helperuse.Use) bool {
	if !helperuse.Known(u) {
		return false
	}
	if helper, _ := c.RecoveryHelper(); helper == string(recovery.HelperRules) {
		return false
	}
	v := c.HelperUses.value(u)
	if strings.TrimSpace(v) == "" {
		return true
	}
	return cleanChoice(HelperUseLevels, v) == HelperUseOn
}

// HelperUsesInForce lists the uses the helper may do for c, in
// helperuse.Uses order.
func (c Config) HelperUsesInForce() []helperuse.Use {
	var on []helperuse.Use
	for _, u := range helperuse.Uses {
		if c.HelperUse(u) {
			on = append(on, u)
		}
	}
	return on
}

// HelperUsesError says what is wrong with h, or nil: each switch is on,
// off or left out.
func HelperUsesError(h HelperUses) error {
	for _, u := range helperuse.Uses {
		if v := h.value(u); v != "" && !knownChoice(HelperUseLevels, v) {
			return fmt.Errorf("helper_uses.%s must be on or off, not %q. Leave it out to follow the helper: on where one is set", u, v)
		}
	}
	return nil
}
