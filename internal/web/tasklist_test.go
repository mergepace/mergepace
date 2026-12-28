package web

import (
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
)

// taskPageTest is a signed-in site with Mergepace's list over a fake
// store, on for acme/app, and octo's access set by perm.
type taskPageTest struct {
	t    *testing.T
	srv  *httptest.Server
	app  *Server
	h    *prHost
	c    *http.Client
	list *fakeOwnTasks
}

func newTaskPageTest(t *testing.T, perm string) *taskPageTest {
	t.Helper()
	srv, app, h, c := signedInMergeSite(t)
	f := newFakeOwnTasks()
	gh := route.GitHubIssues{}
	app.Router.TaskSources = []route.TaskSource{gh, &route.Builtin{Store: f, Invalidate: app.Router.Invalidate, Events: app.Events, Others: []route.TaskSource{gh, jiraSource{}}}}
	tp := &taskPageTest{t: t, srv: srv, app: app, h: h, c: c, list: f}
	tp.listOn(true)
	tp.perm(perm)
	seedCards(app, liveData{Repo: "acme/app"}) // the Work board's cards, read before any task below
	return tp
}

func (tp *taskPageTest) perm(p string) {
	tp.h.mu.Lock()
	tp.h.octo = p
	tp.h.mu.Unlock()
	tp.app.permMu.Lock()
	tp.app.perms = nil
	tp.app.permMu.Unlock()
}

func (tp *taskPageTest) listOn(on bool) {
	tp.t.Helper()
	src := settings.Sources{GitHub: true, Builtin: settings.OnlyTrue(on)}
	if _, _, err := tp.app.Settings.Update("acme/app", func(s *settings.Settings) { s.Sources = &src }); err != nil {
		tp.t.Fatal(err)
	}
	tp.app.Router.Invalidate("acme/app")
}

func (tp *taskPageTest) page() string {
	tp.t.Helper()
	return tp.pageAt("/r/acme/app/tasks")
}

func (tp *taskPageTest) pageAt(path string) string {
	tp.t.Helper()
	code, body := get(tp.t, tp.c, tp.srv.URL+path)
	if code != http.StatusOK {
		tp.t.Fatalf("page: %d\n%s", code, body)
	}
	return body
}

