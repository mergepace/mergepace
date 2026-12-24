package taskhelp

import (
	"regexp"
	"strings"
)

// The After: line, read in one place: the router and the task format
// (internal/taskform) both use it. A ref of another tracker needs the colon,
// so "After UTF-8 decoding" in a sentence never makes a task wait.

// MaxAfter is the most refs one task's After lines give.
const MaxAfter = 10

// RefDigits is the issue number in a "#12" ref: no leading zero, at most 9
// digits.
const RefDigits = `[1-9][0-9]{0,8}`

// TaskRef is a GitHub issue ref: "#12".
var TaskRef = regexp.MustCompile(`^(?:#(` + RefDigits + `))$`)

// AfterLine matches "After: #31", "Depends on: #31, #40" and the same with
// a list marker, bold or no colon, on a line of its own. The refs follow.
var AfterLine = regexp.MustCompile(`(?i)^\s*(?:[-*+]\s*)?(?:\*\*)?(?:after|depends\s+on)(?:\*\*)?\s*:?\s*(?:\*\*)?\s*(.*)$`)

// RefStart matches a word that starts like a ref ("#31", "#0"): a line whose
// text starts with one is an After line.
var RefStart = regexp.MustCompile(`^#[0-9]`)

// extRefShape is the form of a tracker ref on an After: line: "ENG-12",
// "CU-86abc12" or "group/project#12".
var extRefShape = regexp.MustCompile(`^(?:[A-Za-z0-9_.-]+/)*(?:[A-Z][A-Z0-9_]*-[0-9A-Za-z]*[0-9][0-9A-Za-z]*|[A-Za-z][A-Za-z0-9_.-]*#[0-9]+)$`)

// maxExtRef is the longest ref read from an After: line.
const maxExtRef = 200

func isExtRef(w string) bool { return len(w) <= maxExtRef && extRefShape.MatchString(w) }

// AfterWord is a word of an After line with the marks around a ref taken
// off: backticks, bold and quotes, a possessive ("#31's") and closing
// punctuation.
func AfterWord(w string) string {
	w = strings.Trim(w, "`*\"'")
	w = strings.TrimSuffix(strings.TrimSuffix(w, "'s"), "’s")
	return strings.Trim(strings.TrimRight(w, ".;:!?"), "`*\"'")
}

// OutsideNotes is text with its notes in brackets ("(…)") blanked out. A
// note still open at the end runs to the end; a stray ")" closes nothing,
// so the words after it still count.
func OutsideNotes(text string) string {
	var b strings.Builder
	depth := 0
	for _, c := range text {
		switch {
		case c == '(':
			depth++
			b.WriteRune(' ')
		case c == ')':
			depth = max(depth-1, 0)
			b.WriteRune(' ')
		case depth > 0:
			b.WriteRune(' ')
		default:
			b.WriteRune(c)
		}
	}
	return b.String()
}

// ParseAfterRefs reads the refs of the After and Depends on lines of body:
// "After: #12, ENG-4". A line counts when its text starts with a ref; a ref
// that isn't a GitHub issue's counts only on a line with the colon. At most
// MaxAfter refs.
func ParseAfterRefs(body string) []string {
	out := afterRefsAll(body)
	if len(out) > MaxAfter {
		out = out[:MaxAfter]
	}
	return out
}

// TooManyAfterRefs says the After lines of body hold more than MaxAfter
// distinct refs, which ParseAfterRefs would cut.
func TooManyAfterRefs(body string) bool { return len(afterRefsAll(body)) > MaxAfter }

func afterRefsAll(body string) []string {
	var out []string
	seen := map[string]bool{}
	for _, line := range strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n") {
		m := AfterLine.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		colon := strings.Contains(strings.TrimSuffix(line, m[1]), ":")
		words := strings.FieldsFunc(OutsideNotes(m[1]), func(c rune) bool { return c == ',' || c == ' ' || c == '\t' })
		if len(words) == 0 {
			continue
		}
		if first := AfterWord(words[0]); !TaskRef.MatchString(first) && !(colon && isExtRef(first)) {
			continue
		}
		for _, w := range words {
			w = AfterWord(w)
			if (!TaskRef.MatchString(w) && !(colon && isExtRef(w))) || seen[w] {
				continue
			}
			seen[w] = true
			out = append(out, w)
		}
	}
	return out
}
