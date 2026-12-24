package plannertask

import (
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/mergepace/mergepace/internal/route/sources/taskhelp"
	"github.com/mergepace/mergepace/internal/taskform"
)

// Fields are a task as a planner sends it with add_task.
type Fields struct {
	Title string
	What  string
	// DoneWhen is the list of results, one "- " line each (a single line
	// is one result).
	DoneWhen   string
	HowToCheck string
	NotInTask  string
	// Paths are the files the task may change; one it creates is written
	// with " (new)" after it.
	Paths  []string
	After  []string
	Design string
	// Lines are the lines the repository's agent rules ask for ("Home:
	// Rules › Agents"), written beside Design.
	Lines []string
	// Tier is the task's size: light, standard or strong ("" is standard).
	// It sets a label, beside the text.
	Tier string
}

// newMark is the mark after a path the task creates.
const newMark = "(new)"

// textMax bounds the text of one task: a body the code hosts and trackers
// take whole, and the most an agent is given in one task block.
const textMax = 10000

// Form is f as the one task format's record, its text as the writer
// writes it, and every problem with it,
// each with its fix ("Done when, item 2: it is empty. Write one result
// someone can check, or remove it"). What the writer refuses is refused
// here with its words; on top, a task needs a Done when list, and Done when
// may hold only its list.
func (f Fields) Form() (taskform.Task, string, []string) {
	t := taskform.Task{Title: f.Title, What: f.What, HowToCheck: f.HowToCheck, NotInTask: f.NotInTask,
		After: f.After, Design: f.Design, Extra: f.Lines}
	var problems []string
	items, ok := doneItems(f.DoneWhen)
	if !ok {
		problems = append(problems, "Done when: a line starts another part of the task (such as Paths, After or How to check). Send that part in its own field, and only the list of results here")
	}
	t.DoneWhen = items
	for _, p := range f.Paths {
		name, isNew := strings.CutSuffix(strings.TrimSpace(p), newMark)
		t.Paths = append(t.Paths, taskform.Path{Name: strings.TrimSpace(name), New: isNew})
	}
	body, err := taskform.Write(t)
	if err != nil {
		problems = append(problems, writeProblems(err)...)
	}
	if err == nil && utf8.RuneCountInString(body) > textMax {
		problems = append(problems, "The task's text is longer than 10,000 characters. Shorten What, Done when or How to check, or split the task in two")
	}
	if len(problems) > 0 {
		return t, "", problems
	}
	return t, body, nil
}

// doneItems reads Done when as its list, as the task reader reads it under
// a "Done when:" label. ok is false when a line starts another part of the
// task, which the reader would take out of the list.
func doneItems(s string) (items []string, ok bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, true
	}
	r := taskform.Read("Done when:\n" + s)
	only := r.What == "" && r.HowToCheck == "" && r.NotInTask == "" && r.Design == "" && len(r.Extra) == 0 &&
		len(r.Paths) == 0 && len(r.After) == 0 && r.PathsUnread == "" && r.Unplaced == ""
	return r.DoneWhen, only
}

// writeProblems are the writer's refusals in err, one line each.
func writeProblems(err error) []string {
	errs := []error{err}
	if j, ok := err.(interface{ Unwrap() []error }); ok {
		errs = j.Unwrap()
	}
	var out []string
	for _, e := range errs {
		var fe *taskform.Error
		if errors.As(e, &fe) {
			out = append(out, fe.Field+": "+fe.Problem+". "+sentence(fe.Fix))
		} else {
			out = append(out, e.Error())
		}
	}
	return out
}

// plainOr is s for a message: at most 40 characters of plain text, "?"
// otherwise.
func plainOr(s string) string {
	s = strings.TrimSpace(s)
	if !taskhelp.PlainText(s) {
		return "?"
	}
	if r := []rune(s); len(r) > 40 {
		return string(r[:40]) + "…"
	}
	return s
}
