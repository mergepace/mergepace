package taskform

import (
	"errors"
	"strings"
	"testing"
)

func full() Task {
	return Task{
		Title:      "Show the count",
		What:       "The page shows how many tasks wait.",
		DoneWhen:   []string{"The count is on the page", "The user docs that describe this are updated"},
		HowToCheck: "go test ./internal/a",
		NotInTask:  "the page that shows it.",
		After:      []string{"#12", "ENG-4"},
		Paths:      []Path{{Name: "internal/a/a.go"}, {Name: "internal/a/new.go", New: true}},
		Design:     "docs/design/tasks/README.md (One task format)",
		Extra:      []string{"Home: Overview › Up next", "Parts: status card"},
	}
}

func TestWriteLayout(t *testing.T) {
	t.Parallel()
	got, err := Write(full())
	if err != nil {
		t.Fatal(err)
	}
	want := `The page shows how many tasks wait.

Done when:
- [ ] The count is on the page
- [ ] The user docs that describe this are updated

How to check: go test ./internal/a
Not in this task: the page that shows it.

After: #12, ENG-4
Paths: internal/a/a.go, internal/a/new.go (new)
Design: docs/design/tasks/README.md (One task format)
Home: Overview › Up next
Parts: status card
`
	if got != want {
		t.Errorf("layout differs:\n%s\nwant:\n%s", got, want)
	}
}

func TestWriteOnlyNeeded(t *testing.T) {
	t.Parallel()
	got, err := Write(Task{Title: "T", What: "Why.", DoneWhen: []string{"It works"}, Paths: []Path{{Name: "a.go"}}})
	if err != nil {
		t.Fatal(err)
	}
	if want := "Why.\n\nDone when:\n- [ ] It works\n\nPaths: a.go\n"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestWriteRefusals(t *testing.T) {
	t.Parallel()
	mod := func(f func(*Task)) Task { t := full(); f(&t); return t }
	for _, c := range []struct {
		name  string
		task  Task
		field string
	}{
		{"no title", mod(func(t *Task) { t.Title = " " }), "Title"},
		{"no what", mod(func(t *Task) { t.What = "" }), "What"},
		{"no done when", mod(func(t *Task) { t.DoneWhen = nil }), "Done when"},
		{"empty item", mod(func(t *Task) { t.DoneWhen = []string{""} }), "Done when, item 1"},
		{"item two lines", mod(func(t *Task) { t.DoneWhen = []string{"a\nb"} }), "Done when, item 1"},
		{"paths line in what", mod(func(t *Task) { t.What = "Why.\nPaths: b.go" }), "What, line 2"},
		{"files line in how", mod(func(t *Task) { t.HowToCheck = "Files: b.go" }), "How to check, line 1"},
		{"after line in not", mod(func(t *Task) { t.NotInTask = "After: #9" }), "Not in this task, line 1"},
		{"depends on in what", mod(func(t *Task) { t.What = "Depends on: #9" }), "What, line 1"},
		{"bold label", mod(func(t *Task) { t.What = "**Paths:** b.go" }), "What, line 1"},
		{"heading label", mod(func(t *Task) { t.What = "## Paths" }), "What, line 1"},
		{"done when prose", mod(func(t *Task) { t.What = "Done when it loads" }), "What, line 1"},
		{"refs read from a line", mod(func(t *Task) { t.What = "After #3 it runs" }), "What, line 1"},
		{"design label", mod(func(t *Task) { t.Design = "Design: x" }), "Design"},
		{"path with a space", mod(func(t *Task) { t.Paths = []Path{{Name: "a b.go"}} }), "Paths"},
		{"path with a comma", mod(func(t *Task) { t.Paths = []Path{{Name: "a,b.go"}} }), "Paths"},
		{"path with ..", mod(func(t *Task) { t.Paths = []Path{{Name: "../a.go"}} }), "Paths"},
		{"path with a bracket note", mod(func(t *Task) { t.Paths = []Path{{Name: "a.go (x"}} }), "Paths"},
		{"wildcard only", mod(func(t *Task) { t.Paths = []Path{{Name: "**"}} }), "Paths"},
		{"path twice", mod(func(t *Task) { t.Paths = []Path{{Name: "a.go"}, {Name: "a.go"}} }), "Paths"},
		{"bad ref", mod(func(t *Task) { t.After = []string{"the review"} }), "After"},
		{"extra is a label", mod(func(t *Task) { t.Extra = []string{"Paths: a.go"} }), "Extra line"},
		{"extra is not a label line", mod(func(t *Task) { t.Extra = []string{"some words"} }), "Extra line"},
		{"invisible character", mod(func(t *Task) { t.What = "Why\u200b." }), "What, line 1"},
		{"blank line in how", mod(func(t *Task) { t.HowToCheck = "a\n\nb" }), "How to check"},
	} {
		_, err := Write(c.task)
		var e *Error
		if !errors.As(err, &e) {
			t.Errorf("%s: want a refusal, got %v", c.name, err)
			continue
		}
		if !strings.HasPrefix(e.Field, strings.Split(c.field, ",")[0]) || e.Fix == "" {
			t.Errorf("%s: refusal names %q with fix %q, want field %q and a fix", c.name, e.Field, e.Fix, c.field)
		}
		if !strings.Contains(err.Error(), c.field) {
			t.Errorf("%s: %q does not name %q", c.name, err, c.field)
		}
	}
}

func TestWriteGivesEveryRefusal(t *testing.T) {
	t.Parallel()
	_, err := Write(Task{})
	for _, f := range []string{"Title", "What", "Done when"} {
		if err == nil || !strings.Contains(err.Error(), f+":") {
			t.Errorf("want %q in %v", f, err)
		}
	}
}

func TestWriteMoreThanTenRefs(t *testing.T) {
	t.Parallel()
	task := full()
	task.After = nil
	for _, r := range []string{"#1", "#2", "#3", "#4", "#5", "#6", "#7", "#8", "#9", "#10", "#11"} {
		task.After = append(task.After, r)
	}
	if _, err := Write(task); err == nil || !strings.Contains(err.Error(), "After") {
		t.Errorf("want a refusal for 11 refs, got %v", err)
	}
}
