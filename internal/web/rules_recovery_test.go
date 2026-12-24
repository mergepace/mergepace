package web

import (
	"context"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/apperrors"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/recovery/askwho"
	"github.com/mergepace/mergepace/internal/store"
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

// errorsSeen is a task webhook store that only knows the saved counts the
// question's estimate reads.
type errorsSeen struct {
	TaskHookStore
	seen []apperrors.Seen
}

func (e errorsSeen) AppErrorsSeen(context.Context, string, time.Time) ([]apperrors.Seen, error) {
	return e.seen, nil
}

// errorsEnv is a site where acme is offered the choice, with an admin
// signed in.
func errorsEnv(t *testing.T, offered bool) ciEnv {
	t.Helper()
	site, app := connectorApp(t, "admin")
	if offered {
		app.Config.AppErrors.Orgs = []string{"acme"}
	}
	fl := &fakeLevels{version: 1}
	app.levelsRepoOf = func(context.Context, string, repoIDRead) (store.Repository, error) {
		return store.Repository{Host: "github.com", OwnerID: "5", RepoID: "9", OwnerLogin: "acme", Name: "acme/app"}, nil
	}
	app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return fl })
	browser, _ := signIn(t, site, "good")
	return ciEnv{t: t, site: site.URL, browser: browser, fl: fl, app: app}
}

// #574: where the server doesn't offer the choice there is no question;
// where it does, the page leaves a frame that loads it, with Nothing
// first, the estimate from saved counts, and where tasks go folded.
func TestErrorsQuestionShows(t *testing.T) {
	t.Parallel()
	e := errorsEnv(t, false)
	if code, body := getHX(t, e.browser, e.site+"/r/acme/app/rules/errors"); code != http.StatusOK || strings.TrimSpace(body) != "" {
		t.Fatalf("not offered: %d %q", code, body)
	}
	e = errorsEnv(t, true)
	now := e.app.now()
	day := now.UTC().Format(time.DateOnly)
	e.app.TaskHooks = errorsSeen{seen: []apperrors.Seen{{Fatal: true, Days: map[string]int64{day: 1}}, {Days: map[string]int64{day: 5}}, {Days: map[string]int64{day: 1}}}}
	_, page := get(t, e.browser, e.site+"/r/acme/app/rules")
	wantIn(t, "Rules", page, `hx-get="/r/acme/app/rules/errors"`)
	code, body := getHX(t, e.browser, e.site+"/r/acme/app/rules/errors")
	if code != http.StatusOK {
		t.Fatalf("question: %d\n%s", code, body)
	}
	wantIn(t, "question", body, "What should happen with errors from your app?", "Nothing", "Make tasks, I start them", "Make tasks and let agents fix them",
		"would have made 2 tasks", "Where tasks go", "own list")
	if strings.Index(body, "Nothing") > strings.Index(body, "Make tasks, I start them") || !strings.Contains(body, `value="off" checked`) {
		t.Fatalf("Nothing isn't first and chosen:\n%s", body)
	}
	if _, page := get(t, e.browser, e.site+"/r/acme/app/rules"); strings.Contains(page, "would have made") {
		t.Fatalf("the page itself holds the estimate: it must load behind the page")
	}
}

