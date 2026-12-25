package web

import (
	"context"
	"errors"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/apperrors"
	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/config"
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

// errorIssues knows the issues made from errors, and is told each merged fix.
type errorIssues struct {
	TaskHookStore
	made   []int
	err    error
	merged []string
}

func (e *errorIssues) AnyErrorIssue(_ context.Context, _ string, numbers []int) (bool, error) {
	return e.err == nil && slices.ContainsFunc(numbers, func(n int) bool { return slices.Contains(e.made, n) }), e.err
}

func (e *errorIssues) ErrorFixMerged(_ context.Context, repo string, refs []string, commit string, _ time.Time) error {
	e.merged = append(e.merged, repo+" "+strings.Join(refs, ",")+" "+commit)
	return e.err
}

// A pull request that closes an issue made from an error is one whatever
// its branch is called, so its merge asks for an approval; not known where
// errors may become tasks counts as one.
func TestMergeFactsKnowAnErrorsFix(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		body         string
		err          error
		from, unread bool
	}{
		"its issue":     {body: "Fixes #12", from: true},
		"another issue": {body: "Fixes #13"},
		"a list's task": {body: "Fixes err-0123456789ab", from: true},
		"can't be read": {body: "Fixes #13", err: errors.New("down"), unread: true},
	} {
		_, app, h := mergeSite(t)
		app.Config.AppErrors.Orgs = []string{"acme"}
		app.TaskHooks = &errorIssues{made: []int{12}, err: c.err}
		h.body = c.body
		f, err := app.prFacts(context.Background(), "acme/app", 42)
		if err != nil || f.FromError != c.from || f.FromErrorUnread != c.unread {
			t.Errorf("%s: from %v, unread %v, %v; want %v, %v", name, f.FromError, f.FromErrorUnread, err, c.from, c.unread)
		}
	}
}

