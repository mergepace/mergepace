package taskform

import (
	"fmt"
	"strings"

	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/route/sources/taskhelp"
)

// Error is one refusal of Write: the field, what is wrong and how to fix it,
// in plain words.
type Error struct {
	Field   string
	Problem string
	Fix     string
}

func (e *Error) Error() string { return e.Field + ": " + e.Problem + ". " + e.Fix }

// Write gives the task's text in the layout of the design:
//
//	What and why.
//
//	Done when:
//	- [ ] One result someone can check
//
//	How to check: …
//	Not in this task: …
//
//	After: #12
//	Paths: a.go, b.go (new)
//	Design: …
//
// It refuses (every refusal, joined, each an *Error) what the reader would
// misread: a field with a line that starts a label of the format or that
// the file or ref parsers read, a path or ref that doesn't read back the
// same, and a missing Title, What or Done when. Paths may be empty: Mergepace
// can fill them in later.
func Write(t Task) (string, error) {
	var errs []error
	refuse := func(e *Error) { errs = append(errs, e) }
	title := strings.TrimSpace(t.Title)
	if title == "" {
		refuse(&Error{"Title", "it is empty", "say the result in a few words"})
	} else {
		checkText(refuse, "Title", title, true)
	}
	what := strings.TrimSpace(t.What)
	if what == "" {
		refuse(&Error{"What", "it is empty", "say what and why in 1 to 3 sentences"})
	} else {
		checkText(refuse, "What", what, false)
	}
	var items []string
	for i, d := range t.DoneWhen {
		d = strings.TrimSpace(d)
		field := fmt.Sprintf("Done when, item %d", i+1)
		switch {
		case d == "":
			refuse(&Error{field, "it is empty", "write one result someone can check, or remove it"})
		case strings.Contains(d, "\n"):
			refuse(&Error{field, "it spans more than one line", "make it one line, or split it into two results"})
		default:
			checkText(refuse, field, d, true)
			items = append(items, d)
		}
	}
	if len(t.DoneWhen) == 0 {
		refuse(&Error{"Done when", "it has no results", "list at least one result someone can check"})
	}
	how, not := strings.TrimSpace(t.HowToCheck), strings.TrimSpace(t.NotInTask)
	for _, f := range []struct{ name, text string }{{"How to check", how}, {"Not in this task", not}} {
		checkText(refuse, f.name, f.text, false)
		if strings.Contains(f.text, "\n\n") {
			refuse(&Error{f.name, "it has a blank line", "keep it in one paragraph"})
		}
	}
	design := strings.TrimSpace(t.Design)
	checkText(refuse, "Design", design, true)
	paths := pathsLine(refuse, t.Paths)
	after := afterLine(refuse, t.After)
	var extra []string
	for _, x := range t.Extra {
		x = strings.TrimSpace(x)
		if !extraLine.MatchString(x) || strings.Contains(x, "\n") {
			refuse(&Error{"Extra line", fmt.Sprintf("%q is not a label, a colon and a value", x), "write it like \"Home: Rules › Agents\" on one line"})
			continue
		}
		if _, _, isLabel := labelOf(x); isLabel {
			refuse(&Error{"Extra line", fmt.Sprintf("%q starts a label that Mergepace reads itself", x), "use that label's own field instead"})
			continue
		}
		checkText(refuse, "Extra line", x, true)
		extra = append(extra, x)
	}
	if len(errs) > 0 {
		return "", joinErrors(errs)
	}
	var b strings.Builder
	b.WriteString(what + "\n\nDone when:\n")
	for _, d := range items {
		b.WriteString("- [ ] " + d + "\n")
	}
	if how != "" || not != "" {
		b.WriteString("\n")
		if how != "" {
			b.WriteString("How to check: " + how + "\n")
		}
		if not != "" {
			b.WriteString("Not in this task: " + not + "\n")
		}
	}
	tail := []string{}
	if after != "" {
		tail = append(tail, "After: "+after)
	}
	if paths != "" {
		tail = append(tail, "Paths: "+paths)
	}
	if design != "" {
		tail = append(tail, "Design: "+design)
	}
	tail = append(tail, extra...)
	if len(tail) > 0 {
		b.WriteString("\n" + strings.Join(tail, "\n") + "\n")
	}
	return b.String(), nil
}

