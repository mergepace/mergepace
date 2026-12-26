package web

import (
	"context"
	"errors"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/taskform"
)

// renameIssues are five open renames in internal/web (rule 26's group)
// and one other task.
const renameIssues = `[
{"number":50,"title":"Rename the report helpers","body":"Paths: internal/web/a.go\n\nDone when: the helpers are renamed","author_association":"MEMBER"},
{"number":51,"title":"Rename the board helpers","body":"Paths: internal/web/b.go","author_association":"MEMBER"},
{"number":52,"title":"Rename the rules helpers","body":"Paths: internal/web/c.go","author_association":"MEMBER"},
{"number":53,"title":"Rename the setup helpers","body":"Paths: internal/web/d.go","author_association":"MEMBER"},
{"number":54,"title":"Rename the team helpers","body":"Paths: internal/web/e.go","author_association":"MEMBER"},
{"number":55,"title":"Add a page","body":"Paths: docs/x.md","author_association":"MEMBER"}]`

// madeBook is a MadeTaskStore in memory.
type madeBook struct {
	mu     sync.Mutex
	rows   []store.MadeTask
	closed map[string]string // own ref → by
	opened []string
}

func (b *madeBook) SaveMadeTask(_ context.Context, m store.MadeTask) (int64, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	m.ID = int64(len(b.rows) + 1)
	b.rows = append(b.rows, m)
	return m.ID, nil
}

func (b *madeBook) MadeTasksSince(_ context.Context, _ string, since time.Time) ([]store.MadeTask, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(b.rows), func(m store.MadeTask) bool { return m.MadeAt.Before(since) }), nil
}

func (b *madeBook) MadeTasksSetAside(context.Context, string) ([]store.MadeTask, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []store.MadeTask
	for _, m := range b.rows {
		if m.UndoneAt.IsZero() && slices.ContainsFunc(m.Olds, func(o store.MadeOld) bool { return o.How == store.MadeSetAside }) {
			out = append(out, m)
		}
	}
	return out, nil
}

func (b *madeBook) MadeTaskSetAside(ctx context.Context, repo string) (map[string]string, error) {
	list, _ := b.MadeTasksSetAside(ctx, repo)
	out := map[string]string{}
	for _, m := range list {
		for _, o := range m.Olds {
			if o.How == store.MadeSetAside {
				out[o.Ref] = m.Ref
			}
		}
	}
	return out, nil
}

func (b *madeBook) UndoMadeTask(_ context.Context, _ string, id int64, now time.Time) (store.MadeTask, bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for i, m := range b.rows {
		if m.ID == id && m.UndoneAt.IsZero() && now.Sub(m.MadeAt) < store.MadeTaskUndoFor {
			b.rows[i].UndoneAt = now
			return b.rows[i], true, nil
		}
	}
	return store.MadeTask{}, false, nil
}

func (b *madeBook) CloseJoinedOwnTasks(_ context.Context, _ string, refs []string, by string, _ time.Time) ([]string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed == nil {
		b.closed = map[string]string{}
	}
	for _, r := range refs {
		b.closed[r] = by
	}
	return refs, nil
}

func (b *madeBook) ReopenJoinedOwnTasks(_ context.Context, _ string, refs []string, by string, _ time.Time) ([]string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.opened = append(b.opened, refs...)
	return refs, nil
}

func (b *madeBook) saved() []store.MadeTask {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.rows)
}

// joinIssueBook is an issue writer that keeps what it was asked to write.
type joinIssueBook struct {
	mu       sync.Mutex
	calls    []string
	closeErr error // CloseIssue answers this, when set
}

func (j *joinIssueBook) note(s string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.calls = append(j.calls, s)
}

func (j *joinIssueBook) wrote() []string {
	j.mu.Lock()
	defer j.mu.Unlock()
	return slices.Clone(j.calls)
}