// A merge into the default branch tells which tasks it ends and with which
// commit, before they are done; one that can't be saved is sent again.
func TestMergedErrorFixIsWatched(t *testing.T) {
	t.Parallel()
	app, srv := boardServer(t)
	hooks := &errorIssues{}
	app.TaskHooks = hooks
	send := func(base string) int {
		body := `{"action":"closed","repository":{"full_name":"acme/app","default_branch":"main"},"pull_request":{"number":` + itoa(12+len(hooks.merged)) + `,"closed_at":"2026-12-24T10:00:00Z","body":"Fixes err-0123456789ab","merged":true,"merge_commit_sha":"c0ffee","base":{"ref":"` + base + `"},"head":{"ref":"claude/fix","repo":{"full_name":"acme/app"}}}}`
		return deliver(t, srv.URL, "pull_request", body, sign("s3cret", body))
	}
	send("release")
	if len(hooks.merged) != 0 {
		t.Fatalf("another branch: %q", hooks.merged)
	}
	send("main")
	if want := []string{"acme/app err-0123456789ab c0ffee"}; !slices.Equal(hooks.merged, want) {
		t.Fatalf("told %q, want %q", hooks.merged, want)
	}
	hooks.err = errors.New("down")
	if code := send("main"); code < 500 {
		t.Fatalf("couldn't be saved: %d, want the delivery sent again", code)
	}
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
	post := func(v url.Values) string { t.Helper(); return postErrorsQuestion(t, e, v) }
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

// postErrorsQuestion posts v to the errors question and answers its
// body, failing the test on any status but 200.
func postErrorsQuestion(t *testing.T, e ciEnv, v url.Values) string {
	t.Helper()
	e.app.LevelsChanged()
	code, _, body := postHX(t, e.browser, e.site, "/r/acme/app/"+errorsQuestionPost, v)
	if code != http.StatusOK {
		t.Fatalf("post %v: %d\n%s", v, code, body)
	}
	return body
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

// orgAdminHost answers the code host's membership read for octo in acme
// as an organization admin (account ID 1, organization ID 5), while on;
// every other request goes on to the site's own fake host.
type orgAdminHost struct {
	inner http.RoundTripper
	mu    sync.Mutex
	on    bool
}

func (h *orgAdminHost) set(on bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.on = on
}

func (h *orgAdminHost) RoundTrip(r *http.Request) (*http.Response, error) {
	h.mu.Lock()
	on := h.on
	h.mu.Unlock()
	routes := githubtest.Routes{}
	if on {
		routes["/orgs/acme/memberships/octo"] = `{"state":"active","role":"admin","user":{"login":"octo","id":1},"organization":{"login":"acme","id":5}}`
	}
	if _, ok := routes[r.URL.Path]; !ok {
		return h.inner.RoundTrip(r)
	}
	w := httptest.NewRecorder()
	routes.ServeHTTP(w, r)
	res := w.Result()
	res.Request = r
	return res, nil
}

// dropPerms forgets the kept answers about who may do what, between
// requests, after the code host's answer changed.
func dropPerms(s *Server) {
	s.permMu.Lock()
	defer s.permMu.Unlock()
	s.perms = nil
}

// errorsAdminEnv is errorsEnv (offered) with octo, a repository admin, an
// admin of acme as host says.
func errorsAdminEnv(t *testing.T) (ciEnv, *orgAdminHost) {
	t.Helper()
	e := errorsEnv(t, true)
	host := &orgAdminHost{inner: e.app.GitHub.HTTP.Transport}
	e.app.GitHub.HTTP = &http.Client{Transport: host, CheckRedirect: e.app.GitHub.HTTP.CheckRedirect}
	return e, host
}

func (e ciEnv) seesSaved() any {
	e.fl.mu.Lock()
	defer e.fl.mu.Unlock()
	if e.fl.repo == nil {
		return nil
	}
	return e.fl.repo.Level.Settings[levels.AppErrorsHelperSees].Value
}

// #577: what the helper may see is in the errors question's fold. A
// repository admin who isn't an organization admin sees names only and
// why, and a post of text saves nothing; an organization admin is offered
// the text too, with "A name or a detail can still get through.", asked
// "Looser:" first naming the helper, and saves it with Use it.
func TestErrorsQuestionHelperSees(t *testing.T) {
	t.Parallel()
	e, host := errorsAdminEnv(t)
	body := getHXBody(t, e)
	_, fold, _ := strings.Cut(html.UnescapeString(body), `id="errors-where"`)
	wantIn(t, "fold", fold, "What the helper may see", "Names from the code", errorsSeesAdminOnly, `name="setting" value="app_errors.helper_sees"`)
	if strings.Contains(fold, `value="text"`) || strings.Contains(fold, "The error's text too") {
		t.Fatalf("the text choice is offered to someone who isn't an organization admin:\n%s", fold)
	}
	sv := regexp.MustCompile(`name="setting" value="app_errors.helper_sees"><input type="hidden" name="v" value="(\d+)"`).FindStringSubmatch(body)
	if sv == nil {
		t.Fatalf("no version for what the helper may see:\n%s", body)
	}
	post := func(v url.Values) string { t.Helper(); return postErrorsQuestion(t, e, v) }
	in := url.Values{"setting": {"app_errors.helper_sees"}, "value": {"text"}, "v": {sv[1]}}
	if body := post(in); !strings.Contains(body, "Nothing was saved: "+config.AppErrorsNeedsOrgAdmin) || e.seesSaved() != nil {
		t.Fatalf("text by a repository admin: saved %v\n%s", e.seesSaved(), body)
	}

	host.set(true)
	dropPerms(e.app)
	_, fold, _ = strings.Cut(html.UnescapeString(getHXBody(t, e)), `id="errors-where"`)
	wantIn(t, "admin's fold", fold, "The error's text too", `value="text"`, "A name or a detail can still get through.")
	if strings.Contains(fold, errorsSeesAdminOnly) {
		t.Fatalf("an organization admin is told only an admin can:\n%s", fold)
	}
	body = post(in)
	key := regexp.MustCompile(`name="confirm" value="([^"]+)"`).FindStringSubmatch(body)
	if key == nil || !strings.Contains(body, "Looser: the helper gets the text of errors from your app") || e.seesSaved() != nil {
		t.Fatalf("text must ask Looser: first, naming the helper: saved %v\n%s", e.seesSaved(), body)
	}
	in.Set("confirm", key[1])
	if body = post(in); !strings.Contains(body, "Saved: what the helper may see of errors: text") || e.seesSaved() != "text" {
		t.Fatalf("Use it: saved %v\n%s", e.seesSaved(), body)
	}

	// Back to names is stricter: anyone who may change rules saves it at once.
	host.set(false)
	dropPerms(e.app)
	body = getHXBody(t, e)
	_, fold, _ = strings.Cut(html.UnescapeString(body), `id="errors-where"`)
	wantIn(t, "chosen text, not an admin", fold, `value="text" checked`, `value="names"`, errorsSeesAdminOnly)
	sv = regexp.MustCompile(`name="setting" value="app_errors.helper_sees"><input type="hidden" name="v" value="(\d+)"`).FindStringSubmatch(body)
	if body = post(url.Values{"setting": {"app_errors.helper_sees"}, "value": {"names"}, "v": {sv[1]}}); !strings.Contains(body, "Saved:") || e.seesSaved() != "names" {
		t.Fatalf("names: saved %v\n%s", e.seesSaved(), body)
	}
}

// #577: the settings API refuses text from a repository admin who isn't
// an organization admin, at the repository's level, and saves names; an
// organization admin saves text at the repository's, the organization's
// and a project's level.
func TestAppErrorsTextSettingsAPI(t *testing.T) {
	t.Parallel()
	h, fl, answer, signedIn := ownerLevelsSite(t)
	put := func(query string, value string) (int, map[string]any) {
		t.Helper()
		code, out, _ := levelsCall(t, h, http.MethodGet, "/api/v1/levels/settings/app_errors.helper_sees?"+query, "", signedIn)
		if code != http.StatusOK {
			t.Fatalf("GET %s: %d %v", query, code, out)
		}
		code, out, _ = levelsCall(t, h, http.MethodPut, "/api/v1/levels/settings/app_errors.helper_sees?"+query, putBody(t, value, out["version"].(float64)), signedIn)
		return code, out
	}
	code, out := put("repo=acme%2Fapp", "text")
	if code != http.StatusForbidden || out["detail"] != config.AppErrorsNeedsOrgAdmin || len(fl.savesMade()) != 0 {
		t.Fatalf("text by a repository admin: %d %v, %d saves", code, out, len(fl.savesMade()))
	}
	if code, out := put("repo=acme%2Fapp", " TEXT "); code != http.StatusForbidden && code != http.StatusUnprocessableEntity || len(fl.savesMade()) != 0 {
		t.Fatalf("text spelled otherwise: %d %v", code, out)
	}
	if code, out := put("repo=acme%2Fapp", "names"); code != http.StatusOK || len(fl.savesMade()) != 1 {
		t.Fatalf("names by a repository admin: %d %v", code, out)
	}
	for _, q := range []string{"org=acme", "project=" + apiProjectID} {
		if code, _ := put(q, "text"); code != http.StatusForbidden || len(fl.savesMade()) != 1 {
			t.Fatalf("text at %s by someone who isn't the organization's admin: %d", q, code)
		}
	}
	answer("octo", acmeAdmin, http.StatusOK)
	for i, q := range []string{"repo=acme%2Fapp", "org=acme", "project=" + apiProjectID} {
		if code, out := put(q, "text"); code != http.StatusOK || out["value"] != "text" || len(fl.savesMade()) != 2+i {
			t.Fatalf("text by an organization admin at %s: %d %v", q, code, out)
		}
	}
}

// #577: an organization's and a project's page save no text for someone
// who isn't an organization admin: a member, or a repository admin the
// code host doesn't name as one, gets "Nothing was saved".
func TestAppErrorsTextOrgAndProjectPages(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"/w/acme/rules", projectPage + "/rules"} {
		for _, role := range []string{acmeMember, `{"message":"Not Found"}`} {
			o, _ := newProjectPageSite(t)
			o.role(role, http.StatusOK)
			_, page := o.post(path, form("setting", "app_errors.helper_sees", "act", "set", "value", "text", "v", "0"))
			if n := len(o.fl.savesMade()); n != 0 || !strings.Contains(page, "Nothing was saved") {
				t.Fatalf("%s as %s: %d saves\n%s", path, role, n, page)
			}
			_, page = o.post(path, form("setting", "app_errors.helper_sees", "act", "lock", "lock", "locked", "v", "0"))
			if n := len(o.fl.savesMade()); n != 0 {
				t.Fatalf("%s as %s: a lock copied text (%d saves)\n%s", path, role, n, page)
			}
		}
	}
}

// #577: the check sits in the save ends, so no path round them saves text
// for someone who isn't an organization admin: saveAt asks the code host
// fresh at every level, and heldSave (the Settings page's own saves,
// copies, put-backs and Mergepace's) takes no text from anyone.
func TestAppErrorsTextSaveEnds(t *testing.T) {
	t.Parallel()
	app, _, fl, answer, _ := ownerLevelsApp(t)
	ctx := context.Background()
	text := []store.Change{{Setting: levels.AppErrorsHelperSees, Op: store.SetValue, Value: "text"}}
	locked := []store.Change{{Setting: levels.AppErrorsHelperSees, Op: store.SetLock, Lock: levels.Locked, Value: "text"}}
	octo := store.Who{ID: "1", Login: "octo"}
	calls := map[string]*levelCall{
		"repo":    {ref: levels.Ref{Kind: levels.Repo, ID: "github.com:9"}, repo: "acme/app", sr: store.Repository{Host: "github.com", OwnerID: "50", RepoID: "9", Name: "acme/app"}, db: fl},
		"org":     {ref: levels.Ref{Kind: levels.Org, ID: "github.com:50"}, target: levelTarget{Kind: levels.Org, Owner: "acme", OwnerID: 50, Repo: "acme/app"}, db: fl},
		"project": {ref: levels.Ref{Kind: levels.Project, ID: apiProjectID}, target: levelTarget{Kind: levels.Project, Owner: "acme", OwnerID: 50, Repo: "acme/app"}, db: fl},
	}
	refused := func(err error) bool {
		var r appErrorsRefused
		return errors.As(err, &r) && err.Error() == config.AppErrorsNeedsOrgAdmin
	}
	for name, c := range calls {
		for _, changes := range [][]store.Change{text, locked} {
			if _, err := app.saveAt(ctx, c, octo, changes); !refused(err) {
				t.Errorf("%s: saveAt for someone who isn't an organization admin: %v", name, err)
			}
		}
		if _, err := app.saveAt(ctx, c, store.ServerWho, text); !refused(err) {
			t.Errorf("%s: saveAt as the server: %v", name, err)
		}
	}
	if _, err := app.saveAt(ctx, &levelCall{ref: levels.Ref{Kind: levels.Org, ID: "x"}, db: fl}, octo, text); !refused(err) {
		t.Errorf("an organization it can't place: %v", err)
	}
	if n := len(fl.savesMade()); n != 0 {
		t.Fatalf("%d saves were made", n)
	}
	for _, by := range []heldBy{{login: "octo", id: 1}, {server: true}} {
		if _, err := heldSave(ctx, fl, calls["repo"].sr, calls["repo"].ref, by, text); !refused(err) {
			t.Errorf("heldSave by %+v: %v", by, err)
		}
	}
	answer("octo", acmeAdmin, http.StatusOK)
	dropPerms(app)
	for name, c := range calls {
		if err := appErrorsSaveCheck(ctx, c, octo, text, app.isOwnerAdmin); err != nil {
			t.Errorf("%s: an organization admin refused: %v", name, err)
		}
	}
	names := []store.Change{{Setting: levels.AppErrorsHelperSees, Op: store.SetValue, Value: "names"}, {Setting: levels.AppErrorsHelperSees, Op: store.UseParent}}
	if err := appErrorsTextIn(names); err != nil {
		t.Errorf("names and Use the parent value are refused: %v", err)
	}
}
