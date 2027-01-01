package web

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/store"
)

// editForm is the edit form's fields for task ref as the page shows them.
func (tp *taskPageTest) editForm(ref string) url.Values {
	tp.t.Helper()
	t, ok := tp.task(ref)
	if !ok {
		tp.t.Fatalf("no task %s", ref)
	}
	return url.Values{"ref": {ref}, "title": {t.Title}, "paths": {strings.Join(t.Paths, "\n")}, "what": {t.What},
		"done_when": {t.DoneWhen}, "priority": {"0"}, "version": {route.TaskVersion(t)}}
}

// A form opened before someone else saved the task is refused: nothing is
// saved, the page comes back with what was typed and what each field that
// differs says now, and saving again from there works.
func TestTaskListEditOldFormIsRefused(t *testing.T) {
	t.Parallel()
	tp := newTaskPageTest(t, "write")
	if code, _, body := tp.post("add", url.Values{"title": {"Fix login"}, "ref": {"LIN-1"}, "what": {"Old text."}}, ""); code != http.StatusSeeOther {
		t.Fatalf("add: %d\n%s", code, body)
	}
	if b := tp.pageAt("/r/acme/app/tasks?edit=LIN-1"); !strings.Contains(b, `name="version" value="`+route.TaskVersion(mustTask(t, tp, "LIN-1"))+`"`) {
		t.Fatalf("edit form has no version:\n%s", b)
	}
	old := tp.editForm("LIN-1")

	// Someone else saves first.
	theirs := tp.editForm("LIN-1")
	theirs.Set("title", "Fix login on phones")
	theirs.Set("what", "New text.")
	if code, _, body := tp.post("edit", theirs, ""); code != http.StatusSeeOther {
		t.Fatalf("their save: %d\n%s", code, body)
	}

	old.Set("title", "My title")
	code, _, body := tp.post("edit", old, "")
	if code != http.StatusConflict {
		t.Fatalf("old form: %d\n%s", code, body)
	}
	for _, want := range []string{"Nothing was saved: this task changed since you opened it. Your text is below, next to what it says now.",
		`value="My title"`, "Old text.</textarea>", "Now it says: Fix login on phones", "Now it says: New text."} {
		if !strings.Contains(body, want) {
			t.Fatalf("refusal lacks %q:\n%s", want, body)
		}
	}
	if got, _ := tp.task("LIN-1"); got.Title != "Fix login on phones" || got.What != "New text." {
		t.Fatalf("an old form changed the task: %+v", got)
	}

	// The form that came back carries the new version: saving again works.
	again := old
	again.Set("version", strings.TrimPrefix(between(body, `name="version" value="`, `"`), `name="version" value="`))
	if code, loc, body := tp.post("edit", again, ""); code != http.StatusSeeOther || !strings.Contains(loc, "did=updated") {
		t.Fatalf("save again: %d %q\n%s", code, loc, body)
	}
	if got, _ := tp.task("LIN-1"); got.Title != "My title" || got.What != "Old text." {
		t.Fatalf("saved again: %+v", got)
	}
}

// A form with no version (one opened before this change) is refused too,
// and another refusal of a save keeps what was typed.
func TestTaskListEditRefusalsKeepTheText(t *testing.T) {
	t.Parallel()
	tp := newTaskPageTest(t, "write")
	if code, _, _ := tp.post("add", url.Values{"title": {"Fix login"}, "ref": {"LIN-1"}}, ""); code != http.StatusSeeOther {
		t.Fatal(code)
	}
	noVersion := tp.editForm("LIN-1")
	noVersion.Del("version")
	noVersion.Set("title", "Typed title")
	if code, _, body := tp.post("edit", noVersion, ""); code != http.StatusConflict || !strings.Contains(body, `value="Typed title"`) {
		t.Fatalf("no version: %d\n%s", code, body)
	}
	bad := tp.editForm("LIN-1")
	bad.Set("title", " ")
	bad.Set("what", "Typed what.")
	if code, _, body := tp.post("edit", bad, ""); code == http.StatusSeeOther || !strings.Contains(body, "Typed what.</textarea>") {
		t.Fatalf("invalid title: %d\n%s", code, body)
	}
}

// A task's page shows "What to do" above "Done when", as text.
func TestTaskPageShowsWhatToDo(t *testing.T) {
	t.Parallel()
	tp := newTaskPageTest(t, "write")
	if code, _, _ := tp.post("add", url.Values{"title": {"Fix login"}, "ref": {"LIN-1"}, "what": {"Make <b>it</b> work."}, "done_when": {"It works"}}, ""); code != http.StatusSeeOther {
		t.Fatal(code)
	}
	b := tp.pageAt("/r/acme/app/task/LIN-1")
	inOrder(t, b, "<h3>What to do</h3>", "Make &lt;b&gt;it&lt;/b&gt; work.", "<h3>Done when</h3>")
}

func mustTask(t *testing.T, tp *taskPageTest, ref string) store.OwnTask {
	t.Helper()
	got, ok := tp.task(ref)
	if !ok {
		t.Fatalf("no task %s", ref)
	}
	return got
}

// postEdit posts an edit form for the task as it is now (its version sent),
// as a form opened just before.
func (tp *taskPageTest) postEdit(v url.Values) (int, string, string) {
	tp.t.Helper()
	if t, ok := tp.task(v.Get("ref")); ok {
		v.Set("version", route.TaskVersion(t))
	}
	return tp.post("edit", v, "")
}
