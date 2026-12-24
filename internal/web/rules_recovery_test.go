package web

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/apperrors"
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

// fakeErrorDays is the saved days of errors, or an error.
type fakeErrorDays struct {
	kinds []apperrors.KindDays
	whole bool
	err   error
}

func (f fakeErrorDays) AppErrorKindDays(context.Context, string, []string, time.Time) ([]apperrors.KindDays, bool, error) {
	return f.kinds, f.whole, f.err
}

// #574: the question says how many tasks the last 7 days would have made,
// and says so when the errors can't be read, with no number.
func TestAppErrorsWould(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	crash := apperrors.KindDays{Fatal: true, Days: map[string]int64{"2026-12-23": 1}}
	for _, c := range []struct {
		name string
		db   any
		want string
		not  string
	}{
		{"none", fakeErrorDays{whole: true}, "would have made no tasks", ""},
		{"one", fakeErrorDays{kinds: []apperrors.KindDays{crash}, whole: true}, "up to 1 task.", ""},
		{"two", fakeErrorDays{kinds: []apperrors.KindDays{crash, crash}, whole: true}, "up to 2 tasks.", ""},
		{"an error", fakeErrorDays{err: errors.New("down")}, "can't read the saved errors", "up to"},
		{"not the whole", fakeErrorDays{kinds: []apperrors.KindDays{crash}}, "can't read the saved errors", "up to"},
		{"no database", nil, "can't read the saved errors", "up to"},
	} {
		got := appErrorsWould(context.Background(), c.db, "acme", nil, now)
		if !strings.Contains(got, c.want) || (c.not != "" && strings.Contains(got, c.not)) {
			t.Errorf("%s: %q", c.name, got)
		}
	}
}

// #574: where the server offers it, the Rules tab asks the question with
// Nothing first, and where tasks go is its own advanced row; where it
// isn't offered, neither shows and nothing is saved.
func TestRulesAppErrorsQuestion(t *testing.T) {
	t.Parallel()
	o, _ := newProjectPageSite(t)
	o.app.Config.AppErrors.Orgs = []string{"Acme"}
	_, page := o.get("/w/acme/rules")
	wantIn(t, "rules", page, "Errors from your app", `id="row-app_errors-act"`, "What should happen with errors from your app?", "Nothing",
		"can't read the saved errors", `id="row-app_errors-tasks_in"`, "Where tasks go", "own list")
	_, page = o.get("/w/acme/rules?change=app_errors.act")
	wantIn(t, "open", page, "Nothing", "Make tasks, I start them", "Make tasks and let agents fix them")
	if strings.Index(page, "Nothing<") > strings.Index(page, "Make tasks, I start them") {
		t.Errorf("Nothing isn't first:\n%s", page)
	}

	// Going to fix shows the looser question first.
	path := "/w/acme/rules"
	code, page := o.post(path, form("setting", "app_errors.act", "act", "set", "value", "fix", "v", "0"))
	if code != http.StatusOK || len(o.fl.savesMade()) != 0 {
		t.Fatalf("fix: %d, %d saves\n%s", code, len(o.fl.savesMade()), page)
	}
	wantIn(t, "fix", page, "Looser: agents may start work from your app", ">Use it<")
	key := confirmOf(t, page)
	code, _ = o.post(path, form("setting", "app_errors.act", "act", "set", "value", "fix", "v", "0", "confirm", key))
	if saves := o.fl.savesMade(); code != http.StatusOK || len(saves) != 1 || saves[0].changes[0].Setting != levels.AppErrorsAct || saves[0].changes[0].Value != "fix" {
		t.Fatalf("use it: %d, %+v", code, saves)
	}
	// A word that isn't a choice, and a choice of the other row, save nothing.
	o2, _ := newProjectPageSite(t)
	o2.app.Config.AppErrors.Orgs = []string{"Acme"}
	for _, f := range []map[string]string{
		{"setting": "app_errors.act", "value": "always"},
		{"setting": "app_errors.tasks_in", "value": "issues"},
	} {
		if code, _ := o2.post(path, form("setting", f["setting"], "act", "set", "value", f["value"], "v", "0")); code != http.StatusUnprocessableEntity || len(o2.fl.savesMade()) != 0 {
			t.Errorf("%v: %d, %d saves", f, code, len(o2.fl.savesMade()))
		}
	}
	// Not offered: no rows, and a post saves nothing.
	o3, _ := newProjectPageSite(t)
	_, page = o3.get(path)
	if strings.Contains(page, "errors from your app") || strings.Contains(page, "row-app_errors") {
		t.Errorf("not offered, but shown:\n%s", page)
	}
	if code, _ := o3.post(path, form("setting", "app_errors.act", "act", "set", "value", "off", "v", "0")); code == http.StatusOK || len(o3.fl.savesMade()) != 0 {
		t.Errorf("not offered: %d, %d saves", code, len(o3.fl.savesMade()))
	}
}
