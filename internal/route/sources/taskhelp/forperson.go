package taskhelp

import (
	"regexp"
	"strings"
)

// The For: line, read in one place next to After: and Paths: so every task
// source reads it the same way. "For: a person" says a task may change but
// only a person does it, so no builder is started for it. The line only holds
// work back: it allows nothing.

// forPersonLine matches "For: a person" on a line of its own, in any case,
// with a list marker or bold around it. Any other value after "For:" is no
// match.
var forPersonLine = regexp.MustCompile(`(?i)^\s*(?:[-*+]\s*)?(?:\*\*)?for(?:\*\*)?\s*:\s*(?:\*\*)?\s*a\s+person\s*\.?\s*(?:\*\*)?\s*$`)

// ParseForPerson says whether text has a "For: a person" line outside its
// code blocks (fenced by ``` or ~~~).
func ParseForPerson(text string) bool {
	fence := ""
	for _, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		t := strings.TrimSpace(line)
		if mark := fenceOf(t); mark != "" {
			switch {
			case fence == "":
				fence = mark
			case strings.HasPrefix(t, fence):
				fence = ""
			}
			continue
		}
		if fence == "" && forPersonLine.MatchString(line) {
			return true
		}
	}
	return false
}

// fenceOf is the fence a line starts with ("```" or "~~~"), or "".
func fenceOf(t string) string {
	for _, f := range []string{"```", "~~~"} {
		if strings.HasPrefix(t, f) {
			return f
		}
	}
	return ""
}