type joined []error

func (j joined) Error() string {
	parts := make([]string, len(j))
	for i, e := range j {
		parts[i] = e.Error()
	}
	return strings.Join(parts, "\n")
}

func (j joined) Unwrap() []error { return j }

func joinErrors(errs []error) error { return joined(errs) }

// checkText refuses text with a line the parsers take for one of theirs, a
// character that isn't plain, or (oneLine) a line break.
func checkText(refuse func(*Error), field, text string, oneLine bool) {
	if oneLine && strings.Contains(text, "\n") {
		refuse(&Error{field, "it spans more than one line", "make it one line"})
		return
	}
	for n, line := range splitLines(text) {
		where := field
		if !oneLine {
			where = fmt.Sprintf("%s, line %d", field, n+1)
		}
		if !taskhelp.PlainText(strings.ReplaceAll(line, "\t", " ")) {
			refuse(&Error{where, "it has a control or invisible character", "remove it"})
		}
		if l, _, ok := labelOf(line); ok {
			refuse(&Error{where, fmt.Sprintf("the line starts with %q, which Mergepace reads as a label of the task", l+":"),
				"reword it so it doesn't start with a label; put files in Paths and refs in After"})
		} else if len(route.ParsePaths(line)) > 0 || len(route.ParseAfterRefs(line)) > 0 || taskhelp.DoneWhen(line, 100) != "" {
			refuse(&Error{where, "Mergepace would read this line as the task's files, refs or Done when",
				"reword it so it doesn't start with Paths, Files, After, Depends on or Done when"})
		}
	}
}

// pathsLine is the text after "Paths: ", or "" when there are none. It
// refuses a path that doesn't read back the same.
func pathsLine(refuse func(*Error), paths []Path) string {
	var parts []string
	seen := map[string]bool{}
	for _, p := range paths {
		name := strings.TrimSpace(p.Name)
		entry := name
		if p.New {
			entry += " (new)"
		}
		got, unread := taskhelp.ParsePathsChecked("Paths: " + entry)
		switch {
		case name == "" || !taskhelp.ValidPath(name):
			refuse(&Error{"Paths", fmt.Sprintf("%q is not a path Mergepace accepts", name), taskhelp.PathRule})
		case len(got) != 1 || got[0] != name || unread != "":
			refuse(&Error{"Paths", fmt.Sprintf("%q would not read back the same (a space, comma or bracket splits it)", name),
				"use a path without spaces, commas or a leading ./, or a glob that covers it"})
		case seen[name]:
			refuse(&Error{"Paths", fmt.Sprintf("%q is listed twice", name), "list each path once"})
		default:
			seen[name] = true
			parts = append(parts, entry)
		}
	}
	if len(paths) > taskhelp.MaxPaths {
		refuse(&Error{"Paths", fmt.Sprintf("there are %d paths, and %d is the most", len(paths), taskhelp.MaxPaths), "use a folder or glob that covers several files"})
	}
	return strings.Join(parts, ", ")
}

// afterLine is the text after "After: ", or "". It refuses a ref the
// reader would not give back.
func afterLine(refuse func(*Error), refs []string) string {
	var parts []string
	for _, r := range refs {
		r = strings.TrimSpace(r)
		if got := route.ParseAfterRefs("After: " + r); len(got) != 1 || got[0] != r {
			refuse(&Error{"After", fmt.Sprintf("%q is not a task ref Mergepace can read", r), "use the task's own ref, like #12 or ENG-4"})
			continue
		}
		parts = append(parts, r)
	}
	if len(refs) > route.MaxAfter {
		refuse(&Error{"After", fmt.Sprintf("there are %d refs, and %d is the most", len(refs), route.MaxAfter), "wait for the last task of the chain, which waits for the others"})
	}
	return strings.Join(parts, ", ")
}
