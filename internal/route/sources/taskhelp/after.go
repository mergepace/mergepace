package taskhelp

import (
	"regexp"
	"slices"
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
var AfterLine = regexp.MustCompile(`(?i)^\s*(?:[-*+]\s*)?(?:\[[ xX]\]\s*)?(?:\*\*)?(?:after|depends\s+on)(?:\*\*)?\s*:?\s*(?:\*\*)?\s*(.*)$`)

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
	out, _ := ParseAfterChecked(body)
	if len(out) > MaxAfter {
		out = out[:MaxAfter]
	}
	return out
}

// TooManyAfterRefs says the After lines of body hold more than MaxAfter
// distinct refs, which ParseAfterRefs would cut.
func TooManyAfterRefs(body string) bool {
	refs, _ := ParseAfterChecked(body)
	return len(refs) > MaxAfter
}

// ParseAfterChecked is ParseAfterRefs without the cap, and also gives the
// text of the first After: line that names no ref it can read ("" when every
// one was read). The colon is needed for that: "After the fix lands" in a
// sentence is no After line. "After:" alone, or with none, n/a or tbd, means
// the task waits for nothing.
func ParseAfterChecked(body string) (refs []string, unread string) {
	seen := map[string]bool{}
	lines := strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n")
	for i := 0; i < len(lines); i++ {
		m := AfterLine.FindStringSubmatch(lines[i])
		if m == nil {
			continue
		}
		colon := strings.Contains(strings.TrimSuffix(lines[i], m[1]), ":")
		text := m[1]
		// A list under "After:" with nothing after the colon: its items.
		if colon && strings.TrimSpace(text) == "" {
			for i+1 < len(lines) {
				b := bullet.FindStringSubmatch(lines[i+1])
				if b == nil {
					break
				}
				text += " , " + item(b[1])
				i++
			}
		}
		got, bad := afterLine(text, colon)
		for _, w := range got {
			if !seen[w] {
				seen[w] = true
				refs = append(refs, w)
			}
		}
		if bad && unread == "" {
			unread = strings.Trim(strings.Join(strings.Fields(text), " "), " ,")
			if len(unread) > maxExtRef {
				unread = unread[:maxExtRef]
			}
			unread = strings.ToValidUTF8(unread, "")
		}
	}
	return refs, unread
}

// afterLine reads one After line's text. bad is true when the line has text
// but no ref that can be read.
func afterLine(text string, colon bool) (refs []string, bad bool) {
	text = OutsideNotes(linkRefs(text))
	words := strings.FieldsFunc(text, func(c rune) bool { return c == ',' || c == ' ' || c == '\t' })
	// A word before a number ("issue #8", "ticket ENG-4") is no ref.
	words = slices.DeleteFunc(words, func(w string) bool { return afterNoise[strings.ToLower(AfterWord(w))] })
	if len(words) == 0 {
		return nil, false
	}
	readable := func(w string) bool { return TaskRef.MatchString(w) || (colon && isExtRef(w)) }
	if !readable(AfterWord(words[0])) {
		if !colon || noAfter[strings.ToLower(AfterWord(words[0]))] {
			return nil, false
		}
		return nil, true
	}
	for _, w := range words {
		if w = AfterWord(w); readable(w) {
			refs = append(refs, w)
		}
	}
	return refs, false
}

// afterNoise are the plain words that may stand before a number on an After
// line: "After: issue #8".
var afterNoise = map[string]bool{"issue": true, "issues": true, "task": true, "tasks": true, "ticket": true, "tickets": true}

// noAfter are the words that mean "nothing to wait for" on an After: line.
var noAfter = map[string]bool{"none": true, "n/a": true, "na": true, "-": true, "tbd": true, "nothing": true, "no": true, "?": true}

// issueLink matches the address of an issue or pull request of a code host:
// "https://host/owner/name/issues/8", GitLab's "/-/issues/8" included.
var issueLink = regexp.MustCompile(`https?://[^\s)\]>]*/(?:issues|pull|merge_requests)/(` + RefDigits + `)(?:[/?#][^\s)\]>]*)?`)

// mdLink matches "[text](address)" and "<address>".
var mdLink = regexp.MustCompile(`\[[^\]\n]{0,300}\]\(([^)\s]{1,500})\)|<(https?://[^>\s]{1,500})>`)

// linkRefs writes each link to an issue as its "#N", the way a code host
// shows a pasted one, and a "[text](address)" that isn't one as its text.
func linkRefs(s string) string {
	s = mdLink.ReplaceAllStringFunc(s, func(l string) string {
		if m := issueLink.FindStringSubmatch(l); m != nil {
			return " #" + m[1] + " "
		}
		if i := strings.Index(l, "]("); l[0] == '[' && i > 0 {
			return " " + l[1:i] + " "
		}
		return " "
	})
	return issueLink.ReplaceAllString(s, " #$1 ")
}