// #574: ask saves at once (it is stricter than fix and only makes tasks a
// person starts); fix asks "Looser:" first and saves only when Use it
// sends the lines back; the Saved line has Undo; a stale version and a
// value that isn't a choice save nothing.
func TestErrorsQuestionSaves(t *testing.T) {
	t.Parallel()
	e := errorsEnv(t, true)
	post := func(v url.Values) string {
		t.Helper()
		e.app.LevelsChanged()
		code, _, body := postHX(t, e.browser, e.site, "/r/acme/app/"+errorsQuestionPost, v)
		if code != http.StatusOK {
			t.Fatalf("post %v: %d\n%s", v, code, body)
		}
		return body
	}
	saved := func() (any, bool) {
		e.fl.mu.Lock()
		defer e.fl.mu.Unlock()
		if e.fl.repo == nil {
			return nil, false
		}
		en, ok := e.fl.repo.Level.Settings[levels.AppErrorsAct]
		return en.Value, ok && en.IsSet()
	}
	_, form := e.app.now(), getHXBody(t, e)
	v := regexp.MustCompile(`name="v" value="(\d+)"`).FindStringSubmatch(form)
	if v == nil {
		t.Fatalf("no version:\n%s", form)
	}
	body := post(url.Values{"setting": {"app_errors.act"}, "value": {"bogus"}, "v": {v[1]}})
	if _, ok := saved(); ok || !strings.Contains(body, "pick one of the choices") {
		t.Fatalf("a value that isn't a choice: %v\n%s", ok, body)
	}
	body = post(url.Values{"setting": {"app_errors.act"}, "value": {"fix"}, "v": {v[1]}})
	if _, ok := saved(); ok || !strings.Contains(body, "Looser:") || !strings.Contains(body, errorsLooserText) || !strings.Contains(body, "Use it") {
		t.Fatalf("fix asks first: saved %v\n%s", ok, body)
	}
	key := regexp.MustCompile(`name="confirm" value="([^"]+)"`).FindStringSubmatch(body)
	if key == nil {
		t.Fatalf("no key to confirm:\n%s", body)
	}
	if body = post(url.Values{"setting": {"app_errors.act"}, "value": {"fix"}, "v": {v[1]}, "confirm": {"wrong"}}); !strings.Contains(body, "Use it") {
		t.Fatalf("a wrong key must ask again:\n%s", body)
	}
	if _, ok := saved(); ok {
		t.Fatal("a wrong key saved")
	}
	body = post(url.Values{"setting": {"app_errors.act"}, "value": {"fix"}, "v": {v[1]}, "confirm": {key[1]}})
	if got, ok := saved(); !ok || got != "fix" || !strings.Contains(body, "Saved:") || !strings.Contains(body, "Undo") {
		t.Fatalf("Use it: %v %v\n%s", got, ok, body)
	}
	if body = post(url.Values{"setting": {"app_errors.act"}, "value": {"ask"}, "v": {v[1]}}); !strings.Contains(body, "this changed since you opened the page") {
		t.Fatalf("a stale version saved or wasn't said:\n%s", body)
	}
	v2 := regexp.MustCompile(`name="v" value="(\d+)"`).FindStringSubmatch(getHXBody(t, e))
	if body = post(url.Values{"setting": {"app_errors.act"}, "value": {"ask"}, "v": {v2[1]}}); !strings.Contains(body, "Saved:") {
		t.Fatalf("a stricter choice saves at once:\n%s", body)
	}
	if got, _ := saved(); got != "ask" {
		t.Fatalf("saved %v, want ask", got)
	}
	// #578: issues on the code host is a choice: it writes to the
	// repository, so it asks "Looser:" first and saves only once confirmed.
	form = getHXBody(t, e)
	if strings.Contains(form, "Not available yet") || !strings.Contains(form, `value="issues"`) {
		t.Fatalf("issues isn't offered:\n%s", form)
	}
	v3 := regexp.MustCompile(`name="v" value="(\d+)"`).FindAllStringSubmatch(form, -1)
	where := func() any {
		e.fl.mu.Lock()
		defer e.fl.mu.Unlock()
		return e.fl.repo.Level.Settings[levels.AppErrorsTasksIn].Value
	}
	in := url.Values{"setting": {"app_errors.tasks_in"}, "value": {"issues"}, "v": {v3[len(v3)-1][1]}}
	body = post(in)
	key = regexp.MustCompile(`name="confirm" value="([^"]+)"`).FindStringSubmatch(body)
	if key == nil || !strings.Contains(body, "Looser:") || where() == "issues" {
		t.Fatalf("issues must ask first: saved %v\n%s", where(), body)
	}
	in.Set("confirm", key[1])
	if body = post(in); !strings.Contains(body, "Saved:") || where() != "issues" {
		t.Fatalf("Use it: saved %v\n%s", where(), body)
	}
}

func getHXBody(t *testing.T, e ciEnv) string {
	t.Helper()
	e.app.LevelsChanged()
	_, body := getHX(t, e.browser, e.site+"/r/acme/app/rules/errors")
	return body
}

// #574: someone who can't change rules sees the question and the
// estimate, no form, and a post saves nothing.
func TestErrorsQuestionReadOnly(t *testing.T) {
	t.Parallel()
	site, app := connectorApp(t, "read")
	app.Config.AppErrors.Orgs = []string{"acme"}
	fl := &fakeLevels{version: 1}
	app.levelsRepoOf = func(context.Context, string, repoIDRead) (store.Repository, error) {
		return store.Repository{Host: "github.com", OwnerID: "5", RepoID: "9", OwnerLogin: "acme", Name: "acme/app"}, nil
	}
	app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return fl })
	browser, _ := signIn(t, site, "good")
	_, body := getHX(t, browser, site.URL+"/r/acme/app/rules/errors")
	if !strings.Contains(body, "What should happen") || strings.Contains(body, `hx-post=`) || !strings.Contains(body, "admins can change") {
		t.Fatalf("read-only view:\n%s", body)
	}
	code, _, body := postHX(t, browser, site.URL, "/r/acme/app/"+errorsQuestionPost, url.Values{"setting": {"app_errors.act"}, "value": {"ask"}, "v": {"0"}})
	if code != http.StatusOK || !strings.Contains(body, "Nothing was saved") {
		t.Fatalf("read-only post: %d\n%s", code, body)
	}
	fl.mu.Lock()
	defer fl.mu.Unlock()
	if fl.repo != nil && fl.repo.Level.Settings[levels.AppErrorsAct].IsSet() {
		t.Fatal("a read-only person saved")
	}
}
