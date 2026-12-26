package web

import (
	"bytes"
	"context"
	"errors"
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

	"github.com/mergepace/mergepace/internal/config"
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

// The fold sits in Rules › More with its value in the summary and three
// rows; an admin turns each on and off, each saved at once with a Saved
// line and an activity-log entry naming who. Turning the webhook on makes
// its secret and shows it on that answer only; with the list off, a line
// says its tasks wait; with every row off, the no-source sentence shows.
func TestTaskSourcesRows(t *testing.T) {
	t.Parallel()
	st := sourcesSite(t)
	page := st.page(t)
	fold := sourcesFold(t, page)
	for _, want := range []string{`<summary><strong>Where tasks come from</strong> <span class="hint">GitHub issues</span></summary>`,
		`id="source-github"`, "GitHub issues with the label <code>agent-ready</code>", `id="source-builtin"`, "<strong>Mergepace's list</strong>", `id="source-hook"`,
		`aria-label="GitHub issues" class="chip on"`, `aria-label="Webhook" class="chip"`, "Add a task"} {
		if !strings.Contains(fold, want) {
			t.Fatalf("fold lacks %q:\n%s", want, fold)
		}
	}
	if strings.Contains(fold, "source-state") || strings.Contains(fold, "Only the repository") {
		t.Fatalf("an admin sees the rows read-only:\n%s", fold)
	}
	// With a database, Add a task opens the list's page (#257).
	if !strings.Contains(fold, `<a href="/r/acme/app/tasks"`) {
		t.Fatalf("Add a task doesn't open the list's page:\n%s", fold)
	}
	_, closed := get(t, st.c, st.srv.URL+"/r/acme/app/rules?open=more")
	if strings.Index(closed, `id="more-settings"`) > strings.Index(closed, `id="more-tasks"`) || strings.Index(closed, `id="more-tasks"`) > strings.Index(closed, `id="more-stop"`) {
		t.Fatal("the fold isn't in Rules › More before Stop using")
	}
	if _, plain := get(t, st.c, st.srv.URL+"/r/acme/app/rules"); strings.Contains(moreOpenTag(plain), "open") || strings.Contains(closed, `id="more-tasks" open`) {
		t.Fatal("folded open with nothing to show")
	}
	// Closed, it carries no rows: they load when it is opened (#6056).
	if !strings.Contains(closed, `id="more-tasks" hx-get="/r/acme/app/rules/fold?part=tasks"`) || strings.Contains(closed, `id="source-github"`) {
		t.Fatal("the closed fold draws its rows, or can't be filled when opened")
	}

	code, body := st.turn(t, "builtin", "on")
	fold = sourcesFold(t, body)
	if code != http.StatusOK || !strings.Contains(fold, "Saved: Mergepace&#39;s list off → on.") || !strings.Contains(fold, `id="more-tasks" open`) ||
		!strings.Contains(fold, "GitHub issues, Mergepace&#39;s list</span>") || !strings.Contains(moreOpenTag(body), "open") {
		t.Fatalf("list on: %d\n%s", code, fold)
	}
	if got := st.sources(); !got.GitHub || !got.Builtin || got.Hook {
		t.Fatalf("saved: %+v", got)
	}
	if cfg, err := st.app.Router.ConfigOf("acme/app"); err != nil || !cfg.SourceOn("builtin") {
		t.Fatalf("not in force: %v %v", cfg.Tasks.Sources, err)
	}
	ev := settingEvents(st.app)
	if len(ev) != 1 || ev[0].Agent != "octo" || !strings.Contains(ev[0].Detail, "Where tasks come from: GitHub issues → GitHub issues, Mergepace's list") {
		t.Fatalf("activity: %+v", ev)
	}

	// The webhook: on, with its secret shown this once.
	code, body = st.turn(t, "hook", "on")
	fold = sourcesFold(t, body)
	m := hookSecretField.FindAllStringSubmatch(fold, -1)
	plain := ""
	for _, x := range m {
		if x[1] != "" {
			plain = x[1]
		}
	}
	if code != http.StatusOK || plain == "" || !strings.Contains(fold, "Copy the secret now: it's shown once.") ||
		!strings.Contains(fold, `value="`+st.srv.URL+`/api/v1/tasks/hook/acme/app"`) || !strings.Contains(fold, `data-copy="task-hook-url"`) {
		t.Fatalf("webhook on: %d\n%s", code, fold)
	}
	if got, found, err := st.hooks.OpenTaskHookSecret(context.Background(), "acme/app", st.app.Launch.Sealer); err != nil || !found || got != plain {
		t.Fatalf("the secret shown isn't the one kept: %v %v", found, err)
	}
	if strings.Contains(fold, `id="hook-waits"`) {
		t.Fatal("says tasks wait while the list is on")
	}
	// Never again: not on the page, in the activity or the log.
	page = st.page(t)
	if strings.Contains(page, plain) || !strings.Contains(sourcesFold(t, page), "The secret was made") || !strings.Contains(sourcesFold(t, page), ">Rotate</button>") {
		t.Fatalf("after the answer:\n%s", sourcesFold(t, page))
	}
	all, _ := st.app.Events.Pending()
	for _, e := range all {
		if strings.Contains(e.Detail, plain) {
			t.Fatalf("the secret is in the activity: %+v", e)
		}
	}
	if strings.Contains(st.log.String(), plain) {
		t.Fatal("the secret is in the log")
	}
	ev = settingEvents(st.app)
	if len(ev) != 3 || !strings.Contains(ev[2].Detail, "task webhook secret made") || ev[2].Agent != "octo" {
		t.Fatalf("activity: %+v", ev)
	}

	// The list off with the webhook on: its tasks wait.
	if code, body = st.turn(t, "builtin", "off"); code != http.StatusOK || !strings.Contains(sourcesFold(t, body), "Tasks the webhook sends are kept, but not handed out until Mergepace's list is on.") {
		t.Fatalf("list off: %d\n%s", code, sourcesFold(t, body))
	}
	// Turned on again later, the webhook keeps the secret made before.
	st.turn(t, "hook", "off")
	if code, body = st.turn(t, "hook", "on"); code != http.StatusOK || hookSecretField.FindStringSubmatch(sourcesFold(t, body)) != nil && strings.Contains(sourcesFold(t, body), "shown once") ||
		!strings.Contains(sourcesFold(t, body), "The secret made before still works.") {
		t.Fatalf("on again: %d\n%s", code, sourcesFold(t, body))
	}
	// Every row off is allowed, and says what agents are told.
	st.turn(t, "hook", "off")
	code, body = st.turn(t, "github", "off")
	fold = sourcesFold(t, body)
	if code != http.StatusOK || !strings.Contains(fold, "No task sources are on for this repository; turn one on in Work.") || !strings.Contains(fold, `<span class="hint">None</span>`) {
		t.Fatalf("all off: %d\n%s", code, fold)
	}
	if got := st.sources(); got.GitHub || got.Builtin || got.Hook {
		t.Fatalf("saved: %+v", got)
	}
	// The same press again changes nothing.
	n := len(settingEvents(st.app))
	if code, body = st.turn(t, "github", "off"); code != http.StatusOK || !strings.Contains(sourcesFold(t, body), "Nothing changed.") || len(settingEvents(st.app)) != n {
		t.Fatalf("again: %d\n%s", code, sourcesFold(t, body))
	}
}

// People without admin access see the rows read-only, and what they send
// anyway is refused (403) with nothing saved and no secret made; so is a
// change while the access check can't be made (503). A change from a page
// that is out of date saves nothing (409).
func TestTaskSourcesRefused(t *testing.T) {
	t.Parallel()
	// withHook is a site whose webhook is on, with its secret, shown to
	// someone with perm access from the first page on (the page keeps
	// the access it read).
	withHook := func(perm string) *sourcesTest {
		st := sourcesSite(t)
		hook := settings.Sources{GitHub: true, Hook: true}
		if _, _, err := st.app.Settings.Update("acme/app", func(s *settings.Settings) { s.Sources = &hook }); err != nil {
			t.Fatal(err)
		}
		if _, _, err := st.hooks.MakeTaskHookSecret(context.Background(), "acme/app", st.app.Launch.Sealer, st.clock()); err != nil {
			t.Fatal(err)
		}
		st.setAccess(perm)
		return st
	}
	for _, perm := range []string{"write", "read"} {
		st := withHook(perm)
		events0 := len(settingEvents(st.app))
		fold := sourcesFold(t, st.page(t))
		if !strings.Contains(fold, "Only the repository's admins can change where tasks come from.") || strings.Count(fold, `<span class="source-state">`) != 3 || strings.Contains(fold, `role="switch"`) ||
			strings.Contains(fold, ">Rotate</button>") || !strings.Contains(fold, ">Test</button>") {
			t.Fatalf("%s: not read-only:\n%s", perm, fold)
		}
		for _, form := range []url.Values{
			{"action": {sourcesAction}, "source": {"builtin"}, "to": {"on"}, "v": {"github,hook"}},
			{"action": {sourcesAction}, "source": {"hook"}, "to": {"off"}, "v": {"github,hook"}},
			{"action": {secretAction}},
			{"action": {secretAction}, "confirm": {"yes"}},
		} {
			for _, hx := range []bool{false, true} {
				code, body := st.post(t, form, hx)
				want := http.StatusForbidden
				if hx {
					want = http.StatusOK // htmx swaps in only a 2xx answer; the problem shows on the fold
				}
				if code != want || !strings.Contains(sourcesFold(t, body), "Nothing was saved: only the repository&#39;s admins can change where tasks come from.") {
					t.Fatalf("%s %v hx %v: %d\n%s", perm, form, hx, code, sourcesFold(t, body))
				}
			}
		}
		if got := st.sources(); got.Builtin || !got.Hook || st.hooks.rotated != 0 || len(settingEvents(st.app)) != events0 {
			t.Fatalf("%s: changed: %+v, %d rotations", perm, got, st.hooks.rotated)
		}
	}
	st := withHook("admin")
	old := sourcesVersionField.FindStringSubmatch(sourcesFold(t, st.page(t)))[1]
	st.setAccess("outage")
	if code, _ := st.post(t, url.Values{"action": {sourcesAction}, "source": {"builtin"}, "to": {"on"}, "v": {old}}, false); code != http.StatusServiceUnavailable || bool(st.sources().Builtin) {
		t.Fatalf("outage: %d", code)
	}
	st.setAccess("admin")
	st.turn(t, "github", "off")
	code, body := st.post(t, url.Values{"action": {sourcesAction}, "source": {"builtin"}, "to": {"on"}, "v": {old}}, false)
	if code != http.StatusConflict || bool(st.sources().Builtin) || !strings.Contains(sourcesFold(t, body), "changed since you opened the page") {
		t.Fatalf("stale: %d\n%s", code, sourcesFold(t, body))
	}
	if code, _ := st.post(t, url.Values{"action": {sourcesAction}, "source": {"jira"}, "to": {"on"}, "v": {old}}, false); code != http.StatusUnprocessableEntity {
		t.Fatalf("unknown source: %d", code)
	}
}

// Without the sealing key, the webhook can't be turned on (it can still be
// turned off), and its row says what the server needs.
func TestTaskSourcesHookNeedsKey(t *testing.T) {
	t.Parallel()
	st := sourcesSite(t)
	st.app.Launch.Sealer = nil
	fold := sourcesFold(t, st.page(t))
	if !strings.Contains(fold, `<span class="source-state">Off</span>`) || !strings.Contains(fold, "Needs MERGEPACE_TOKEN_KEY") {
		t.Fatalf("row:\n%s", fold)
	}
	if code, body := st.turn(t, "hook", "on"); code != http.StatusServiceUnavailable || bool(st.sources().Hook) || !strings.Contains(body, "MERGEPACE_TOKEN_KEY") {
		t.Fatalf("on: %d", code)
	}
}

// Rotate asks first and changes nothing until confirmed; then the new
// secret shows once, the old one no longer opens, and the activity says
// it was rotated, by whom, without the secret.
func TestTaskSourcesRotate(t *testing.T) {
	t.Parallel()
	st := sourcesSite(t)
	_, body := st.turn(t, "hook", "on")
	first := ""
	for _, x := range hookSecretField.FindAllStringSubmatch(sourcesFold(t, body), -1) {
		if x[1] != "" {
			first = x[1]
		}
	}
	if first == "" {
		t.Fatal("no secret made")
	}
	code, body := st.post(t, url.Values{"action": {secretAction}}, true)
	fold := sourcesFold(t, body)
	if code != http.StatusOK || !strings.Contains(fold, "The old secret stops working at once.") || !strings.Contains(fold, `name="confirm" value="yes"`) || st.hooks.rotated != 0 {
		t.Fatalf("ask: %d, %d rotations\n%s", code, st.hooks.rotated, fold)
	}
	code, body = st.post(t, url.Values{"action": {secretAction}, "confirm": {"yes"}}, false)
	fold = sourcesFold(t, body)
	second := ""
	for _, x := range hookSecretField.FindAllStringSubmatch(fold, -1) {
		if x[1] != "" {
			second = x[1]
		}
	}
	if code != http.StatusOK || second == "" || second == first || st.hooks.rotated != 1 || !strings.Contains(fold, "Saved: a new secret. The old one no longer works.") {
		t.Fatalf("rotate: %d, %d rotations\n%s", code, st.hooks.rotated, fold)
	}
	if got, _, _ := st.hooks.OpenTaskHookSecret(context.Background(), "acme/app", st.app.Launch.Sealer); got != second {
		t.Fatal("the old secret still opens")
	}
	ev := settingEvents(st.app)
	if last := ev[len(ev)-1]; !strings.Contains(last.Detail, "task webhook secret rotated") || last.Agent != "octo" || strings.Contains(last.Detail, second) {
		t.Fatalf("activity: %+v", last)
	}
	if strings.Contains(st.page(t), second) || strings.Contains(st.log.String(), second) {
		t.Fatal("the secret shows again")
	}
	// With the webhook off there is no secret to make.
	st.turn(t, "hook", "off")
	if code, _ := st.post(t, url.Values{"action": {secretAction}, "confirm": {"yes"}}, false); code != http.StatusConflict || st.hooks.rotated != 1 {
		t.Fatalf("off: %d", code)
	}
}

// Test says when the last request Mergepace acted on arrived and what it
// did, from the activity log, or that none has; anyone who sees the page
// may press it, and it changes nothing.
func TestTaskSourcesTest(t *testing.T) {
	t.Parallel()
	st := sourcesSite(t)
	st.turn(t, "hook", "on")
	code, body := st.post(t, url.Values{"action": {sourcesTestAction}}, false)
	if code != http.StatusOK || !strings.Contains(sourcesFold(t, body), `<p role="status" id="hook-test">No request has arrived yet.</p>`) {
		t.Fatalf("none: %d\n%s", code, sourcesFold(t, body))
	}
	if want := st.clock().Add(-taskSourcesTestSince); !st.hooks.since.Equal(want) {
		t.Fatalf("looked back to %v, want %v", st.hooks.since, want)
	}
	at := st.clock().Add(-5 * time.Minute)
	st.hooks.mu.Lock()
	st.hooks.last = &events.Event{At: at, Repo: "acme/app", Kind: events.TaskAdded, Agent: taskHookBy, Task: "LIN-482", Detail: "Fix the  login page"}
	st.hooks.mu.Unlock()
	st.setAccess("read")
	code, body = st.post(t, url.Values{"action": {sourcesTestAction}}, true)
	want := "The last request arrived 5 minutes ago (" + whenText(at) + ") and added the task LIN-482 \u201cFix the login page\u201d."
	if got := taskHookTestText(*st.hooks.last, st.clock()); got != want {
		t.Fatalf("text: %q, want %q", got, want)
	}
	if code != http.StatusOK || !strings.Contains(sourcesFold(t, body), `id="hook-test">The last request arrived 5 minutes ago (`) || !strings.Contains(sourcesFold(t, body), "LIN-482") {
		t.Fatalf("last: %d\n%s", code, sourcesFold(t, body))
	}
	st.hooks.mu.Lock()
	st.hooks.last.Kind = events.TaskRemoved
	st.hooks.mu.Unlock()
	st.mu.Lock()
	st.now = st.now.Add(3 * time.Hour)
	st.mu.Unlock()
	if got := taskHookTestText(*st.hooks.last, st.clock()); !strings.HasPrefix(got, "The last request arrived 3 hours ago") || !strings.Contains(got, "and removed the task LIN-482") {
		t.Fatalf("removed: %q", got)
	}
	st.hooks.mu.Lock()
	st.hooks.lastErr = io.ErrUnexpectedEOF
	st.hooks.mu.Unlock()
	if code, body := st.post(t, url.Values{"action": {sourcesTestAction}}, false); code != http.StatusServiceUnavailable || !strings.Contains(sourcesFold(t, body), "Press Test again in a minute.") {
		t.Fatalf("can't read: %d", code)
	}
}

// The Overview's link to Where tasks come from (?open=tasks) draws the
// fold open, and without it the fold stays closed (#256).
func TestTaskSourcesFoldOpensFromJump(t *testing.T) {
	t.Parallel()
	st := sourcesSite(t)
	_, closed := get(t, st.c, st.srv.URL+"/r/acme/app/rules?open=more")
	if fold := sourcesFold(t, closed); strings.Contains(fold[:strings.Index(fold, ">")+1], " open") {
		t.Errorf("fold is open without a jump: %s", fold)
	}
	_, b := get(t, st.c, st.srv.URL+"/r/acme/app/rules?open=tasks")
	fold := sourcesFold(t, b)
	if head := fold[:strings.Index(fold, ">")+1]; !strings.Contains(head, " open") {
		t.Errorf("?open=tasks leaves the fold closed: %s", head)
	}
}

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

// Rules › More › Where tasks come from › Who writes the planner's tasks:
// the planner by default; picking GitHub issues asks first with the
// design's "Looser:" line (with the strangers' line on a public
// repository) and saves at the repository's level only on Use it; going
// back to the planner saves at once.
func TestPlannerTasksRowSaves(t *testing.T) {
	t.Parallel()
	st, fl := plannerTasksSite(t, true, nil)
	row := plannerTasksRow(t, st.page(t))
	for _, want := range []string{"Who writes the planner&#39;s tasks", `value="planner" checked`, `value="github">`, "Mergepace, in GitHub issues"} {
		if !strings.Contains(row, want) {
			t.Fatalf("default row lacks %q:\n%s", want, row)
		}
	}
	code, body := st.pickPlannerTasks(t, config.PlannerTasksGitHub, "")
	if code != http.StatusOK || !strings.Contains(body, plannerTasksLooserLine+" Text from strangers can influence what the planner writes.") || !strings.Contains(body, ">Use it</button>") {
		t.Fatalf("pick: %d\n%s", code, body)
	}
	if v, set := plannerTasksSaved(fl); set {
		t.Fatalf("saved %v before Use it", v)
	}
	key := html.UnescapeString(fieldAfter(body[strings.Index(body, `id="planner-tasks-looser-title"`):], `name="confirm" value="`, `"`))
	if key == "" {
		t.Fatalf("no confirm key:\n%s", body)
	}
	if code, body := st.pickPlannerTasks(t, config.PlannerTasksGitHub, "wrong"); code != http.StatusOK || !strings.Contains(body, "Looser:") {
		t.Fatalf("a confirm for other lines: %d\n%s", code, body)
	}
	if v, set := plannerTasksSaved(fl); set {
		t.Fatalf("saved %v on another confirm", v)
	}
	code, body = st.pickPlannerTasks(t, config.PlannerTasksGitHub, key)
	if code != http.StatusOK || !strings.Contains(body, "Saved: who writes the planner&#39;s tasks: The planner → Mergepace, in GitHub issues.") {
		t.Fatalf("use it: %d\n%s", code, body)
	}
	if v, set := plannerTasksSaved(fl); !set || v != config.PlannerTasksGitHub {
		t.Fatalf("saved %v (set %v), want github", v, set)
	}
	if row := plannerTasksRow(t, st.page(t)); !strings.Contains(row, `value="github" checked`) {
		t.Fatalf("after the save:\n%s", row)
	}
	if code, body := st.pickPlannerTasks(t, config.PlannerTasksGitHub, ""); code != http.StatusOK || !strings.Contains(plannerTasksRow(t, body), "Nothing changed.") {
		t.Fatalf("pick again: %d\n%s", code, body)
	}
	// Back to the planner is stricter: no ask.
	if code, body := st.pickPlannerTasks(t, config.PlannerTasksPlanner, ""); code != http.StatusOK || !strings.Contains(body, "Saved: who writes the planner&#39;s tasks: Mergepace, in GitHub issues → The planner.") {
		t.Fatalf("back to the planner: %d\n%s", code, body)
	}
	if v, _ := plannerTasksSaved(fl); v != config.PlannerTasksPlanner {
		t.Fatalf("saved %v, want planner", v)
	}
}

// The strangers' line is said on a public repository and on one whose
// visibility can't be read, never on a private one.
func TestPlannerTasksLooserVisibility(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		public    bool
		err       error
		strangers bool
	}{
		{"private", false, nil, false},
		{"public", true, nil, true},
		{"unreadable", false, errors.New("down"), true},
	} {
		st, _ := plannerTasksSite(t, tc.public, tc.err)
		_, body := st.pickPlannerTasks(t, config.PlannerTasksGitHub, "")
		if !strings.Contains(body, plannerTasksLooserLine) || strings.Contains(body, "Text from strangers") != tc.strangers {
			t.Errorf("%s: strangers' line %v, want %v:\n%s", tc.name, !tc.strangers, tc.strangers, plannerTasksRow(t, body))
		}
	}
}

