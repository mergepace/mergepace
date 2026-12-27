package web

import (
	"bytes"
	"context"
	"html"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
)

// sourcesHooks is fakeTaskHooks with what the Rules rows read: whether a
// secret was made, and the webhook's last change.
type sourcesHooks struct {
	*fakeTaskHooks
	rotated int
	last    *events.Event
	lastErr error
	since   time.Time
}

func (f *sourcesHooks) RotateTaskHookSecret(ctx context.Context, repo string, s *secret.Sealer, now time.Time) (string, error) {
	f.mu.Lock()
	f.rotated++
	f.mu.Unlock()
	return f.fakeTaskHooks.RotateTaskHookSecret(ctx, repo, s, now)
}

func (f *sourcesHooks) TaskHookSecretInfo(_ context.Context, repo string) (store.TaskHookSecretState, time.Time, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.sealed[strings.ToLower(repo)]; ok {
		return store.TaskHookSecretMade, time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC), nil
	}
	return store.TaskHookNoSecret, time.Time{}, nil
}

func (f *sourcesHooks) LastTaskHookChange(_ context.Context, repo, by string, since time.Time) (events.Event, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.since = since
	if f.lastErr != nil {
		return events.Event{}, false, f.lastErr
	}
	if f.last == nil || by != taskHookBy || !strings.EqualFold(f.last.Repo, repo) {
		return events.Event{}, false, nil
	}
	return *f.last, true, nil
}

// lockedBuf is a log's output, safe to read while the server writes.
type lockedBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// sourcesTest is a signed-in admin's Rules page with Mergepace's list,
// the task webhook's store and key, a log to read and a clock the test
// sets.
type sourcesTest struct {
	srv   *httptest.Server
	app   *Server
	h     *prHost
	c     *http.Client
	hooks *sourcesHooks
	log   *lockedBuf
	mu    sync.Mutex
	now   time.Time
}

func sourcesSite(t *testing.T) *sourcesTest {
	t.Helper()
	srv, app, h, _, c := undoSite(t)
	st := &sourcesTest{srv: srv, app: app, h: h, c: c, hooks: &sourcesHooks{fakeTaskHooks: newFakeTaskHooks()}, log: &lockedBuf{},
		now: time.Now().UTC().Truncate(time.Second)}
	gh := route.GitHubIssues{}
	app.Router.TaskSources = []route.TaskSource{gh, &route.Builtin{Store: newFakeOwnTasks(), Invalidate: app.Router.Invalidate, Events: app.Events, Others: []route.TaskSource{gh}}}
	sealer, err := secret.NewSealer(testKey)
	if err != nil {
		t.Fatal(err)
	}
	app.Launch.Sealer = sealer
	app.TaskHooks = st.hooks
	app.Log = slog.New(slog.NewTextHandler(st.log, &slog.HandlerOptions{Level: slog.LevelDebug}))
	app.Now = st.clock
	return st
}

func (st *sourcesTest) clock() time.Time {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.now
}

func (st *sourcesTest) setAccess(perm string) {
	st.h.mu.Lock()
	st.h.octo = perm
	st.h.mu.Unlock()
}

// page is the Rules page now.
func (st *sourcesTest) page(t *testing.T) string {
	t.Helper()
	_, b := get(t, st.c, st.srv.URL+"/r/acme/app/rules?open="+tasksJump)
	return b
}

// sourcesFold is the Where tasks come from fold on page.
func sourcesFold(t *testing.T, page string) string {
	t.Helper()
	i := strings.Index(page, `data-panel="webhook"`)
	if i >= 0 { // a press without script: Work, with the webhook's panel open
		return page[i : i+strings.Index(page[i:], "</section></div>")]
	}
	i = strings.Index(page, `id="more-tasks"`)
	if i < 0 {
		t.Fatalf("no Where tasks come from fold:\n%s", page)
	}
	j := strings.Index(page[i:], "</details>")
	return page[i : i+j]
}

var sourcesVersionField = regexp.MustCompile(`name="v" value="([^"]*)"`)