func (j *joinIssueBook) FindIssue(context.Context, string, string, string) (int, bool, string, error) {
	return 0, false, "", nil
}
func (j *joinIssueBook) CreateIssue(context.Context, string, string, string, string) (int, error) {
	return 0, nil
}
func (j *joinIssueBook) EditIssue(context.Context, string, string, int, string, bool) error {
	return nil
}
func (j *joinIssueBook) OpenIssue(_ context.Context, _, _, title, body string, labels []string) (int, error) {
	j.note("open " + title + " [" + strings.Join(labels, ",") + "] " + body)
	return 81, nil
}
func (j *joinIssueBook) AddComment(_ context.Context, _, _ string, n int, body string) error {
	j.note("comment #" + strconv.Itoa(n) + " " + body)
	return nil
}
func (j *joinIssueBook) CloseIssue(_ context.Context, _, _ string, n int) error {
	if j.closeErr != nil {
		return j.closeErr
	}
	j.note("close #" + strconv.Itoa(n))
	return nil
}
func (j *joinIssueBook) ReopenIssue(_ context.Context, _, _ string, n int) error {
	j.note("reopen #" + strconv.Itoa(n))
	return nil
}

// ownBook is an own task list in memory.
type ownBook struct {
	mu   sync.Mutex
	open map[string]store.OwnTask
}

func (o *ownBook) PutOwnTask(_ context.Context, t store.OwnTask, _ store.OwnTaskPut, _ time.Time) (string, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.open[t.Ref] = t
	return store.OwnTaskAdded, nil
}

func (o *ownBook) RemoveOwnTask(_ context.Context, _, ref string, _ time.Time) (store.OwnTask, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	t, ok := o.open[ref]
	if !ok {
		return store.OwnTask{}, store.ErrOwnTaskNotFound
	}
	delete(o.open, ref)
	return t, nil
}

func (o *ownBook) DoneOwnTask(context.Context, string, string, string, time.Time) (store.OwnTask, bool, error) {
	return store.OwnTask{}, false, nil
}

func (o *ownBook) OpenOwnTasks(context.Context, string, int) ([]store.OwnTask, error) {
	return nil, nil
}

func (o *ownBook) tasks() map[string]store.OwnTask {
	o.mu.Lock()
	defer o.mu.Unlock()
	out := map[string]store.OwnTask{}
	for k, v := range o.open {
		out[k] = v
	}
	return out
}

// makeTaskSite is a signed-in site (permission perm) whose tasks are
// renameIssues, with a made-task store, an own list and, when issues,
// an issue writer; the router's list is read once, as a visit would.
func makeTaskSite(t *testing.T, perm string, issues bool) (*httptest.Server, *Server, *http.Client, *madeBook, *joinIssueBook, *ownBook) {
	t.Helper()
	srv, app, c, _ := taskSite(t, perm, renameIssues, config.Default().Ideas)
	made := &madeBook{}
	own := &ownBook{open: map[string]store.OwnTask{}}
	app.MadeTasks = made
	app.Router.Joined = made
	app.Router.TaskSources = []route.TaskSource{route.GitHubIssues{}, &route.Builtin{Store: own}}
	var iw *joinIssueBook
	if issues {
		iw = &joinIssueBook{}
		app.StatusIssues = iw
	}
	if _, err := app.Router.Queue(context.Background(), "acme/app"); err != nil {
		t.Fatal(err)
	}
	return srv, app, c, made, iw, own
}

func makeTaskGet(t *testing.T, c *http.Client, srv *httptest.Server, path string) (int, string) {
	t.Helper()
	resp, err := c.Get(srv.URL + path)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, html.UnescapeString(string(b))
}

func makeTaskPost(t *testing.T, c *http.Client, srv *httptest.Server, path string, form url.Values) (int, string, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, srv.URL+path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", srv.URL)
	c2 := *c
	c2.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := c2.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header.Get("Location"), html.UnescapeString(string(b))
}

var renameRefs = []string{"#50", "#51", "#52", "#53", "#54"}

const makeTaskURL = "/r/acme/app/report/make-task?folder=internal%2Fweb&kind=renames"

func makeTaskForm(refs ...string) url.Values {
	return url.Values{"folder": {"internal/web"}, "kind": {"renames"}, "task": refs}
}