// Refused, saving nothing: a lock from above (no choice is shown), GitHub
// issues turned off (only the planner can be picked), someone who isn't
// an admin, a page out of date and a value Mergepace doesn't know.
func TestPlannerTasksRowRefuses(t *testing.T) {
	t.Parallel()
	st, fl := plannerTasksSite(t, false, nil)
	version := func() string {
		return sourcesVersionField.FindStringSubmatch(plannerTasksRow(t, st.page(t)))[1]
	}
	for _, tc := range []struct {
		name string
		form url.Values
		code int
		says string
	}{
		{"out of date", url.Values{plannerTasksAction: {config.PlannerTasksGitHub}, "v": {"99"}}, http.StatusConflict, "changed since you opened the page"},
		{"unknown value", url.Values{plannerTasksAction: {"jira"}, "v": {version()}}, http.StatusUnprocessableEntity, msgSourcesReload},
	} {
		tc.form.Set("action", plannerTasksAction)
		if code, body := st.post(t, tc.form, false); code != tc.code || !strings.Contains(html.UnescapeString(body), tc.says) {
			t.Errorf("%s: %d\n%s", tc.name, code, body)
		}
	}
	// GitHub issues off: no place to pick, and a post for it is refused.
	if code, body := st.turn(t, config.SourceGitHub, "off"); code != http.StatusOK {
		t.Fatalf("turn GitHub issues off: %d\n%s", code, body)
	}
	row := plannerTasksRow(t, st.page(t))
	if strings.Contains(row, `value="github"`) || !strings.Contains(row, "Mergepace can write them only in GitHub issues: turn that on above to choose it.") {
		t.Fatalf("with GitHub issues off:\n%s", row)
	}
	form := url.Values{"action": {plannerTasksAction}, plannerTasksAction: {config.PlannerTasksGitHub}, "v": {"0"}}
	if code, body := st.post(t, form, false); code != http.StatusConflict || !strings.Contains(body, "Turn GitHub issues on above, then pick it here.") {
		t.Fatalf("pick with GitHub issues off: %d\n%s", code, body)
	}
	if code, body := st.turn(t, config.SourceGitHub, "on"); code != http.StatusOK {
		t.Fatalf("turn GitHub issues on: %d\n%s", code, body)
	}
	// Locked by the organization: no choice, and a post is refused.
	form.Set("v", version())
	fl.set(&fl.org, levelsOrg, levels.PlannerTasks, levels.Entry{Value: config.PlannerTasksPlanner, Lock: levels.Locked})
	row = plannerTasksRow(t, st.page(t))
	if strings.Contains(row, `name="planner_tasks"`) || !strings.Contains(row, "Set by the workspace, so it can&#39;t be changed here.") {
		t.Fatalf("locked:\n%s", row)
	}
	if code, body := st.post(t, form, false); code != http.StatusConflict || !strings.Contains(plannerTasksRow(t, body), "Nothing was saved") {
		t.Fatalf("pick under a lock: %d\n%s", code, body)
	}
	if v, set := plannerTasksSaved(fl); set {
		t.Fatalf("a refused pick saved %v", v)
	}
	// Not an admin.
	fl.set(&fl.org, levelsOrg, levels.PlannerTasks, levels.Entry{})
	st.setAccess("write")
	if code, body := st.post(t, form, false); code != http.StatusForbidden || !strings.Contains(html.UnescapeString(body), msgSourcesNotAdmin) {
		t.Fatalf("not an admin: %d\n%s", code, body)
	}
	if v, set := plannerTasksSaved(fl); set {
		t.Fatalf("a refused pick saved %v", v)
	}
}

// A repository that isn't on GitHub isn't offered GitHub issues, and they
// never count among the sources that are on.
func TestTaskSourcesNoGitHubIssuesElsewhere(t *testing.T) {
	t.Parallel()
	st := sourcesSite(t)
	var session string
	main := st.app.Router.Src
	st.app.Router.SourceOf = func(string) route.Source { return seenRepo{Source: main, session: &session, ok: true} }
	page := st.page(t)
	fold := sourcesFold(t, page)
	if strings.Contains(fold, `id="source-github"`) || strings.Contains(fold, "GitHub issues") {
		t.Fatalf("GitHub issues offered for a repository elsewhere:\n%s", fold)
	}
	if !strings.Contains(fold, `id="source-builtin"`) {
		t.Fatalf("the other rows are gone:\n%s", fold)
	}
}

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
