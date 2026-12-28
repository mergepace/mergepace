// Package wording holds the small text helpers every page, message and
// CLI line uses: counts with the right noun ("1 task", "3 tasks"), lists
// as people read them ("a, b and c"), "and N more", text cut to a length,
// numbers with thousands separators and short commit SHAs. Use these
// instead of writing another copy (AGENTS.md, "Build once, reuse
// everywhere").
package wording

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Plural is one when n is 1, many otherwise: "is" or "are".
func Plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// Count is n and the noun that fits it: "1 pattern" or "21 patterns".
func Count(n int, one, many string) string {
	return strconv.Itoa(n) + " " + Plural(n, one, many)
}

// AndList is xs as people read them: "", "a", "a and b", "a, b and c".
func AndList(xs []string) string { return join(xs, " and ") }

// OrList is xs as a choice: "", "a", "a or b", "a, b or c".
func OrList(xs []string) string { return join(xs, " or ") }

func join(xs []string, last string) string {
	if len(xs) < 2 {
		return strings.Join(xs, "")
	}
	return strings.Join(xs[:len(xs)-1], ", ") + last + xs[len(xs)-1]
}

// AndMore is names followed by how many more there are: "a, b and 3 more"
// when more is above 0, AndList(names) otherwise.
func AndMore(names []string, more int) string {
	if more <= 0 {
		return AndList(names)
	}
	return strings.Join(names, ", ") + fmt.Sprintf(" and %d more", more)
}

// Clip cuts s to at most n bytes, on a character boundary, for a field
// with a size limit. Nothing is added to show the cut.
func Clip(s string, n int) string {
	if n <= 0 {
		return ""
	}
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// Shorten cuts s to its first n characters and adds "…" when it was
// longer, for quoting a value in a message.
func Shorten(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:max(n, 0)]) + "…"
}

// AtWord is s as one line of at most most characters: cut at the end of a
// whole word, with "…", when it is longer. Text without spaces near the end
// (Japanese, a long address) is cut between two characters, never inside one
// made of several parts.
func AtWord(s string, most int) string {
	r := []rune(strings.Join(strings.Fields(s), " "))
	if len(r) <= most {
		return string(r)
	}
	end := most - 1 // room for the mark
	for i := end; i > most/2; i-- {
		if r[i] == ' ' {
			return strings.TrimRight(string(r[:i]), " ,;:(–—-") + "…"
		}
	}
	joined := func(c rune) bool { return unicode.In(c, unicode.M) || c == '\u200d' || c >= 0x1F3FB && c <= 0x1F3FF }
	for end > 1 && (joined(r[end]) || r[end-1] == '\u200d') {
		end--
	}
	return string(r[:end]) + "…"
}

// Thousands is n with thousands separators: 4,600.
func Thousands(n int) string {
	s := strconv.Itoa(n)
	start := 0
	if n < 0 {
		start = 1
	}
	for i := len(s) - 3; i > start; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

// ShortSHA is a commit SHA cut to its first n characters, as messages
// show it; a shorter one is returned whole.
func ShortSHA(sha string, n int) string {
	if len(sha) > n {
		return sha[:n]
	}
	return sha
}

// NotTaskFix is what Needs you offers for issues that aren't tasks for
// agents, the same choices wherever one is named (the report's "Waiting on
// one task" too).
func NotTaskFix(refs []string) string {
	return "Do " + AndList(refs) + ", make it a task, or remove it from the After: line."
}
