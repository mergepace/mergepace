package web

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/route"
)

// tasklistCard is the board's card of task ref in page b, with its menu.
func tasklistCard(t *testing.T, b, ref string) string {
	t.Helper()
	i := strings.Index(b, `href="/r/acme/app/task/`+ref+`"`)
	if i < 0 {
		t.Fatalf("no card of %s:\n%s", ref, b)
	}
	card := b[i:]
	if j := strings.Index(card, `<div class="mp-card-box">`); j >= 0 {
		card = card[:j]
	}
	return card
}

// Move up puts a task above the card over it, whatever the priority of the
// two; what can't be moved past says so on the card, and a press that comes
// too late is refused with the reason (#1581).
func TestTaskListMoveUp(t *testing.T) {
	t.Parallel()
	tp := newTaskPageTest(t, "write")
	old := time.Now().Add(-48 * time.Hour)
	// cards are the cards of a read made now: first, then the list's tasks.
	cards := func(first route.Queued, refs ...string) liveData {
		q := []route.Queued{first}
		for _, own := range refs {
			k, _ := tp.task(own)
			q = append(q, route.Queued{Task: route.Task{Ref: own, Title: k.Title, Priority: k.Priority, Order: k.Order, SourceName: config.SourceBuiltin}})
		}
		return liveData{Repo: "acme/app", Queue: q}
	}
	// seed puts cards back, as when a page comes before the read behind it.
	seed := func(d liveData) {
		t.Helper()
		settleBackground(t, tp.app)
		seedCards(tp.app, d)
	}
	add := func(ref, prio string) {
		t.Helper()
		if code, _, body := tp.post("add", url.Values{"ref": {ref}, "title": {"Task " + ref}, "priority": {prio}}, ""); code != http.StatusSeeOther {
			t.Fatalf("add %s: %d\n%s", ref, code, body)
		}
	}
	add("HIGH-1", "2")
	add("LOW-1", "0")
	issue := route.Queued{Task: route.Task{Ref: "#7", Title: "An issue", Priority: 3, Order: old, SourceName: "github"}}
	was := cards(issue, "HIGH-1", "LOW-1")
	move := func(ref string) (int, string, string) {
		t.Helper()
		seed(was)
		return tp.post("edit", url.Values{"ref": {ref}, "move": {"up"}, "back": {"work"}}, "")
	}

	seed(was)
	b := tp.page()
	inOrder(t, b, "An issue", "Task HIGH-1", "Task LOW-1")
	if c := tasklistCard(t, b, "HIGH-1"); !strings.Contains(c, "High · ") {
		t.Errorf("a high priority isn't on its card:\n%s", c)
	}
	if c := tasklistCard(t, b, "LOW-1"); strings.Contains(c, "Normal") || !strings.Contains(c, `aria-label="Move up Task LOW-1"`) {
		t.Errorf("a normal task's card:\n%s", c)
	}

	// Past a task with a higher priority: one press is enough.
	if code, loc, body := move("LOW-1"); code != http.StatusSeeOther || loc != "/r/acme/app/tasks?did=moved" {
		t.Fatalf("move: %d %q\n%s", code, loc, body)
	}
	seed(was)
	b = tp.pageAt("/r/acme/app/tasks?did=moved")
	inOrder(t, b, "Moved up.", "An issue", "Task LOW-1", "Task HIGH-1")
	// Past an urgent issue of GitHub.
	if code, _, body := move("LOW-1"); code != http.StatusSeeOther {
		t.Fatalf("move past an issue: %d\n%s", code, body)
	}
	seed(was)
	b = tp.page()
	inOrder(t, b, "Task LOW-1", "An issue", "Task HIGH-1")
	// The first card has nothing to move past; a press of an old page changes nothing.
	if c := tasklistCard(t, b, "LOW-1"); strings.Contains(c, "Move up") {
		t.Errorf("the first card offers Move up:\n%s", c)
	}
	kept, _ := tp.task("LOW-1")
	if code, _, _ := move("LOW-1"); code != http.StatusSeeOther {
		t.Errorf("the first task again: %d", code)
	}
	if now, _ := tp.task("LOW-1"); !now.Order.Equal(kept.Order) || now.Priority != kept.Priority {
		t.Errorf("the first task was changed: %+v", now)
	}

	// Mergepace's own fix stays first.
	fix := route.Queued{Task: route.Task{Ref: "mergepace:fix-main", Title: "Fix main", Order: old, SourceName: "mergepace"}}
	was = cards(fix, "LOW-1", "HIGH-1")
	seed(was)
	b = tp.page()
	const why = "Mergepace&#39;s own fix goes first"
	if c := tasklistCard(t, b, "LOW-1"); strings.Contains(c, "Move up") || !strings.Contains(c, why) {
		t.Errorf("under Mergepace's own fix:\n%s", c)
	}
	if code, _, body := move("LOW-1"); code != http.StatusConflict || !strings.Contains(body, why) {
		t.Errorf("a press of an old page past the fix: %d", code)
	}
	if code, _, body := move("GONE-1"); code != http.StatusNotFound || !strings.Contains(body, "waiting any more") {
		t.Errorf("a task that is gone: %d\n%s", code, body)
	}
	tp.perm("read")
	if code, _, _ := move("HIGH-1"); code != http.StatusForbidden {
		t.Errorf("with read access: %d", code)
	}
}