// post presses a row's control with form (the version the page shows now
// unless form has one), and answers the status and body.
func (st *sourcesTest) post(t *testing.T, form url.Values, hx bool) (int, string) {
	t.Helper()
	if form.Get("action") == sourcesAction && !form.Has("v") {
		m := sourcesVersionField.FindStringSubmatch(sourcesFold(t, st.page(t)))
		if m == nil {
			t.Fatal("no version on the rows")
		}
		form.Set("v", m[1])
	}
	req, _ := http.NewRequest(http.MethodPost, st.srv.URL+"/r/acme/app/settings/merge", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", st.srv.URL)
	if hx {
		req.Header.Set("HX-Request", "true")
		req.Header.Set("HX-Target", rulesBodyID)
	}
	resp, err := st.c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode == http.StatusOK && resp.Header.Get("Cache-Control") != "no-store" {
		t.Errorf("%v: answered without Cache-Control: no-store", form)
	}
	return resp.StatusCode, string(b)
}

func (st *sourcesTest) turn(t *testing.T, source, to string) (int, string) {
	t.Helper()
	return st.post(t, url.Values{"action": {sourcesAction}, "source": {source}, "to": {to}}, source != "hook")
}

// sources is acme/app's saved sources.
func (st *sourcesTest) sources() settings.Sources {
	s, _ := st.app.Settings.Get("acme/app")
	return s.SourcesOn()
}

// settingEvents are the SettingChanged events recorded so far.
func settingEvents(app *Server) []events.Event {
	all, _ := app.Events.Pending()
	var out []events.Event
	for _, e := range all {
		if e.Kind == events.SettingChanged {
			out = append(out, e)
		}
	}
	return out
}

var hookSecretField = regexp.MustCompile(`id="task-hook-secret" [^>]*|value="([0-9a-f]{64})" aria-label="Webhook secret"`)

// plannerTasksSite is sourcesSite with settings at levels on, read from a
// fakeLevels, and acme/app's visibility as public says.
func plannerTasksSite(t *testing.T, public bool, publicErr error) (*sourcesTest, *fakeLevels) {
	t.Helper()
	st := sourcesSite(t)
	fl := heldLevels(st.app)
	st.app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return fl })
	st.app.RepoPublic = func(context.Context, string) (bool, error) { return public, publicErr }
	return st, fl
}

// plannerTasksSaved is the value saved at acme/app's level, and whether one
// is set there.
func plannerTasksSaved(fl *fakeLevels) (any, bool) {
	fl.mu.Lock()
	defer fl.mu.Unlock()
	if fl.repo == nil {
		return nil, false
	}
	e := fl.repo.Level.Settings[levels.PlannerTasks]
	return e.Value, e.IsSet()
}

// plannerTasksRow is the row on page.
func plannerTasksRow(t *testing.T, page string) string {
	t.Helper()
	row := between(page, `id="planner-tasks"`, "</ul>")
	if row == "" {
		t.Fatalf("no Who writes the planner's tasks row:\n%s", page)
	}
	return row
}

// pickPlannerTasks picks value on the row, with the version the page shows
// now and confirm when it isn't empty.
func (st *sourcesTest) pickPlannerTasks(t *testing.T, value, confirm string) (int, string) {
	t.Helper()
	m := sourcesVersionField.FindStringSubmatch(plannerTasksRow(t, st.page(t)))
	if m == nil {
		t.Fatal("no version on the row")
	}
	form := url.Values{"action": {plannerTasksAction}, plannerTasksAction: {value}, "v": {m[1]}}
	if confirm != "" {
		form.Set("confirm", confirm)
	}
	return st.post(t, form, true)
}

const plannerTasksLooserLine = "Looser: Mergepace may create tasks in GitHub issues, and agents may build them without a person adding the label."

// Without script, every press answers with a page that says why it did
// nothing.
func TestTaskSourcesSayWhyWithoutScript(t *testing.T) {
	t.Parallel()
	st := sourcesSite(t)
	st.setAccess("write")
	for _, action := range []string{sourcesAction, secretAction, trackerConnectAction, trackerRemoveAction, plannerTasksAction} {
		code, body := st.post(t, url.Values{"action": {action}, "source": {"builtin"}, "to": {"on"}, "v": {"0"}}, false)
		if code != http.StatusForbidden || !strings.Contains(html.UnescapeString(body), msgSourcesNotAdmin) || strings.Contains(body, `id="rules-body"`) {
			t.Errorf("%s: %d, without the reason:\n%s", action, code, body)
		}
	}
	st.setAccess("admin")
	for action, says := range map[string]string{sourcesAction: msgSourcesReload, trackerConnectAction: msgSourcesReload, trackerRemoveAction: msgSourcesReload} {
		code, body := st.post(t, url.Values{"action": {action}, "source": {"unknown"}, "to": {"on"}, "v": {"0"}}, false)
		if code != http.StatusUnprocessableEntity || !strings.Contains(html.UnescapeString(body), says) {
			t.Errorf("%s: %d, without the reason:\n%s", action, code, body)
		}
	}
	// Test, with the webhook off, still says what it found.
	if _, body := st.post(t, url.Values{"action": {sourcesTestAction}}, false); !strings.Contains(body, `id="hook-test"`) {
		t.Errorf("Test says nothing:\n%s", body)
	}
}
