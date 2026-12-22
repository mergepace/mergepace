package web

import (
	"net/http"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/recovery/askwho"
)

// The organization's and a project's Rules show "When work gets stuck"
// with its question and the advanced rows under it (#141).
func TestRulesWhenWorkGetsStuck(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"/w/acme/rules", projectPage + "/rules"} {
		o, _ := newProjectPageSite(t)
		_, page := o.get(path)
		wantIn(t, path, page, "When work gets stuck", `id="row-recovery-mode"`, "Tell me", `id="row-recovery-helper"`, "Who works it out", "Rules only",
			`id="row-recovery-after_minutes"`, "Recover after", "30 minutes", "Most actions a day", "10 a day", "Most checks a month", "300 a month")
		_, page = o.get(path + "?change=recovery.mode")
		wantIn(t, path, page, "Tell me", "Fix what's safe, then tell me", "Off")
	}
}

// Choosing Fix shows the design's "Looser:" question first and saves only
// when "Use it" sends it back; Off is stricter and saves at once; a word
// that isn't a choice saves nothing.
func TestRulesRecoveryModeLooser(t *testing.T) {
	t.Parallel()
	o, _ := newProjectPageSite(t)
	path := "/w/acme/rules"
	code, page := o.post(path, form("setting", "recovery.mode", "act", "set", "value", "fix", "v", "0"))
	if code != http.StatusOK || len(o.fl.savesMade()) != 0 {
		t.Fatalf("fix: %d, %d saves; want a question and no save\n%s", code, len(o.fl.savesMade()), page)
	}
	wantIn(t, "fix", page, recoveryLooserText, ">Use it<")
	key := confirmOf(t, page)
	code, page = o.post(path, form("setting", "recovery.mode", "act", "set", "value", "fix", "v", "0", "confirm", key))
	saves := o.fl.savesMade()
	if code != http.StatusOK || len(saves) != 1 || saves[0].changes[0].Setting != levels.RecoveryMode || saves[0].changes[0].Value != "fix" {
		t.Fatalf("use it: %d, %+v\n%s", code, saves, page)
	}
	wantIn(t, "saved", page, "Saved:", "Fix what's safe, then tell me")

	o2, _ := newProjectPageSite(t)
	if code, page := o2.post(path, form("setting", "recovery.mode", "act", "set", "value", "off", "v", "0")); code != http.StatusOK || len(o2.fl.savesMade()) != 1 || strings.Contains(page, "Looser:") {
		t.Errorf("off: %d, %d saves\n%s", code, len(o2.fl.savesMade()), page)
	}
	o3, _ := newProjectPageSite(t)
	if code, _ := o3.post(path, form("setting", "recovery.mode", "act", "set", "value", "sometimes", "v", "0")); code != http.StatusUnprocessableEntity || len(o3.fl.savesMade()) != 0 {
		t.Errorf("a word that isn't a choice: %d", code)
	}
}

// The advanced numbers are saved inside their range and refused outside it.
func TestRulesRecoveryNumbers(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		setting, good, bad string
		want               int
		text               string
	}{
		{"recovery.after_minutes", "45", "5", 45, "from 10 to 1440"},
		{"recovery.actions_a_day", "5", "99", 5, "from 1 to 50"},
		{"recovery.checks_a_month", "100", "0", 100, "from 1 to 100000"},
	} {
		o, _ := newProjectPageSite(t)
		// Stricter or not, a value saves at once or asks first: send the
		// confirmation back when it asks.
		code, page := o.post("/w/acme/rules", form("setting", c.setting, "act", "set", "value", c.good, "v", "0"))
		if len(o.fl.savesMade()) == 0 && strings.Contains(page, "Looser:") {
			code, page = o.post("/w/acme/rules", form("setting", c.setting, "act", "set", "value", c.good, "v", "0", "confirm", confirmOf(t, page)))
		}
		saves := o.fl.savesMade()
		if code != http.StatusOK || len(saves) != 1 || saves[0].changes[0].Value != c.want {
			t.Errorf("%s = %s: %d, %+v\n%s", c.setting, c.good, code, saves, page)
		}
		o2, _ := newProjectPageSite(t)
		code, page = o2.post("/w/acme/rules", form("setting", c.setting, "act", "set", "value", c.bad, "v", "0"))
		if code != http.StatusUnprocessableEntity || len(o2.fl.savesMade()) != 0 || !strings.Contains(page, c.text) {
			t.Errorf("%s = %s: %d, %d saves\n%s", c.setting, c.bad, code, len(o2.fl.savesMade()), page)
		}
	}
}

// Who works it out offers rules only when no model is set up, and refuses a
// helper that isn't among its choices (a model key that isn't the
// organization's).
func TestRulesRecoveryHelper(t *testing.T) {
	t.Parallel()
	o, _ := newProjectPageSite(t)
	_, page := o.get("/w/acme/rules?change=recovery.helper")
	wantIn(t, "helper", page, "Rules only", "Add a model key", `href="/w/acme/model-key"`)
	wantNotIn(t, "helper", page, "The hosted model")
	code, _ := o.post("/w/acme/rules", form("setting", "recovery.helper", "act", "set", "value", "model:someone-elses", "v", "0"))
	if code != http.StatusUnprocessableEntity || len(o.fl.savesMade()) != 0 {
		t.Errorf("a key that isn't here: %d, %d saves", code, len(o.fl.savesMade()))
	}
	code, _ = o.post("/w/acme/rules", form("setting", "recovery.helper", "act", "set", "value", "hosted", "v", "0"))
	if code != http.StatusUnprocessableEntity || len(o.fl.savesMade()) != 0 {
		t.Errorf("the hosted model on a server with none: %d, %d saves", code, len(o.fl.savesMade()))
	}
}

// The hosted model is offered only where the server has one and the plan
// has checks; its number is shown, and choosing it saves.
func TestRulesRecoveryHostedChoice(t *testing.T) {
	t.Parallel()
	o, _ := newProjectPageSite(t)
	o.app.Recovery.Hosted = &askwho.ServerModel{PerMonth: 50}
	_, page := o.get("/w/acme/rules?change=recovery.helper")
	wantIn(t, "offered", page, "The hosted model", "Up to 50 checks a month on your plan.")
	if code, page := o.post("/w/acme/rules", form("setting", "recovery.helper", "act", "set", "value", "hosted", "v", "0")); code != http.StatusOK || len(o.fl.savesMade()) != 1 {
		t.Errorf("choose it: %d, %d saves\n%s", code, len(o.fl.savesMade()), page)
	}
	o2, _ := newProjectPageSite(t)
	o2.app.Recovery.Hosted = &askwho.ServerModel{PerMonth: 0}
	_, page = o2.get("/w/acme/rules?change=recovery.helper")
	wantNotIn(t, "no checks", page, "The hosted model")
}
