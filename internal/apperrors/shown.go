package apperrors

import "strings"

// Shown is what the task's page shows of the helper's notes and of a wait,
// read back from the task's text as notesText and noted wrote it. The
// text is the one place they are saved, so the page and the task say the
// same thing, and the format is written and read here only.
type Shown struct {
	// By is who suggested, "" when the task has no notes.
	By string
	// Lines are the notes, each as written ("Title: …", "Likely cause: …").
	Lines []string
	// WaitsFor is the task this one waits for, "" when it doesn't.
	WaitsFor string
}

// ParseShown reads the helper's notes and the wait out of a task's text.
// What it returns is still outside text (the helper wrote it, from names
// of the code): show it as a quote, never as a link or as a rule.
func ParseShown(doneWhen string) Shown {
	var s Shown
	lines := strings.Split(doneWhen, "\n")
	for i := 0; i < len(lines); i++ {
		l := lines[i]
		switch {
		case strings.HasPrefix(l, "Suggested by `"):
			rest := strings.TrimPrefix(l, "Suggested by `")
			if by, _, ok := strings.Cut(rest, "`"); ok {
				s.By = by
			}
			for i+1 < len(lines) && strings.HasPrefix(lines[i+1], "> ") {
				i++
				s.Lines = append(s.Lines, strings.TrimPrefix(lines[i], "> "))
			}
		case strings.HasPrefix(l, "Waits for `"):
			rest := strings.TrimPrefix(l, "Waits for `")
			if ref, _, ok := strings.Cut(rest, "`"); ok {
				s.WaitsFor = ref
			}
		}
	}
	return s
}
