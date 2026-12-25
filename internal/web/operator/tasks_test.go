package operator

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	op "github.com/mergepace/mergepace/internal/operator"
	"github.com/mergepace/mergepace/internal/store"
)

func (f *fake) OperatorCaseAct(_ context.Context, id int64, what string) (store.OperatorAct, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.actsDown {
		return store.OperatorAct{}, false, errDown
	}
	for i := len(f.acts) - 1; i >= 0; i-- {
		if a := f.acts[i]; a.Case == id && a.What == what {
			return a, true, nil
		}
	}
	return store.OperatorAct{}, false, nil
}

// The base fake keeps no case's task, so its cases link to their issue
// by the log line only; keptTasks keeps them.
func (f *fake) SaveOperatorCaseTask(context.Context, int64, int, time.Time) error { return nil }

func (f *fake) OperatorCaseTask(context.Context, int64) (int, error) { return 0, nil }

// keptTasks is fake with each case's task kept in a row of its own, and
// either save failing on demand.
type keptTasks struct {
	*fake
	mu       sync.Mutex
	tasks    map[int64]int
	keepDown bool // SaveOperatorCaseTask fails
	logDown  bool // LogOperatorAct fails
}

func (k *keptTasks) SaveOperatorCaseTask(_ context.Context, id int64, n int, _ time.Time) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.keepDown {
		return errDown
	}
	if _, ok := k.tasks[id]; !ok {
		k.tasks[id] = n
	}
	return nil
}

func (k *keptTasks) OperatorCaseTask(_ context.Context, id int64) (int, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.tasks[id], nil
}

func (k *keptTasks) LogOperatorAct(ctx context.Context, a store.OperatorAct) (int64, error) {
	k.mu.Lock()
	down := k.logDown
	k.mu.Unlock()
	if down {
		return 0, errDown
	}
	return k.fake.LogOperatorAct(ctx, a)
}

func (f *fake) ClaimEventOnce(_ context.Context, repo, key string, _ time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.once == nil {
		f.once = map[string]bool{}
	}
	k := strings.ToLower(repo) + " " + key
	if f.once[k] {
		return false, nil
	}
	f.once[k] = true
	return true, nil
}

func (f *fake) ForgetEventOnce(_ context.Context, repo, key string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.once, strings.ToLower(repo)+" "+key)
	return nil
}

// taskText is what a person reads of a report's Make it a Mergepace task
// part.
func taskText(tv *TaskView) string {
	var b strings.Builder
	switch {
	case tv.Issue > 0:
		fmt.Fprintf(&b, "task: Mergepace task #%d at %s\n", tv.Issue, tv.URL)
	case tv.Unread:
		b.WriteString("task: unread\n")
	case tv.SignedOut:
		b.WriteString("task: sign in\n")
	default:
		fmt.Fprintf(&b, "task: %s | button\n", tv.Where())
	}
	if tv.Title != "" || tv.Body != "" {
		fmt.Fprintf(&b, "task draft: %s / %s\n", tv.Title, tv.Body)
	}
	for _, l := range tv.Leaks {
		b.WriteString("take out: " + l + "\n")
	}
	return b.String()
}

// issues is a code host's issues in the server's own repository, and
// whether it is public.
type issues struct {
	mu       sync.Mutex
	opened   []string // "title / body"
	approved []string
	public   bool
	down     bool // opening fails
	later    []func()
}

func (is *issues) tasks() *Tasks {
	return &Tasks{
		Repo: "mp/problems",
		Open: func(_ context.Context, title, body string) (int, error) {
			is.mu.Lock()
			defer is.mu.Unlock()
			if is.down {
				return 0, errors.New("host down")
			}
			is.opened = append(is.opened, title+" / "+body)
			return 100 + len(is.opened), nil
		},
		Approve: func(_ context.Context, n int, body, by string) error {
			is.mu.Lock()
			defer is.mu.Unlock()
			is.approved = append(is.approved, fmt.Sprint(n, " ", by, " ", body))
			return nil
		},
		Public: func(context.Context) (bool, error) {
			is.mu.Lock()
			defer is.mu.Unlock()
			return is.public, nil
		},
		URL: func(n int) string { return fmt.Sprintf("https://host.example/mp/problems/issues/%d", n) },
		// The background read waits until the test runs it (readBehind).
		Go: func(_ string, f func()) {
			is.mu.Lock()
			defer is.mu.Unlock()
			is.later = append(is.later, f)
		},
	}
}

