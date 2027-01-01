// Package taskform is the one format of a task: a record of fields, one
// writer that turns it into text and one reader that turns text back into
// the record (docs/design/tasks, "One task format").
//
// It is pure: no store, no page, no vendor name. A task source turns its
// platform's markup into plain text first and calls Read; it calls Write for
// the text to store. Files come from taskhelp.ParsePaths and refs from
// taskhelp.ParseAfterRefs, so no parser is copied here.
package taskform

import (
	"regexp"
	"strings"
)

// Path is a file or glob a task may change. New marks one the task creates,
// written "(new)" after it.
type Path struct {
	Name string
	New  bool
}

// Task is one task as a record. Title is kept beside the text (a platform's
// own title field), so Write and Read leave it out of the text.
type Task struct {
	Title      string
	What       string   // what and why, 1 to 3 sentences
	DoneWhen   []string // each line is one result someone can check
	HowToCheck string
	NotInTask  string
	After      []string // refs of the tasks it waits for
	Paths      []Path
	Design     string
	// Extra holds lines a repository asks for ("Home: …", "Parts: …") and
	// "Repository: …", kept as written, one per entry.
	Extra []string
	// PathsUnread is set by Read: the Paths entry that could not be read, or
	// "" (taskhelp.ParsePathsChecked). Write ignores it.
	PathsUnread string
	// Unplaced is set by Read: text that fits no field, word for word. Write
	// ignores it, so changing a task never rewrites what Mergepace could not
	// place.
	Unplaced string
}

// The labels of the format. They are English in every language, as
// Mergepace reads them.
const (
	labelDoneWhen = "done when"
	labelHow      = "how to check"
	labelNot      = "not in this task"
	labelPaths    = "paths"
	labelFiles    = "files"
	labelAfter    = "after"
	labelDepends  = "depends on"
	labelDesign   = "design"
	labelRepo     = "repository"
)

// labelLine matches a line that starts one of the labels: with its colon
// ("Paths: a.go", "- **After:** #1"), or on a line of its own as a heading
// ("## Paths") or in bold ("**Done when**").
var labelLine = regexp.MustCompile(`(?i)^\s*(?:[-*+]\s+)?(?:\[[ xX]\]\s*)?(?:(#{1,6})\s*)?(?:\*\*|__)?\s*(done when|how to check|not in this task|paths?|files|after|depends on|design|repository)\s*(?:\*\*|__)?\s*(:)?\s*(?:\*\*|__)?\s*(.*)$`)

// labelOf says which label a line starts, lower case, and the text after it.
func labelOf(line string) (label, rest string, ok bool) {
	m := labelLine.FindStringSubmatch(line)
	if m == nil {
		return "", "", false
	}
	// Without a colon only a label on a line of its own counts: a heading
	// ("## Done when") or bold ("**Done when**"); "Done when the tests
	// pass." is a sentence.
	alone := strings.TrimSpace(m[4]) == "" && (m[1] != "" || strings.ContainsAny(line, "*_"))
	if m[3] == "" && !alone {
		return "", "", false
	}
	label = strings.ToLower(m[2])
	if label == "path" { // "Path:" is read as "Paths:"
		label = labelPaths
	}
	return label, strings.TrimSpace(m[4]), true
}

// extraLine is a line a repository asks for: a capitalised label, a colon
// and a value ("Home: Agents › Builders").
var extraLine = regexp.MustCompile(`^[A-Z][A-Za-z ]{0,30}:\s*\S`)

// listItem matches a bullet ("-", "*" or "+") and gives the text after it.
var listItem = regexp.MustCompile(`^\s*[-*+](?:$|\s+(.*)$)`)

// box is a task box at the start of an item.
var box = regexp.MustCompile(`^\[[ xX]\]\s*`)

func isBlank(s string) bool { return strings.TrimSpace(s) == "" }

func splitLines(s string) []string {
	return strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
}