// #34: the button's page shows the draft (title, Paths joined, Done when,
// the old tasks ticked) and one Make the task button for a person with
// write access; nothing is saved or written before it is pressed.
func TestMakeTaskConfirmPage(t *testing.T) {
	t.Parallel()
	srv, _, c, made, iw, own := makeTaskSite(t, "write", true)
	code, body := makeTaskGet(t, c, srv, makeTaskURL)
	if code != http.StatusOK {
		t.Fatalf("status %d: %s", code, body)
	}
	for _, want := range []string{"Do the 5 renames in internal/web as one task", "internal/web/a.go", "internal/web/e.go",
		"#50: the helpers are renamed", `value="#54" checked`, "Make the task", "GitHub issue with the label agent-ready"} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if strings.Contains(body, `value="#55"`) {
		t.Error("the task outside the group is listed")
	}
	// The review of #76: each path on its own line in the shared fold, and
	// each ticked task on its own line with a ref that doesn't break.
	if !strings.Contains(body, `<details class="working-details"><summary>Paths (5)</summary><span class="path">internal/web/a.go</span>`) {
		t.Error("the paths are not in the shared working-details fold")
	}
	if !regexp.MustCompile(`<p><label><input type="checkbox" name="task" value="#50"[^>]*> <a class="pill" href="[^"]*"[^>]*>#50</a> [^<]*</label></p>`).MatchString(body) {
		t.Error("a ticked task is not on its own line with its ref kept whole")
	}
	// The markup alone doesn't keep the ref whole on a phone: the shared
	// rule in app.css does (the label is a flex row there and .pill wraps).
	if css, err := os.ReadFile("static/app.css"); err != nil {
		t.Fatal(err)
	} else if !regexp.MustCompile(`(?m)^label > \.pill \{[^}]*flex: none;[^}]*white-space: nowrap;[^}]*\}`).Match(css) {
		t.Error("app.css lacks the shared rule that keeps a ref chip in a tick label from shrinking or breaking")
	}
	if len(made.saved()) != 0 || len(iw.wrote()) != 0 || len(own.tasks()) != 0 {
		t.Fatal("something was saved before Make the task")
	}
	// Another group, or one no longer suggested: nothing to join.
	if _, body := makeTaskGet(t, c, srv, "/r/acme/app/report/make-task?folder=docs&kind=renames"); !strings.Contains(body, msgMakeTaskGone) {
		t.Errorf("a group not suggested: %s", body)
	}
}

// #34: without write access the page has no button, and a post is refused
// with nothing written.
func TestMakeTaskNeedsWrite(t *testing.T) {
	t.Parallel()
	srv, _, c, made, iw, _ := makeTaskSite(t, "read", true)
	_, body := makeTaskGet(t, c, srv, makeTaskURL)
	if strings.Contains(body, "Make the task</button>") || !strings.Contains(body, "Only people with write access") {
		t.Fatalf("a reader's page: %s", body)
	}
	code, _, _ := makeTaskPost(t, c, srv, "/r/acme/app/report/make-task", makeTaskForm(renameRefs...))
	if code != http.StatusForbidden || len(made.saved()) != 0 || len(iw.wrote()) != 0 {
		t.Fatalf("a reader's post: %d, saved %v, wrote %v", code, made.saved(), iw.wrote())
	}
}

