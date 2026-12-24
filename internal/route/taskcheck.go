package route

import (
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/mergepace/mergepace/internal/taskcheck"
	"github.com/mergepace/mergepace/internal/taskform"
)

// CheckTask is what taskcheck reads for t.
func CheckTask(t Task) taskcheck.Task {
	c := taskcheck.Task{Body: t.checkText(), Paths: slices.Clone(t.Paths)}
	for _, a := range t.after {
		if n, err := strconv.Atoi(strings.TrimPrefix(a, "#")); err == nil {
			c.After = append(c.After, n)
		}
	}
	return c
}

// checkText is the text taskcheck reads: CheckText, or for a task with none
// (Mergepace's own list) its DoneWhen, as a "Done when" line.
func (t Task) checkText() string {
	if t.CheckText != "" || strings.TrimSpace(t.DoneWhen) == "" {
		return t.CheckText
	}
	return CutCheckText("Done when: " + strings.Join(strings.Fields(t.DoneWhen), " "))
}

// CutCheckText is body cut to MaxCheckText at a character boundary, for
// Task.CheckText.
func CutCheckText(body string) string {
	if len(body) <= MaxCheckText {
		return body
	}
	body = body[:MaxCheckText]
	for len(body) > 0 && !utf8.ValidString(body) {
		body = body[:len(body)-1]
	}
	return body
}

// Form is the task's text read as the one task format: what an agent gets
// beside the title and link. Outside text: data only.
func (t Task) Form() taskform.Task { return taskform.Read(t.BodyText()) }