// readBehind runs the reads the pages started behind.
func (is *issues) readBehind() {
	is.mu.Lock()
	later := is.later
	is.later = nil
	is.mu.Unlock()
	for _, f := range later {
		f()
	}
}

func (is *issues) openedNow() []string {
	is.mu.Lock()
	defer is.mu.Unlock()
	return slices.Clone(is.opened)
}

// taskSite is site with tasks going to t (nil: no repository for them).
func taskSite(t *testing.T, f *fake, login string, tasks *Tasks) string {
	t.Helper()
	return siteWith(t, f, true, login, func(d *Deps) {
		if tasks != nil {
			d.Tasks = func() *Tasks { return tasks }
		}
	}).URL
}

// Without a repository for tasks a report's case has no button; with one
// it says where the issue goes, and that it is public until a read behind
// the page says it isn't (#866). A case that is no report has none.
func TestTaskButtonSaysWhetherTheRepositoryIsPublic(t *testing.T) {
	t.Parallel()
	_, _, body := do(t, "GET", taskSite(t, withReports(), "me", nil)+"/admin/case/3", nil)
	if strings.Contains(body, "task:") {
		t.Errorf("no repository, yet a task part:\n%s", body)
	}
	is := &issues{public: false}
	s := taskSite(t, withReports(), "me", is.tasks())
	// The page doesn't wait for the code host: it isn't read yet, so it
	// says public.
	_, _, body = do(t, "GET", s+"/admin/case/3", nil)
	if !strings.Contains(body, "task: The issue goes to mp/problems, which is public: anyone can read it. | button") {
		t.Errorf("before the read:\n%s", body)
	}
	is.readBehind()
	_, _, body = do(t, "GET", s+"/admin/case/3", nil)
	if !strings.Contains(body, "task: The issue goes to mp/problems, which is private: only people with access to it can read it. | button") {
		t.Errorf("after the read:\n%s", body)
	}
	if _, _, body = do(t, "GET", s+"/admin/case/2", nil); strings.Contains(body, "task:") {
		t.Errorf("a server error's case has a task part:\n%s", body)
	}
	if _, _, body = do(t, "GET", taskSite(t, withReports(), "", is.tasks())+"/admin/case/3", nil); !strings.Contains(body, "task: sign in") {
		t.Errorf("signed out:\n%s", body)
	}
}

// A read of whether it is public that fails keeps it public.
func TestTaskVisibilityUnreadIsPublic(t *testing.T) {
	t.Parallel()
	tasks := (&issues{}).tasks()
	tasks.Public = func(context.Context) (bool, error) { return false, errDown }
	var later []func()
	tasks.Go = func(_ string, f func()) { later = append(later, f) }
	if !tasks.public(t0) || len(later) != 1 {
		t.Fatalf("first look: started %d reads", len(later))
	}
	if !tasks.public(t0) || len(later) != 1 {
		t.Errorf("a second look started another read while one runs: %d", len(later))
	}
	later[0]()
	if !tasks.public(t0) {
		t.Error("a failed read says private")
	}
	tasks.keep(false, t0)
	if tasks.public(t0.Add(time.Minute)) || len(later) != 2 {
		t.Errorf("a fresh read: private, no new read; %d reads", len(later))
	}
	later[1]() // fails: the read kept stays
	if tasks.public(t0.Add(visibilityFresh)) || len(later) != 3 {
		t.Errorf("an old read is drawn and starts a new one: %d reads", len(later))
	}
}