// #34: where Mergepace writes issues, the new task is an issue with the
// task label and the old issues get a comment and close; Undo within 7
// days closes the new one and reopens the old ones.
func TestMakeTaskIssues(t *testing.T) {
	t.Parallel()
	srv, app, c, made, iw, _ := makeTaskSite(t, "write", true)
	// One unticked: it is left as it is.
	code, loc, body := makeTaskPost(t, c, srv, "/r/acme/app/report/make-task", makeTaskForm("#50", "#51", "#52", "#53"))
	if code != http.StatusSeeOther || !strings.Contains(loc, "/r/acme/app/report") {
		t.Fatalf("post: %d %s %s", code, loc, body)
	}
	w := iw.wrote()
	if len(w) == 0 || !strings.HasPrefix(w[0], "open Do the 5 renames in internal/web as one task [agent-ready]") ||
		!strings.Contains(w[0], "\nPaths: internal/web/a.go, internal/web/b.go") || !strings.Contains(w[0], "- [ ] #50: the helpers are renamed") {
		t.Fatalf("the new issue: %q", w)
	}
	for _, n := range []string{"#50", "#51", "#52", "#53"} {
		if !slices.Contains(w, "close "+n) || !slices.ContainsFunc(w, func(s string) bool { return strings.HasPrefix(s, "comment "+n+" Joined into #81") }) {
			t.Errorf("%s not commented on and closed: %q", n, w)
		}
	}
	if slices.ContainsFunc(w, func(s string) bool { return strings.Contains(s, "#54") && !strings.HasPrefix(s, "open ") }) {
		t.Errorf("the unticked #54 was written: %q", w)
	}
	rows := made.saved()
	if len(rows) != 1 || rows[0].Ref != "#81" || len(rows[0].Olds) != 4 || rows[0].Olds[0].How != store.MadeClosedIssue || rows[0].By != "octo" {
		t.Fatalf("saved: %+v", rows)
	}
	// The Report says so, with Undo.
	if v := reportFor(t, srv, app, c); len(v.Made) != 1 || v.Made[0].Text != "Made #81 from 4 tasks" || !v.Made[0].CanUndo ||
		v.Made[0].Undo != "/r/acme/app/report/make-task/undo" {
		t.Errorf("the Report's made line: %+v", v.Made)
	}
	// Undo: the new issue closes with a comment, the old ones reopen.
	code, _, body = makeTaskPost(t, c, srv, "/r/acme/app/report/make-task/undo", url.Values{"id": {"1"}})
	if code != http.StatusSeeOther {
		t.Fatalf("undo: %d %s", code, body)
	}
	w = iw.wrote()
	for _, want := range []string{"close #81", "reopen #50", "reopen #53"} {
		if !slices.Contains(w, want) {
			t.Errorf("undo didn't %q: %q", want, w)
		}
	}
	if !slices.ContainsFunc(w, func(s string) bool { return strings.HasPrefix(s, "comment #81 Undone") }) {
		t.Errorf("the new issue got no comment on Undo: %q", w)
	}
	// Once undone, Undo isn't offered again.
	if code, _, _ := makeTaskPost(t, c, srv, "/r/acme/app/report/make-task/undo", url.Values{"id": {"1"}}); code != http.StatusConflict {
		t.Errorf("second undo: %d", code)
	}
}

// #93: when GitHub won't close the new issue on Undo, the old tasks still
// come back and the page names the issue that is still open.
func TestMakeTaskUndoNewIssueStaysOpen(t *testing.T) {
	t.Parallel()
	srv, _, c, _, iw, _ := makeTaskSite(t, "write", true)
	if code, _, body := makeTaskPost(t, c, srv, "/r/acme/app/report/make-task", makeTaskForm("#50", "#51", "#52", "#53")); code != http.StatusSeeOther {
		t.Fatalf("post: %d %s", code, body)
	}
	iw.mu.Lock()
	iw.closeErr = errors.New("github down")
	iw.mu.Unlock()
	code, _, body := makeTaskPost(t, c, srv, "/r/acme/app/report/make-task/undo", url.Values{"id": {"1"}})
	if code != http.StatusBadGateway || !strings.Contains(body, "#81") || !strings.Contains(body, "can still be handed out") {
		t.Fatalf("undo: %d %s", code, body)
	}
	w := iw.wrote()
	if !slices.Contains(w, "reopen #50") || slices.Contains(w, "close #81") {
		t.Errorf("old tasks must reopen and #81 not close: %q", w)
	}
}

// reportFor is the Report's "What to change" as withMakeTask leaves it for
// the person signed in on c.
func reportFor(t *testing.T, srv *httptest.Server, app *Server, c *http.Client) *reportStatsView {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, srv.URL+"/r/acme/app/report", nil)
	u, _ := url.Parse(srv.URL)
	for _, ck := range c.Jar.Cookies(u) {
		req.AddCookie(ck)
	}
	v := &reportStatsView{Suggestions: []reportSuggestion{{orgSuggestion: orgSuggestion{id: "one_file_tasks",
		Sentence: "5 tasks are renames in internal/web: each costs an agent run.", Details: []string{"Folder: internal/web"}}}}}
	app.withMakeTask(req, "acme/app", v)
	return v
}

