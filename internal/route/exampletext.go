package route

import "strings"

// The example text (#1793): "Write a first task" starts a new issue from a
// ready example. Its first line is ExampleMark. While a task still holds that
// line nobody has written the task yet, so it isn't handed out: the person
// replaces the text, and the task is free at once.

// ExampleMark is the first line of every example task. The text is data a
// person edits away: only this exact line counts, and only on a line of its
// own.
const ExampleMark = "Example: replace this text with your own task before agents take it."

// SkipExampleText is Skip.Kind of a task that still holds the example text.
const SkipExampleText = "example_text"

// ExampleTextWaits is the Queued.WaitsFor of a task that still holds the
// example text.
const ExampleTextWaits = "a person: the task still has the example text"

// exampleTextSays is the Skip's words, and the notice Up next shows.
const exampleTextSays = "This task still has the example text."

// ExampleTextSays is what a task that still holds the example text is told.
func ExampleTextSays() string { return exampleTextSays }

// HasExampleText reports whether body still holds ExampleMark on a line of
// its own.
func HasExampleText(body string) bool {
	for _, line := range strings.Split(body, "\n") {
		if strings.TrimSpace(line) == ExampleMark {
			return true
		}
	}
	return false
}

// Example is one ready example task of "Write a first task".
type Example struct{ ID, Title, Text string }

// Examples are the three ready examples a new first task starts from.
var Examples = []Example{
	{"fix", "A small fix", "Fix one small thing that is wrong. Say what you see and what it should do."},
	{"tests", "Add a test", "Add a test for one behaviour that has none. Say which behaviour."},
	{"docs", "Improve a doc", "Make one page of the docs clearer. Say which page and what confuses people."},
}

// ExampleBody is the text of a new task that starts from the example named
// id: ExampleMark on the first line, what to write, and paths as the Paths:
// line when given. ok is false for any other name.
func ExampleBody(id, paths string) (body string, ok bool) {
	for _, e := range Examples {
		if e.ID != id {
			continue
		}
		body = ExampleMark + "\n\n" + e.Text + "\n\nDone when: say how to tell it's done.\n"
		if paths != "" {
			body += "\nPaths: " + paths + "\n"
		}
		return body, true
	}
	return "", false
}