// Open the issue sends exactly the operator's words, once: a second press,
// or one from another copy, opens nothing. The case then links to it, and
// the operator's log has a line (#866).
func TestMakeTaskOpensOneIssue(t *testing.T) {
	t.Parallel()
	f := withReports()
	is := &issues{}
	s := taskSite(t, f, "me", is.tasks())
	form := url.Values{"title": {"  Work list is empty after a retry "}, "body": {"Retry on Work leaves the list empty.\nCheck the page's read after a retry."}, "shown": {"public"}}
	code, loc, _ := do(t, "POST", s+"/admin/case/3/task", form)
	if code != http.StatusSeeOther || loc != "/admin/case/3?done=task" {
		t.Fatalf("press: %d %q", code, loc)
	}
	want := []string{"Work list is empty after a retry / Retry on Work leaves the list empty.\nCheck the page's read after a retry."}
	if got := is.openedNow(); !slices.Equal(got, want) {
		t.Errorf("opened %q, want only the operator's words %q", got, want)
	}
	if len(is.approved) != 1 || !strings.HasPrefix(is.approved[0], "101 me Retry on Work") {
		t.Errorf("approved %q, want the text as the operator's", is.approved)
	}
	if acts := f.logged(); len(acts) != 1 || acts[0] != (store.OperatorAct{At: t0, By: "me", Owner: "acme", What: op.TaskAct, Why: "Mergepace task #101", Case: 3}) {
		t.Errorf("log %+v", acts)
	}
	_, _, body := do(t, "GET", s+"/admin/case/3?done=task", nil)
	if !strings.Contains(body, msgTaskOpened) || !strings.Contains(body, "task: Mergepace task #101 at https://host.example/mp/problems/issues/101") {
		t.Errorf("after:\n%s", body)
	}
	code, _, body = do(t, "POST", s+"/admin/case/3/task", form)
	if code != http.StatusOK || !strings.Contains(body, msgTaskAlready) || len(is.openedNow()) != 1 || len(f.logged()) != 1 {
		t.Errorf("second press: %d, %d opened\n%s", code, len(is.openedNow()), body)
	}
	// Another copy holds the press of case 4: nothing opens here.
	f.ClaimEventOnce(context.Background(), "MP/problems", taskKey+"4", t0)
	code, _, body = do(t, "POST", s+"/admin/case/4/task", form)
	if code != http.StatusOK || !strings.Contains(body, msgTaskOpening) || len(is.openedNow()) != 1 {
		t.Errorf("held elsewhere: %d\n%s", code, body)
	}
}

// Words from the report, the sender's login, the workspace, the names
// they sent and the case's address aren't sent: the page names them and
// keeps what the operator wrote.
func TestMakeTaskRefusesWhatComesFromTheReport(t *testing.T) {
	t.Parallel()
	f := withReports()
	f.reports[3].Happened = "The list on the Work page stays empty after I press Retry there."
	is := &issues{}
	s := taskSite(t, f, "me", is.tasks())
	form := url.Values{"title": {"Ask octo"}, "body": {"From acme/secret-app: the list on the work page stays empty after I press retry. See /admin/case/3."}, "shown": {"public"}}
	code, _, body := do(t, "POST", s+"/admin/case/3/task", form)
	if code != http.StatusBadRequest || !strings.Contains(body, msgTaskLeaks) {
		t.Fatalf("%d\n%s", code, body)
	}
	for _, w := range []string{"take out: octo\n", "take out: acme\n", "take out: acme/secret-app\n", "take out: /admin/case/3\n", "take out: the list on the work page stays empty after I press retry\n", "task draft: Ask octo / From acme"} {
		if !strings.Contains(body, w) {
			t.Errorf("no %q:\n%s", w, body)
		}
	}
	if len(is.openedNow()) != 0 || len(f.logged()) != 0 {
		t.Errorf("a refused task was opened or logged")
	}
}

