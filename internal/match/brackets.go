package match

import (
	"path"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Square brackets are a class of letters in a pattern ("[0-9]"), and plain
// letters in the names many web frameworks give their pages
// ("app/[slug]/page.tsx"). A pattern reads them both ways: it matches what
// the class does, and its own text. So a name that is in the repository
// always matches itself, whoever wrote the pattern (a person, the folder
// picker, CODEOWNERS, a task's Paths line), and no pattern matches less than
// its class says (#1770).

// matchSeg reports whether s, one segment of a path, matches pat, one
// segment of a pattern.
func matchSeg(pat, s string) bool {
	ok, err := path.Match(pat, s)
	if ok || err != nil { // a pattern that can't be read never matches
		return ok && err == nil
	}
	if !strings.Contains(pat, "[") {
		return false
	}
	ok, err = path.Match(plainBrackets(pat), s)
	return ok && err == nil
}

// plainBrackets is pat with every "[" read as that letter ("]" alone is one
// already).
func plainBrackets(pat string) string {
	var b strings.Builder
	for i := 0; i < len(pat); i++ {
		switch pat[i] {
		case '\\':
			b.WriteByte(pat[i])
			if i++; i < len(pat) {
				b.WriteByte(pat[i])
			}
			continue
		case '[':
			b.WriteByte('\\')
		}
		b.WriteByte(pat[i])
	}
	return b.String()
}

// bracketName is a segment that is a name in brackets, as frameworks write
// one: "[slug]", "[...rest]", "[[lang]]", alone or before an ending
// ("[id].tsx"). Its groups are the dots and the name.
var bracketName = regexp.MustCompile(`^\[(\[)?(\.\.\.)?([\p{L}_][\p{L}\p{N}_=-]*)\](\])?(?:\.[^*?\[\]\\]*)?$`)

// named reports whether segment s is a name in brackets rather than a class
// of letters: "[slug]" is, "[0-9]", "[a-z]" and "[^x]" aren't.
func named(s string) bool {
	m := bracketName.FindStringSubmatch(s)
	if m == nil || (m[1] == "") != (m[4] == "") {
		return false
	}
	return m[1] != "" || m[2] != "" || loneLetters(m[3]) > 1
}

// loneLetters counts the letters of a class that aren't the ends of a range
// ("a-z"), or each the next of the one before ("abc", a class too).
func loneLetters(class string) int {
	n, before := 0, rune(-2)
	for class != "" {
		lo, size := utf8.DecodeRuneInString(class)
		class = class[size:]
		if rest, ok := strings.CutPrefix(class, "-"); ok && rest != "" {
			if hi, size := utf8.DecodeRuneInString(rest); lo < hi {
				class = rest[size:]
				continue
			}
		}
		if unicode.IsLetter(lo) && lo != before+1 {
			n++
		}
		before = lo
	}
	return n
}

// WildSegment reports whether s, one segment of a path, is a pattern: it
// holds "*", "?" or a class of letters. A name in brackets ("[slug]") isn't
// one. Claims use it, so tasks on "app/[slug]" and "app/[id]" don't wait for
// each other. Where a wrong answer would let more through (may this pattern
// reach a risky file?), look for the characters themselves instead.
func WildSegment(s string) bool {
	return strings.ContainsAny(s, "*?[") && !named(s)
}

// Wild reports whether a segment of p is a pattern (WildSegment).
func Wild(p string) bool {
	if !strings.ContainsAny(p, "*?[") {
		return false
	}
	for s := range strings.SplitSeq(p, "/") {
		if WildSegment(s) {
			return true
		}
	}
	return false
}
