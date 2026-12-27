package web

import (
	"net/url"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/settings"
)

// Add a task and Edit offer the repository's folders from the cached
// tree: ticked folders save as folder/**, typed paths join them, none
// means any file, and the code host is read once however often the page
// opens.
func TestTaskListFolderPicker(t *testing.T) {
	t.Parallel()
	tp := newTaskPageTest(t, "write")
	fake := &pickerFake{head: "c1", paths: []string{"README.md", "api/users.go", "docs/a.md", "web/app.js", ".github/ci.yml"}}
	tp.app.pickerHost = fake

	b := tp.pageAt("/r/acme/app/tasks?add=1")
	for _, want := range []string{`name="paths_pick" value="api/**"`, `name="paths_pick" value="docs/**"`, `name="paths_pick" value="web/**"`, "none ticked: any file", `class="pick-list"`, "Type them instead", `for="add-paths"`} {
		if !strings.Contains(b, want) {
			t.Fatalf("page lacks %q:\n%s", want, b)
		}
	}

	code, _, body := tp.post("add", url.Values{"title": {"Docs"}, "ref": {"T-1"}, "paths_pick": {"docs/**", "web/**"}, "paths": {"api/users.go"}}, "")
	if code != 303 {
		t.Fatalf("add: %d %s", code, body)
	}
	if got, _ := tp.task("T-1"); strings.Join(got.Paths, " ") != "docs/** web/** api/users.go" {
		t.Fatalf("saved paths %v", got.Paths)
	}
	if code, _, body = tp.post("add", url.Values{"title": {"Any"}, "ref": {"T-2"}}, ""); code != 303 {
		t.Fatalf("add any: %d %s", code, body)
	}
	if got, _ := tp.task("T-2"); len(got.Paths) != 0 {
		t.Fatalf("nothing picked saved %v, want any file", got.Paths)
	}

	// Edit shows the saved folders ticked and the rest typed.
	b = tp.pageAt("/r/acme/app/tasks?edit=T-1")
	i := strings.Index(b, `id="edit-T-1-title"`)
	edit := b[i : i+strings.Index(b[i:], "</form>")]
	for _, want := range []string{`value="docs/**" checked`, `value="web/**" checked`, `>api/users.go</textarea>`, "<details open><summary>Type them instead"} {
		if !strings.Contains(edit, want) {
			t.Fatalf("edit form lacks %q:\n%s", want, edit)
		}
	}
	if strings.Contains(edit, `value="api/**" checked`) {
		t.Fatalf("api/** ticked wrongly:\n%s", edit)
	}
	code, _, body = tp.post("edit", url.Values{"ref": {"T-1"}, "title": {"Docs"}, "paths_pick": {"api/**"}}, "")
	if code != 303 {
		t.Fatalf("edit: %d %s", code, body)
	}
	if got, _ := tp.task("T-1"); strings.Join(got.Paths, " ") != "api/**" {
		t.Fatalf("edited paths %v", got.Paths)
	}

	if _, _, trees, _ := fake.counts(); trees != 1 {
		t.Fatalf("%d tree reads over all the page views, want 1", trees)
	}
}

// A tree that can't be read leaves the text box as before, with a note.
func TestTaskListFolderPickerUnread(t *testing.T) {
	t.Parallel()
	tp := newTaskPageTest(t, "write")
	tp.app.pickerHost = &pickerFake{fail: true}

	b := tp.pageAt("/r/acme/app/tasks?add=1")
	if strings.Contains(b, "paths_pick") || !strings.Contains(b, `<textarea id="add-paths" name="paths"`) || !strings.Contains(b, "couldn't read this repository's folders just now, so type them") {
		t.Fatalf("no text box fallback:\n%s", b)
	}
	if code, _, body := tp.post("add", url.Values{"title": {"T"}, "ref": {"T-3"}, "paths": {"web/**"}}, ""); code != 303 {
		t.Fatalf("add typed: %d %s", code, body)
	}
	if got, _ := tp.task("T-3"); strings.Join(got.Paths, " ") != "web/**" {
		t.Fatalf("saved %v", got.Paths)
	}
}

// Add a task says "Optional: we'll work it out" for the files only when a
// planner can write Paths here (the router's no-Paths wait); otherwise an
// empty list still means any file. Both the picker and the typed form.
func TestTaskListPathsOptionalWording(t *testing.T) {
	t.Parallel()
	for _, picker := range []bool{true, false} {
		for _, planner := range []bool{true, false} {
			tp := newTaskPageTest(t, "write")
			if picker {
				tp.app.pickerHost = &pickerFake{head: "c1", paths: []string{"api/users.go", "docs/a.md"}}
			}
			if planner {
				tp.app.Launch.Store = plannerLaunchers()
				if _, _, err := tp.app.Settings.Update("acme/app", func(st *settings.Settings) { st.Planner = config.PlannerQuestionsAndPlans }); err != nil {
					t.Fatal(err)
				}
				tp.app.Router.Invalidate("acme/app")
			}
			b := tp.pageAt("/r/acme/app/tasks?add=1")
			add := b[strings.Index(b, `id="add-title"`):]
			add = add[:strings.Index(add, "</form>")]
			optional := strings.Contains(add, "Optional: we&#39;ll work it out") || strings.Contains(add, "Optional: we'll work it out")
			anyFile := strings.Contains(add, "none ticked: any file") || strings.Contains(add, "empty for any")
			if optional != planner || anyFile == planner {
				t.Fatalf("picker %v planner %v: optional %v, any-file %v:\n%s", picker, planner, optional, anyFile, add)
			}
		}
	}
}
