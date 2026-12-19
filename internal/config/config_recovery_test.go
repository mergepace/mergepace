package config

import (
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/recovery"
)

const (
	tell, fix, off         = string(recovery.ModeTell), string(recovery.ModeFix), string(recovery.ModeOff)
	rules, model, hosted   = string(recovery.HelperRules), string(recovery.HelperModel), string(recovery.HelperHosted)
	defActions, maxActions = recovery.DefaultActionsADay, recovery.MaxActionsADay
)

// #153: recovery's settings read with safe fallbacks: an unreadable mode
// is tell (never fix), an unreadable helper is rules, a model or agent
// helper with no connection is rules, numbers default and stay in range.
func TestRecoverySettingsInForce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		r                    Recovery
		mode, helper, conn   string
		after, actions, chks int
	}{
		{Recovery{}, tell, rules, "", DefaultRecoveryAfter, defActions, DefaultRecoveryChecksAMonth},
		{Recovery{Mode: " FIX ", Helper: "model", Connection: "c-1", AfterMinutes: 5, ActionsADay: 99, ChecksAMonth: 7}, fix, model, "c-1", MinRecoveryAfter, maxActions, 7},
		{Recovery{Mode: "yes", Helper: "magic"}, tell, rules, "", DefaultRecoveryAfter, defActions, DefaultRecoveryChecksAMonth},
		{Recovery{Mode: "off", Helper: "agent"}, off, rules, "", DefaultRecoveryAfter, defActions, DefaultRecoveryChecksAMonth},
		{Recovery{Helper: "hosted", Connection: "ignored", AfterMinutes: 2000}, tell, hosted, "", MaxRecoveryAfter, defActions, DefaultRecoveryChecksAMonth},
	} {
		c := Config{Recovery: tc.r}
		h, conn := c.RecoveryHelper()
		if c.RecoveryMode() != tc.mode || h != tc.helper || conn != tc.conn || c.RecoveryAfterMinutes() != tc.after ||
			c.RecoveryActionsADay() != tc.actions || c.RecoveryChecksAMonth() != tc.chks {
			t.Errorf("%+v: mode %s helper %s/%s after %d actions %d checks %d", tc.r, c.RecoveryMode(), h, conn,
				c.RecoveryAfterMinutes(), c.RecoveryActionsADay(), c.RecoveryChecksAMonth())
		}
	}
}

func TestRecoveryErrors(t *testing.T) {
	t.Parallel()
	for _, r := range []Recovery{{}, {Mode: "fix", Helper: "model", Connection: "c-1a.b_2", AfterMinutes: 10, ActionsADay: 50, ChecksAMonth: 1}} {
		if err := RecoveryError(r); err != nil {
			t.Errorf("%+v: %v", r, err)
		}
	}
	for want, r := range map[string]Recovery{
		"recovery.mode":           {Mode: "always"},
		"recovery.helper":         {Helper: "gpt"},
		"recovery.connection":     {Connection: "a b"},
		"recovery.after_minutes":  {AfterMinutes: 9},
		"recovery.actions_a_day":  {ActionsADay: 51},
		"recovery.checks_a_month": {ChecksAMonth: -1},
	} {
		if err := RecoveryError(r); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", want, err)
		}
	}
	// The file is refused with the same words.
	c := Default()
	c.Recovery.Mode = "always"
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "recovery.mode") {
		t.Fatalf("Validate: %v", err)
	}
}

func TestRecoveryLooserOnlyOnFix(t *testing.T) {
	t.Parallel()
	with := func(m string) Config { return Config{Recovery: Recovery{Mode: m}} }
	if l := RecoveryLooser(with("tell"), with("fix")); len(l) != 1 || !strings.HasPrefix(l[0], "Looser:") {
		t.Fatalf("tell → fix: %v", l)
	}
	for _, p := range [][2]string{{"fix", "fix"}, {"fix", "tell"}, {"tell", "off"}, {"off", "tell"}, {"", "garbage"}} {
		if l := RecoveryLooser(with(p[0]), with(p[1])); l != nil {
			t.Errorf("%s → %s: %v", p[0], p[1], l)
		}
	}
}