// #34: past 7 days Undo is refused and nothing is written.
func TestMakeTaskUndoAfterAWeek(t *testing.T) {
	t.Parallel()
	srv, app, c, made, iw, _ := makeTaskSite(t, "write", true)
	t0 := app.Now()
	made.rows = []store.MadeTask{{ID: 1, Repo: "acme/app", Ref: "#81", Title: "x", MadeAt: t0.Add(-store.MadeTaskUndoFor - time.Minute),
		Olds: []store.MadeOld{{Ref: "#50", How: store.MadeClosedIssue}}}}
	if code, _, _ := makeTaskPost(t, c, srv, "/r/acme/app/report/make-task/undo", url.Values{"id": {"1"}}); code != http.StatusConflict || len(iw.wrote()) != 0 {
		t.Fatalf("undo after 7 days: %d, wrote %q", code, iw.wrote())
	}
}

// #34: where Mergepace may not write issues, the new task goes on its own
// list (the page says so), the old issues are set aside, never handed
// out, and one Needs you item lists them; Undo removes the new task and
// releases them.
func TestMakeTaskSetAside(t *testing.T) {
	t.Parallel()
	srv, app, c, made, _, own := makeTaskSite(t, "write", false)
	_, body := makeTaskGet(t, c, srv, makeTaskURL)
	if !strings.Contains(body, "It goes on Mergepace's own task list.") || !strings.Contains(body, `turn it on in <a href="/r/acme/app/rules?open=tasks#more-tasks">Rules`) {
		t.Errorf("the page doesn't say where the task goes: %s", body)
	}
	code, _, body := makeTaskPost(t, c, srv, "/r/acme/app/report/make-task", makeTaskForm(renameRefs...))
	if code != http.StatusSeeOther {
		t.Fatalf("post: %d %s", code, body)
	}
	tasks := own.tasks()
	if len(tasks) != 1 {
		t.Fatalf("own tasks: %+v", tasks)
	}
	var newRef string
	for ref, task := range tasks {
		newRef = ref
		if task.Title != "Do the 5 renames in internal/web as one task" || len(task.Paths) != 5 || !strings.Contains(task.DoneWhen, "#50: the helpers are renamed") {
			t.Errorf("the new task: %+v", task)
		}
	}
	rows := made.saved()
	if len(rows) != 1 || rows[0].Ref != newRef || len(rows[0].Olds) != 5 || slices.ContainsFunc(rows[0].Olds, func(o store.MadeOld) bool { return o.How != store.MadeSetAside }) {
		t.Fatalf("saved: %+v", rows)
	}
	// None of them is handed out.
	res, err := app.Router.Next(context.Background(), "acme/app", "builder-1")
	if err != nil || res.Task == nil || res.Task.Ref != "#55" {
		t.Fatalf("handed out %+v, %v; want #55, the renames set aside", res.Task, err)
	}
	// One Needs you item lists them.
	_, body = get(t, c, srv.URL+"/r/acme/app/live")
	body = html.UnescapeString(body)
	if !strings.Contains(body, "Close these 5 issues on GitHub: they're joined into "+newRef+".") || !strings.Contains(body, "#52 “Rename the rules helpers”") {
		t.Errorf("Needs you lacks the joined issues: %s", body)
	}
	// Undo: the new task goes, the old ones are handed out again.
	if code, _, body := makeTaskPost(t, c, srv, "/r/acme/app/report/make-task/undo", url.Values{"id": {"1"}}); code != http.StatusSeeOther {
		t.Fatalf("undo: %d %s", code, body)
	}
	if len(own.tasks()) != 0 {
		t.Errorf("the new task is still on the list: %+v", own.tasks())
	}
	res, err = app.Router.Next(context.Background(), "acme/app", "builder-2")
	if err != nil || res.Task == nil || res.Task.Ref != "#50" {
		t.Fatalf("after undo handed out %+v, %v; want #50", res.Task, err)
	}
}

// #34: an htmx press goes to the Report with HX-Redirect, and a refusal
// is drawn in the page's block.
func TestMakeTaskHX(t *testing.T) {
	t.Parallel()
	srv, _, c, _, _, _ := makeTaskSite(t, "write", true)
	press := func(form url.Values) (*http.Response, string) {
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/r/acme/app/report/make-task", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", srv.URL)
		req.Header.Set("HX-Request", "true")
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp, html.UnescapeString(string(b))
	}
	if resp, body := press(makeTaskForm("#50")); resp.StatusCode != http.StatusOK || !strings.Contains(body, `id="make-task"`) || !strings.Contains(body, msgMakeTaskTooFew) || strings.Contains(body, "<html") {
		t.Fatalf("refused press: %d %s", resp.StatusCode, body)
	}
	if resp, _ := press(makeTaskForm(renameRefs...)); resp.StatusCode != http.StatusOK || resp.Header.Get("HX-Redirect") != "/r/acme/app/report?made=1&open=rp7#made" {
		t.Fatalf("press: %d %q", resp.StatusCode, resp.Header.Get("HX-Redirect"))
	}
}