// post sends a page form; it answers the code, where it redirects and the
// body.
func (tp *taskPageTest) post(action string, v url.Values, bearer string) (int, string, string) {
	tp.t.Helper()
	req, _ := http.NewRequest(http.MethodPost, tp.srv.URL+"/r/acme/app/tasks/"+action, strings.NewReader(v.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", tp.srv.URL)
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	c := *tp.c
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := c.Do(req)
	if err != nil {
		tp.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header.Get("Location"), string(b)
}

func (tp *taskPageTest) task(ref string) (store.OwnTask, bool) {
	tp.list.mu.Lock()
	defer tp.list.mu.Unlock()
	t, ok := tp.list.tasks[ownKey("acme/app", ref)]
	return t, ok
}

// hostCalls is how many requests the git host's fake has served.
func (tp *taskPageTest) hostCalls() int {
	tp.h.mu.Lock()
	defer tp.h.mu.Unlock()
	return tp.h.total
}

func (tp *taskPageTest) count() int {
	tp.list.mu.Lock()
	defer tp.list.mu.Unlock()
	return len(tp.list.tasks)
}

// A person with write access adds, edits and removes tasks on the page:
// each form posts, then goes back to the list, and each change is
// recorded under their login, as through the API.
func TestTaskListPageAddEditRemove(t *testing.T) {
	t.Parallel()
	tp := newTaskPageTest(t, "write")

	b := tp.page()
	for _, want := range []string{`<a class="button primary ui-act" href="/r/acme/app/tasks?add=1">Add a task</a>`, "Nothing is on the way. Add a task", `aria-label="Repository"`} {
		if !strings.Contains(b, want) {
			t.Fatalf("empty page lacks %q:\n%s", want, b)
		}
	}
	b = tp.pageAt("/r/acme/app/tasks?add=1")
	for _, want := range []string{`<h2 id="add-task-title">Add a task</h2>`, `action="/r/acme/app/tasks/add"`, `<option value="0" selected>Normal</option>`} {
		if !strings.Contains(b, want) {
			t.Fatalf("add form lacks %q:\n%s", want, b)
		}
	}
	// The form starts in its first box and can be left without adding.
	inOrder(t, b, `id="add-task"`, `<input id="add-title" name="title" value="" required autofocus data-focus>`, "Add the task</button>", `<a class="button secondary" href="/r/acme/app/tasks">Cancel</a>`)
	if strings.Contains(b, "?add=1") {
		t.Fatal("Add a task still offered over its own form")
	}

	code, loc, body := tp.post("add", url.Values{"title": {" Fix the login page "}, "paths": {"web/**\napi/login.go\n\n"}, "what": {"The button does nothing."}, "done_when": {"Login works\non phones"}, "priority": {"2"}, "ref": {"LIN-482"}, "url": {"https://linear.app/x/LIN-482"}}, "")
	if code != http.StatusSeeOther || loc != "/r/acme/app/tasks?did=added&task=LIN-482" {
		t.Fatalf("add: %d %q\n%s", code, loc, body)
	}
	got, ok := tp.task("LIN-482")
	if !ok || got.Title != "Fix the login page" || strings.Join(got.Paths, " ") != "web/** api/login.go" || got.What != "The button does nothing." || got.DoneWhen != "Login works\non phones" ||
		got.Priority != 2 || got.URL != "https://linear.app/x/LIN-482" || got.By != "octo" {
		t.Fatalf("saved %+v", got)
	}
	b = tp.pageAt(loc)
	for _, want := range []string{"Task added.", "<strong>Fix the login page</strong>", `href="/r/acme/app/tasks?edit=LIN-482"`, `href="/r/acme/app/tasks?remove=LIN-482#remove-task"`} {
		if !strings.Contains(b, want) {
			t.Fatalf("board lacks %q:\n%s", want, b)
		}
	}
	b = tp.pageAt("/r/acme/app/tasks?edit=LIN-482")
	inOrder(t, b, `id="edit-task"`, `<button type="submit" class="primary">Save</button>`, `<a class="button secondary" href="/r/acme/app/tasks">Cancel</a>`)
	if strings.Contains(b, "?add=1") {
		t.Error("Add a task is offered over an open edit form")
	}
	if !strings.Contains(b, `id="edit-LIN-482-title"`) || !strings.Contains(b, "The button does nothing.</textarea>") || !strings.Contains(b, "Login works\non phones</textarea>") {
		t.Fatalf("edit form:\n%s", b)
	}
	if b := tp.pageAt("/r/acme/app/tasks?remove=LIN-482"); !strings.Contains(b, "Remove “Fix the login page”?") || !strings.Contains(b, `action="/r/acme/app/tasks/remove"`) {
		t.Fatalf("remove ask:\n%s", b)
	}

	// Without a ref, Mergepace makes one; priority left out is 0.
	if code, _, body := tp.post("add", url.Values{"title": {"Second"}}, ""); code != http.StatusSeeOther {
		t.Fatalf("add without a ref: %d\n%s", code, body)
	}
	if tp.count() != 2 {
		t.Fatalf("%d tasks, want 2", tp.count())
	}

	code, loc, body = tp.post("edit", url.Values{"ref": {"LIN-482"}, "title": {"Fix the login page now"}, "paths": {"web/**"}, "what": {"It does too much."}, "done_when": {""}, "priority": {"3"}, "url": {""}}, "")
	if code != http.StatusSeeOther || loc != "/r/acme/app/tasks?did=updated&task=LIN-482" {
		t.Fatalf("edit: %d %q\n%s", code, loc, body)
	}
	if got, _ := tp.task("LIN-482"); got.Title != "Fix the login page now" || len(got.Paths) != 1 || got.What != "It does too much." || got.DoneWhen != "" || got.Priority != 3 || got.URL != "" {
		t.Fatalf("edited %+v", got)
	}
	if b := tp.pageAt(loc); !strings.Contains(b, "Task saved.") || !strings.Contains(b, "Fix the login page now") || !strings.Contains(b, "Urgent · ") {
		t.Fatalf("after the edit:\n%s", b)
	}

	code, loc, _ = tp.post("remove", url.Values{"ref": {"LIN-482"}}, "")
	if code != http.StatusSeeOther || loc != "/r/acme/app/tasks?did=removed" {
		t.Fatalf("remove: %d %q", code, loc)
	}
	if _, ok := tp.task("LIN-482"); ok {
		t.Fatal("removed task still kept")
	}
	if b := tp.pageAt(loc); !strings.Contains(b, "Task removed.") || strings.Contains(b, "Fix the login page") {
		t.Fatalf("after removing:\n%s", b)
	}

	var kinds []string
	for _, e := range taskEvents(tp.app) {
		if e.Agent != "octo" || e.Repo != "acme/app" {
			t.Errorf("event %+v not under octo", e)
		}
		kinds = append(kinds, e.Kind)
	}
	if strings.Join(kinds, " ") != "task_added task_added task_changed task_removed" {
		t.Fatalf("events %v", kinds)
	}
}

// Read access sees the list without forms; its posts, and any key, are
// refused (403) and nothing is saved.
func TestTaskListPageReadOnly(t *testing.T) {
	t.Parallel()
	tp := newTaskPageTest(t, "write")
	if code, _, _ := tp.post("add", url.Values{"title": {"Kept"}, "ref": {"KEEP-1"}}, ""); code != http.StatusSeeOther {
		t.Fatalf("add as a writer: %d", code)
	}
	tp.perm("read")
	b := tp.page()
	if !strings.Contains(b, "<strong>Kept</strong>") || !strings.Contains(b, msgTaskListReadOnly) {
		t.Fatalf("read-only page:\n%s", b)
	}
	for _, form := range []string{"tasks/add", "tasks/edit", "tasks/remove", "Remove Kept?"} {
		if strings.Contains(b, form) {
			t.Fatalf("read-only page has %q", form)
		}
	}
	before := taskEvents(tp.app)
	for action, v := range map[string]url.Values{
		"add":    {"title": {"Sneaky"}},
		"edit":   {"ref": {"KEEP-1"}, "title": {"Changed"}},
		"remove": {"ref": {"KEEP-1"}},
	} {
		if code, _, body := tp.post(action, v, ""); code != http.StatusForbidden || !strings.Contains(body, msgTaskListReadOnly) {
			t.Errorf("%s with read access: %d\n%s", action, code, body)
		}
	}
	tp.perm("write")
	if code, _, body := tp.post("add", url.Values{"title": {"With a key"}}, "mpt_x"); code != http.StatusForbidden || !strings.Contains(body, "/api/v1/tasks") {
		t.Errorf("a key on the page: %d %s", code, body)
	}
	if got, _ := tp.task("KEEP-1"); got.Title != "Kept" || tp.count() != 1 || len(taskEvents(tp.app)) != len(before) {
		t.Fatalf("a refused change saved something: %+v, %d tasks", got, tp.count())
	}
	// A failed access check refuses too (fail closed).
	tp.perm("outage")
	if code, _, _ := tp.post("add", url.Values{"title": {"Unchecked"}}, ""); code == http.StatusSeeOther || tp.count() != 1 {
		t.Fatalf("add with an access check that failed: %d, %d tasks", code, tp.count())
	}
}

// Each refused field says why next to that field, with what was typed
// kept; nothing is saved. A refusal of the whole list says it above.
func TestTaskListPageErrors(t *testing.T) {
	t.Parallel()
	tp := newTaskPageTest(t, "write")
	for name, c := range map[string]struct {
		v     url.Values
		field string
		word  string
		code  int
	}{
		"no title":   {url.Values{"title": {" "}}, "title", "Add a title", http.StatusUnprocessableEntity},
		"long title": {url.Values{"title": {strings.Repeat("t", 201)}}, "title", "200", http.StatusUnprocessableEntity},
		"done-when":  {url.Values{"title": {"x"}, "done_when": {strings.Repeat("d", 10001)}}, "done", "10,000", http.StatusUnprocessableEntity},
		"bad path":   {url.Values{"title": {"x"}, "paths": {"../etc"}}, "paths", "Path 1", http.StatusUnprocessableEntity},
		"priority":   {url.Values{"title": {"x"}, "priority": {"7"}}, "priority", "0 to 3", http.StatusUnprocessableEntity},
		"not number": {url.Values{"title": {"x"}, "priority": {"high"}}, "priority", "0 to 3", http.StatusUnprocessableEntity},
		"bad URL":    {url.Values{"title": {"x"}, "url": {"ftp://x.example/"}}, "url", "http://", http.StatusUnprocessableEntity},
		"GitHub ref": {url.Values{"title": {"x"}, "ref": {"#12"}}, "ref", "GitHub", http.StatusUnprocessableEntity},
		"owned ref":  {url.Values{"title": {"x"}, "ref": {"JIRA-1"}}, "ref", "jira", http.StatusConflict},
	} {
		code, _, body := tp.post("add", c.v, "")
		at := strings.Index(body, `id="add-`+c.field+`-err"`)
		if code != c.code || at < 0 || !strings.Contains(body[at:min(len(body), at+400)], c.word) {
			t.Errorf("%s: %d, want %d with %q next to %s:\n%s", name, code, c.code, c.word, c.field, body)
			continue
		}
		// The cursor is in the field to fix, and in no other.
		if !strings.Contains(body, ` autofocus data-focus aria-invalid="true" aria-describedby="add-`+c.field+`-err"`) || strings.Count(body, "autofocus") != 1 {
			t.Errorf("%s: the form doesn't open at the field to fix:\n%s", name, body)
		}
		if !strings.Contains(body, `id="add-`+c.field) || !strings.Contains(body, `aria-invalid="true"`) {
			t.Errorf("%s: the field isn't marked", name)
		}
		if c.field == "ref" || c.field == "url" {
			if !strings.Contains(body, "<details open>\n    <summary>Your own ID and a link</summary>") {
				t.Errorf("%s: More isn't open", name)
			}
		}
	}
	if tp.count() != 0 || len(taskEvents(tp.app)) != 0 {
		t.Fatalf("refused adds saved %d tasks", tp.count())
	}
	// What was typed is kept.
	_, _, body := tp.post("add", url.Values{"title": {"Keep <this>"}, "priority": {"9"}}, "")
	if !strings.Contains(body, `value="Keep &lt;this&gt;"`) {
		t.Fatalf("typed title not kept (escaped):\n%s", body)
	}

	// An edit refused shows in that task's own form, opened.
	if code, _, _ := tp.post("add", url.Values{"title": {"Edit me"}, "ref": {"E-1"}}, ""); code != http.StatusSeeOther {
		t.Fatal("add")
	}
	code, _, body := tp.post("edit", url.Values{"ref": {"E-1"}, "title": {""}}, "")
	if code != http.StatusUnprocessableEntity || !strings.Contains(body, `id="edit-E-1-title-err"`) || strings.Contains(body, `id="add-title-err"`) {
		t.Fatalf("edit refused: %d\n%s", code, body)
	}
	if got, _ := tp.task("E-1"); got.Title != "Edit me" {
		t.Fatalf("refused edit saved %+v", got)
	}
	// A task that is gone: said above the list.
	for _, action := range []string{"edit", "remove"} {
		code, _, body := tp.post(action, url.Values{"ref": {"GONE-1"}, "title": {"x"}}, "")
		if code != http.StatusNotFound || !strings.Contains(body, html.EscapeString(msgTaskListGone)) {
			t.Errorf("%s of a task that is gone: %d\n%s", action, code, body)
		}
	}
	// The list's own limits: too many changes this minute.
	tp.list.mu.Lock()
	tp.list.changes = store.OwnTaskChangesPerMinute
	tp.list.mu.Unlock()
	code, _, body = tp.post("add", url.Values{"title": {"One too many"}}, "")
	if code != http.StatusTooManyRequests || !strings.Contains(body, "Wait a minute") {
		t.Fatalf("rate: %d\n%s", code, body)
	}
}

// With the list off, the page says where to turn it on, with no forms;
// Up next links to the page only while the list is on.
func TestTaskListPageListOff(t *testing.T) {
	t.Parallel()
	tp := newTaskPageTest(t, "admin")
	tp.listOn(false)
	b := tp.page()
	if !strings.Contains(b, "To add tasks on this page too, turn on <a href=\"/r/acme/app/tasks?open=mylist\">Mergepace's own list</a>.") {
		t.Fatalf("no list-off message:\n%s", b)
	}
	if strings.Contains(b, "tasks/add") || strings.Contains(b, "add=1") {
		t.Fatalf("forms while the list is off:\n%s", b)
	}

	for on, want := range map[bool]bool{true: true, false: false} {
		rec := httptest.NewRecorder()
		tp.app.render(rec, "repo", "live", liveData{Repo: "acme/app", Label: "agent-ready", BuiltinOn: on})
		if got := strings.Contains(rec.Body.String(), `<a href="/r/acme/app/tasks">Mergepace's list</a>`); got != want {
			t.Errorf("Up next with the list on=%v: link shown %v", on, got)
		}
	}
}

// Without a database there's no list: the page says what to set.
func TestTaskListPageNoDatabase(t *testing.T) {
	t.Parallel()
	tp := newTaskPageTest(t, "write")
	tp.app.Router.TaskSources = []route.TaskSource{route.GitHubIssues{}}
	if b := tp.page(); !strings.Contains(b, "DATABASE_URL") || strings.Contains(b, "tasks/add") {
		t.Fatalf("no database:\n%s", b)
	}
	if code, _, _ := tp.post("add", url.Values{"title": {"x"}}, ""); code != http.StatusServiceUnavailable {
		t.Fatalf("add without a database: %d", code)
	}
}

// The page a press comes back to shows the list as it is now, though the
// cards were read before it (#838): a task added is there, a moved one is
// in its new place, a saved one has its new title, a removed one is gone,
// and none of it reads the git host.
func TestTaskListPressShowsListAtOnce(t *testing.T) {
	t.Parallel()
	tp := newTaskPageTest(t, "write")
	for _, ref := range []string{"mp-a", "mp-b"} {
		if code, _, body := tp.post("add", url.Values{"ref": {ref}, "title": {"Task " + ref}}, ""); code != http.StatusSeeOther {
			t.Fatalf("add %s: %d\n%s", ref, code, body)
		}
	}
	// The page is drawn from cards read before the press, as when the
	// page comes back before the read behind it is in: they are put back
	// each time, with the two tasks in the order a first read gave them.
	page := func(loc string) string {
		tp.t.Helper()
		settleBackground(tp.t, tp.app)
		seedCards(tp.app, liveData{Repo: "acme/app", Queue: []route.Queued{
			{Task: route.Task{Ref: "mp-a", Title: "Task mp-a", SourceName: config.SourceBuiltin}},
			{Task: route.Task{Ref: "mp-b", Title: "Task mp-b", SourceName: config.SourceBuiltin}}}})
		c := &tp.app.live
		c.Mu.Lock()
		c.SlotLocked("acme/app").At = time.Now().Add(-time.Minute) // before the press
		c.Mu.Unlock()
		return tp.pageAt(loc)
	}
	order := func(b string, first, second string) bool {
		i, j := strings.Index(b, first), strings.Index(b, second)
		return i >= 0 && j >= 0 && i < j
	}

	_, loc, _ := tp.post("add", url.Values{"ref": {"mp-c"}, "title": {"Task mp-c"}}, "")
	if b := page(loc); !strings.Contains(b, "Task mp-c") {
		t.Fatalf("after Add, the new task isn't on the page:\n%s", b)
	}
	page("/r/acme/app/tasks")
	_, loc, _ = tp.post("edit", url.Values{"ref": {"mp-b"}, "move": {"up"}, "back": {"work"}}, "")
	if b := page(loc); !order(b, "Task mp-b", "Task mp-a") {
		t.Fatalf("after Move up, mp-b isn't before mp-a:\n%s", b)
	}
	_, loc, _ = tp.post("edit", url.Values{"ref": {"mp-a"}, "title": {"Task mp-a renamed"}, "priority": {"0"}}, "")
	if b := page(loc); !strings.Contains(b, "Task mp-a renamed") {
		t.Fatalf("after Save, the new title isn't on the page:\n%s", b)
	}
	_, loc, _ = tp.post("remove", url.Values{"ref": {"mp-b"}}, "")
	if b := page(loc); strings.Contains(b, "Task mp-b") {
		t.Fatalf("after Remove, the task is still on the page:\n%s", b)
	}
}

// The page after a press asks the git host for nothing: it draws the kept
// cards and the saved list (#838).
func TestTaskListPressPageReadsNoHost(t *testing.T) {
	t.Parallel()
	tp := newTaskPageTest(t, "write")
	tp.post("add", url.Values{"ref": {"mp-a"}, "title": {"Task mp-a"}}, "")
	tp.page() // the viewer is known before the count starts
	settleBackground(t, tp.app)
	before := tp.hostCalls()
	for _, did := range []string{"added", "updated", "removed"} {
		tp.pageAt("/r/acme/app/tasks?did=" + did)
	}
	if n := tp.hostCalls() - before; n != 0 {
		t.Fatalf("the page after a press made %d reads of the git host, want 0", n)
	}
}

// ownQueueNow shows the list's own tasks as the list has them: gone,
// renamed or moved, and no other source's task touched.
func TestOwnQueueNow(t *testing.T) {
	t.Parallel()
	q := func(ref, src string, prio int) route.Queued {
		return route.Queued{Task: route.Task{Ref: ref, Title: "old " + ref, SourceName: src, Priority: prio}}
	}
	queue := []route.Queued{q("mp-a", config.SourceBuiltin, 0), q("#7", "github", 0), q("mp-b", config.SourceBuiltin, 0), q("mp-gone", config.SourceBuiltin, 0)}
	own := []ownTaskRow{{Ref: "mp-a", Title: "new a"}, {Ref: "mp-b", Title: "new b", Priority: 1}}
	got := ownQueueNow(queue, own, true, route.Turn{})
	var refs, titles []string
	for _, x := range got {
		refs, titles = append(refs, x.Ref), append(titles, x.Title)
	}
	if strings.Join(refs, " ") != "mp-b mp-a #7" || strings.Join(titles, "|") != "new b|new a|old #7" {
		t.Fatalf("got %v %v", refs, titles)
	}
	if len(queue) != 4 || queue[0].Title != "old mp-a" {
		t.Fatal("the queue was changed")
	}
	// A list longer than the page's cap leaves nothing out.
	if got := ownQueueNow(queue, own, false, route.Turn{}); len(got) != 4 {
		t.Fatalf("with a partial list, %d cards, want 4", len(got))
	}
}

// Turning on Mergepace's own list in its panel has Work's head asked for
// again, which then offers Add a task.
func TestOwnListOnShowsAddATask(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	p.app.Router.TaskSources = []route.TaskSource{route.GitHubIssues{}, &route.Builtin{Store: newFakeOwnTasks(), Invalidate: p.app.Router.Invalidate}}
	form := panelForm(p.open("mylist"))
	form.Set("sources.builtin", "on")
	_, head, body := p.hx(http.MethodPost, "/r/acme/app/panel/mylist", form)
	if head.Get("HX-Trigger") != "mp:tasklist" || !strings.Contains(body, "Saved: ") {
		t.Fatalf("HX-Trigger %q\n%s", head.Get("HX-Trigger"), body)
	}
	_, page := get(t, p.c, p.srv.URL+"/r/acme/app/tasks")
	inOrder(t, page, `<div id="work-head" hx-get="/r/acme/app/tasks" hx-trigger="mp:tasklist from:body"`, ">Add a task</a>", "</header></div>")
}
