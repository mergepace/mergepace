package stuck

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// FlakyTask is an open task for agents that may be about a flaky test: its
// ref, its title and, when known, its link. Facts.FlakyTasks lists them.
type FlakyTask struct {
	Ref   string // e.g. "#42"
	Title string
	URL   string
}

// maxFlakyTasks caps how many open tasks are read for matching, so a very
// long list never grows the work.
const maxFlakyTasks = 500

// beingFixedFix is the lead-in of a flaky_test item's fix when an open task
// already names its test or job.
const beingFixedFix = "Being fixed: "

// taskFor returns the first open task whose title names name (a test or CI
// job) as a whole word, comparing without case. A name that is empty or
// shorter than 4 characters never matches, so a short word can't link an
// unrelated task. Titles are outside text: only compared, never followed.
func taskFor(tasks []FlakyTask, name string) (FlakyTask, bool) {
	name = strings.TrimSpace(name)
	if len(name) < 4 {
		return FlakyTask{}, false
	}
	for i, t := range tasks {
		if i >= maxFlakyTasks {
			break
		}
		if containsWord(t.Title, name) {
			return t, true
		}
	}
	return FlakyTask{}, false
}

// containsWord says whether s holds word, case-insensitively, with no
// letter, digit or underscore on either side.
func containsWord(s, word string) bool {
	s, word = strings.ToLower(s), strings.ToLower(word)
	for from := 0; ; {
		i := strings.Index(s[from:], word)
		if i < 0 {
			return false
		}
		start, end := from+i, from+i+len(word)
		if !wordChar(s, start-1, false) && !wordChar(s, end, true) {
			return true
		}
		from = start + 1
	}
}

// wordChar says whether the rune at (or, going back, ending at) byte i of s
// is part of a word.
func wordChar(s string, i int, forward bool) bool {
	var r rune
	switch {
	case forward && i < len(s):
		r, _ = utf8.DecodeRuneInString(s[i:])
	case !forward && i >= 0:
		r, _ = utf8.DecodeLastRuneInString(s[:i+1])
	default:
		return false
	}
	return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r)
}