// #34: a press with fewer than two ticked changes nothing.
func TestMakeTaskTooFew(t *testing.T) {
	t.Parallel()
	srv, _, c, made, iw, _ := makeTaskSite(t, "write", true)
	code, _, body := makeTaskPost(t, c, srv, "/r/acme/app/report/make-task", makeTaskForm("#50"))
	if code != http.StatusBadRequest || !strings.Contains(body, msgMakeTaskTooFew) || len(made.saved()) != 0 || len(iw.wrote()) != 0 {
		t.Fatalf("one ticked: %d, saved %v, wrote %v", code, made.saved(), iw.wrote())
	}
}

// #34: the Report's rule 26 suggestion gets the button only for a person
// with write access; others see the advice without it.
func TestMakeTaskButtonOnTheReport(t *testing.T) {
	t.Parallel()
	for perm, want := range map[string]string{"write": "/r/acme/app" + makeTaskPath + "?folder=internal%2Fweb&kind=renames", "read": ""} {
		srv, app, c, _, _, _ := makeTaskSite(t, perm, true)
		v := reportFor(t, srv, app, c)
		if got := v.Suggestions[0].MakeTask; got != want {
			t.Errorf("%s: button %q, want %q", perm, got, want)
		}
	}
}

// #616: the issue Make the task opens is handed out, as approved by the
// person who pressed it. When that can't be saved the page says so and the
// old tasks stay open.
func TestMakeTaskIssueIsHandedOut(t *testing.T) {
	t.Parallel()
	srv, app, c, made, iw, _ := makeTaskSite(t, "write", true)
	texts := &acceptTexts{rows: map[string]route.TaskText{}}
	app.Router.TaskTexts = failTexts{texts}
	code, _, body := makeTaskPost(t, c, srv, "/r/acme/app/report/make-task", makeTaskForm("#50", "#51"))
	if code != http.StatusServiceUnavailable || !strings.Contains(body, "The new task #81 is opened, but Mergepace couldn't save that you approved it") {
		t.Fatalf("not saved: %d %s", code, body)
	}
	if w := iw.wrote(); len(w) != 1 || len(made.saved()) != 0 {
		t.Fatalf("wrote %q after the approval failed", w)
	}
	app.Router.TaskTexts = texts
	if code, _, body = makeTaskPost(t, c, srv, "/r/acme/app/report/make-task", makeTaskForm("#50", "#51")); code != http.StatusSeeOther {
		t.Fatalf("post: %d %s", code, body)
	}
	_, text, _ := strings.Cut(iw.wrote()[1], "[agent-ready] ")
	if !handedOut(t, texts, 81, text) {
		t.Errorf("#81 is not a task:\n%s", text)
	}
}

// The new issue is a task in the one layout, and an old task's Done when
// line that mentions Paths never becomes the task's files.
func TestMakeTaskBodyIsTheOneLayout(t *testing.T) {
	t.Parallel()
	v := &makeTaskView{Title: "Do the renames", Kind: "renames", Folder: "internal/web", Paths: []string{"internal/web/a.go", "internal/web/b.go"},
		DoneWhen: []string{"#50: the helpers are renamed", "#51: Paths: /etc/passwd"}}
	b := makeTaskBody(v, []string{"#50", "#51"}, "someone")
	form := taskform.Read(b)
	if got := strings.Join(form.PathNames(), ","); got != "internal/web/a.go,internal/web/b.go" {
		t.Errorf("files read as %q:\n%s", got, b)
	}
	if len(form.DoneWhen) != 3 || !strings.Contains(form.DoneWhen[0], "#50: the helpers are renamed") {
		t.Errorf("Done when read as %q:\n%s", form.DoneWhen, b)
	}
}