// Nothing opens without a sign-in on the page, for anyone who doesn't
// run the server, with empty words, without a repository for tasks, for a
// case that is no report, when the page said private and it is public now,
// or when the code host fails; a failed open can be pressed again.
func TestMakeTaskRefusals(t *testing.T) {
	t.Parallel()
	f := withReports()
	is := &issues{}
	good := url.Values{"title": {"Retry leaves the list empty"}, "body": {"Look at the read after a retry."}, "shown": {"public"}}
	if code, _, body := do(t, "POST", taskSite(t, f, "", is.tasks())+"/admin/case/3/task", good); code != http.StatusForbidden || !strings.Contains(body, msgTaskSignIn) || !strings.Contains(body, "task draft: Retry leaves") {
		t.Errorf("signed out: %d\n%s", code, body)
	}
	notOp := siteWith(t, f, false, "me", func(d *Deps) { d.Tasks = is.tasks })
	if code, _, _ := do(t, "POST", notOp.URL+"/admin/case/3/task", good); code != http.StatusNotFound {
		t.Errorf("not an operator: %d", code)
	}
	if code, _, _ := do(t, "POST", taskSite(t, f, "me", nil)+"/admin/case/3/task", good); code != http.StatusNotFound {
		t.Errorf("no repository: %d", code)
	}
	tasks := is.tasks()
	s := taskSite(t, f, "me", tasks)
	if code, _, body := do(t, "POST", s+"/admin/case/3/task", url.Values{"title": {" "}, "body": {"x"}}); code != http.StatusBadRequest || !strings.Contains(body, "Write the task's title") {
		t.Errorf("no title: %d\n%s", code, body)
	}
	if code, _, _ := do(t, "POST", s+"/admin/case/2/task", good); code != http.StatusNotFound {
		t.Errorf("no report: %d", code)
	}
	is.public = true
	private := url.Values{"title": good["title"], "body": good["body"], "shown": {"private"}}
	if code, _, body := do(t, "POST", s+"/admin/case/3/task", private); code != http.StatusConflict || !strings.Contains(body, msgTaskPublic) || !strings.Contains(body, "which is public") {
		t.Errorf("public now: %d\n%s", code, body)
	}
	is.down = true
	if code, _, body := do(t, "POST", s+"/admin/case/3/task", good); code != http.StatusServiceUnavailable || !strings.Contains(body, msgTaskFail) || !strings.Contains(body, "task draft: Retry leaves") {
		t.Errorf("host down: %d\n%s", code, body)
	}
	if len(is.openedNow()) != 0 || len(f.logged()) != 0 {
		t.Fatalf("a refusal opened or logged something")
	}
	is.down = false
	if code, _, _ := do(t, "POST", s+"/admin/case/3/task", good); code != http.StatusSeeOther || len(is.openedNow()) != 1 {
		t.Errorf("pressed again after a failure: %d, %d opened", code, len(is.openedNow()))
	}
	// Whether it is a task can't be read: no button, and a press opens
	// nothing.
	f.actsDown = true
	_, _, body := do(t, "GET", s+"/admin/case/4", nil)
	if code, _, _ := do(t, "POST", s+"/admin/case/4/task", good); !strings.Contains(body, "task: unread") || code != http.StatusServiceUnavailable || len(is.openedNow()) != 1 {
		t.Errorf("unread: %d\n%s", code, body)
	}
}

// The case links to its issue when either its kept task or its log line
// was saved; with the log line lost it is linked all the same, and no
// press opens a second issue (#1099).
func TestMakeTaskLinkedWithoutItsLogLine(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name              string
		keepDown, logDown bool
		lines             int
	}{
		{name: "log line lost", logDown: true, lines: 0},
		{name: "kept task lost", keepDown: true, lines: 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			k := &keptTasks{fake: withReports(), tasks: map[int64]int{}, keepDown: c.keepDown, logDown: c.logDown}
			is := &issues{}
			s := siteWith(t, k.fake, true, "me", func(d *Deps) {
				d.Store = func() Store { return k }
				d.Tasks = func() *Tasks { return is.tasks() }
			}).URL
			form := url.Values{"title": {"Retry leaves the list empty"}, "body": {"Look at the read after a retry."}, "shown": {"public"}}
			if code, loc, _ := do(t, "POST", s+"/admin/case/3/task", form); code != http.StatusSeeOther || loc != "/admin/case/3?done=task" {
				t.Fatalf("press: %d %q", code, loc)
			}
			_, _, body := do(t, "GET", s+"/admin/case/3", nil)
			if !strings.Contains(body, "task: Mergepace task #101 at https://host.example/mp/problems/issues/101") {
				t.Errorf("the case doesn't link to its issue:\n%s", body)
			}
			code, _, body := do(t, "POST", s+"/admin/case/3/task", form)
			if code != http.StatusOK || !strings.Contains(body, msgTaskAlready) || len(is.openedNow()) != 1 || len(k.logged()) != c.lines {
				t.Errorf("second press: %d, %d opened, %d log lines\n%s", code, len(is.openedNow()), len(k.logged()), body)
			}
		})
	}
}
