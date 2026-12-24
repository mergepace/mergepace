package sourcetest

import (
	"context"
	"fmt"
	"slices"

	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/taskcheck"
	"github.com/mergepace/mergepace/internal/taskform"
)

// Samples are the one set of sample tasks every source reads (docs/design/tasks,
// "One task format"): a full task, one with only the needed fields, and one
// that waits for tasks of other trackers.
func Samples() []taskform.Task {
	return []taskform.Task{
		{
			Title:      "Add the export",
			What:       "Add the export, so a team can leave with its data.",
			DoneWhen:   []string{"The export runs from the CLI", "The user docs that describe this are updated"},
			HowToCheck: "go test ./internal/export",
			NotInTask:  "the page that shows it.",
			After:      []string{"#12", "ENG-4"},
			Paths:      []taskform.Path{{Name: "internal/export/export.go"}, {Name: "internal/export/export_test.go", New: true}, {Name: "docs/guide/**"}},
			Design:     "docs/design/export/README.md (The export)",
			Extra:      []string{"Home: Settings › Data"},
		},
		{
			Title:    "Add the export",
			What:     "Fix the typo.",
			DoneWhen: []string{"The word is spelled right"},
			Paths:    []taskform.Path{{Name: "docs/a.md"}},
		},
	}
}

// checkFormat: what taskform.Write writes, the source reads back the same.
// An adapter that loses a field (a Done when line, a "(new)" mark, an After
// ref, a file) fails here.
func checkFormat(ctx context.Context, _ integration.Spec, fx Fixture) (p problems) {
	if !fx.ReadsText {
		return nil
	}
	samples := Samples()
	items := make([]Item, len(samples))
	for i, s := range samples {
		text, err := taskform.Write(s)
		if err != nil {
			return problems{fmt.Sprintf("the kit's sample %d can't be written: %v", i+1, err)}
		}
		items[i] = Item{Title: fmt.Sprintf("Sample %d", i+1), Text: text}
	}
	refs := fx.Seed(items)
	tasks, err := fx.Source.Tasks(ctx, fx.Repo)
	if err != nil {
		return problems{"Tasks: " + err.Error()}
	}
	for i, s := range samples {
		tk := find(tasks, refs[i])
		if tk == nil {
			p.addf("sample %d: got tasks %v, want %v", i+1, refsOf(tasks), refs)
			continue
		}
		p = append(p, compareSample(i+1, s, tk)...)
	}
	return p
}

func compareSample(n int, want taskform.Task, tk *route.Task) (p problems) {
	got := taskform.Read(tk.CheckText)
	same := func(field string, a, b any) {
		if fmt.Sprint(a) != fmt.Sprint(b) {
			p.addf("sample %d: %s is %q, want %q: the source lost or changed it (CheckText %q)", n, field, a, b, tk.CheckText)
		}
	}
	same("What", got.What, want.What)
	same("Done when", got.DoneWhen, want.DoneWhen)
	same("How to check", got.HowToCheck, want.HowToCheck)
	same("Not in this task", got.NotInTask, want.NotInTask)
	same("Paths", got.Paths, want.Paths)
	same("After", got.After, want.After)
	same("Design", got.Design, want.Design)
	same("Extra lines", got.Extra, want.Extra)
	same("Unplaced text", got.Unplaced, "")
	if !slices.Equal(tk.Paths, want.PathNames()) {
		p.addf("sample %d: Task.Paths is %q, want %q", n, tk.Paths, want.PathNames())
	}
	if !slices.Equal(tk.AfterRefs(), want.After) {
		p.addf("sample %d: After refs are %q, want %q", n, tk.AfterRefs(), want.After)
	}
	for _, pr := range taskcheck.Check(route.CheckTask(*tk), func(int) bool { return true }, nil) {
		if pr.Kind == taskcheck.NoDoneWhen || pr.Kind == taskcheck.NoPaths {
			p.addf("sample %d: the task check says %q", n, pr.Message)
		}
	}
	return p
}
