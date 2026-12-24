package message

import (
	"strings"

	"github.com/mergepace/mergepace/internal/taskform"
)

// TaskIssue is an issue Mergepace opens that is also a task, in the one
// task layout (docs/design/tasks, "One task format"; docs/design/messages,
// "Issue opened by Mergepace"): what was seen, the proof (one line, as the
// caller formats it, or ""), Next, then Done when with the lines the task
// list reads (Paths, After), then the fold for engineers and the small
// line at the very end.
//
// The task fields come from t: DoneWhen, Paths, After, HowToCheck and the
// rest, written by taskform.Write, so no second place builds these lines.
// t.Title is the issue's title and t.What is left empty: it is made from m
// (Why, proof, Next). It refuses what taskform.Write refuses; the caller
// then writes a plain Issue, which the task check sends to a person.
func TaskIssue(m Message, proof string, t taskform.Task) (Rendered, error) {
	t.What = join(sentence(m.Why), proof, m.next())
	text, err := taskform.Write(t)
	if err != nil {
		return Rendered{}, err
	}
	return Rendered{Title: t.Title, Body: join(strings.TrimRight(text, "\n"), fold(m.Detail), sub("Opened by Mergepace", m.Links))}, nil
}