// Every mistake in the form shows at once, beside its field, and what was
// typed stays, an ID that can't be used included (#1581).
func TestTaskListEveryMistakeAtOnce(t *testing.T) {
	t.Parallel()
	tp := newTaskPageTest(t, "write")
	code, _, body := tp.post("add", url.Values{"title": {""}, "ref": {"bad id!!"}, "paths": {"../etc"}, "url": {"ftp://x.example/"}, "done_when": {"Keep this"}}, "")
	if code != http.StatusUnprocessableEntity || tp.count() != 0 {
		t.Fatalf("%d, %d tasks", code, tp.count())
	}
	for _, field := range []string{"title", "ref", "paths", "url"} {
		if !strings.Contains(body, `id="add-`+field+`-err"`) {
			t.Errorf("%s isn't refused:\n%s", field, body)
		}
	}
	for _, want := range []string{`value="bad id!!"`, "This ID can&#39;t be used. An ID is a letter, then up to 39 letters, digits, - or _", "Keep this</textarea>", "<details open>"} {
		if !strings.Contains(body, want) {
			t.Errorf("no %q:\n%s", want, body)
		}
	}
	if strings.Count(body, "autofocus") != 1 {
		t.Errorf("%d fields take the cursor, want 1", strings.Count(body, "autofocus"))
	}
	if _, _, body := tp.post("add", url.Values{"title": {"x"}, "priority": {"high"}, "ref": {"1"}}, ""); !strings.Contains(body, `id="add-priority-err"`) || !strings.Contains(body, `id="add-ref-err"`) {
		t.Errorf("a priority that is no number hides the other mistake:\n%s", body)
	}
}

// A folder the default branch doesn't have is taken, and the page says so
// in one line; the ones it has aren't named (#1581).
func TestTaskListPathsNotThereYet(t *testing.T) {
	t.Parallel()
	tp := newTaskPageTest(t, "write")
	keepTree(t, tp.app) // has internal/web/page.go
	code, loc, body := tp.post("add", url.Values{"ref": {"NEW-1"}, "title": {"New folder"}, "paths": {"no/such/folder/**\ninternal/web/**"}}, "")
	if code != http.StatusSeeOther {
		t.Fatalf("refused: %d\n%s", code, body)
	}
	const line = "Not in the repository yet: no/such/folder/**."
	if b := tp.pageAt(loc); !strings.Contains(b, "Task added. "+line) {
		t.Errorf("after Add:\n%s", b)
	}
	if b := tp.pageAt("/r/acme/app/tasks?edit=NEW-1"); strings.Count(b, line) != 1 {
		t.Errorf("the edit form says it %d times, want 1:\n%s", strings.Count(b, line), b)
	}
	if b := tp.page(); strings.Contains(b, line) {
		t.Error("the board says it with nothing just saved")
	}
	_, loc, _ = tp.post("add", url.Values{"ref": {"NEW-2"}, "title": {"Known folder"}, "paths": {"internal/web/**"}}, "")
	if b := tp.pageAt(loc); strings.Contains(b, "Not in the repository yet") {
		t.Error("a folder the repository has is named")
	}
}
