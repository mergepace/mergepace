package taskhelp

import (
	"regexp"
	"strconv"
	"strings"
)

// The closing refs of a pull request's description, read in one place.

// MaxClosingRefs is the most refs one pull request's text can name for
// ending tasks (tasks design, "Ending tasks"): the rest are not read.
const MaxClosingRefs = 50

// RefMax is the longest ref the reader takes: the built-in task list's
// longest (route.BuiltinRefMax, kept equal there). A longer word is no ref
// at all, not a cut-off one.
const RefMax = 50

// closingWord finds a closing keyword (tasks design, "Ending tasks":
// close(s/d), fix(es/ed), resolve(s/d) and done, in any case), an optional
// colon and the spaces before the ref. The ref itself is read by
// ClosingRefs, so a ref must end at a word boundary.
var closingWord = regexp.MustCompile(`(?i)\b(?:close[sd]?|fix(?:e[sd])?|resolve[sd]?|done)\s*:?\s+`)

// refToken is a ref in any source's form: "#" and digits (GitHub's), or a
// letter then letters, digits, "_" and "-" (the built-in list's, and the
// form of trackers such as "LIN-482").
//
// A third form names the project: a path of two or more names joined by "/",
// then "#" and digits ("group/project#12", "group/sub/project#12"), the
// form of trackers that number issues within a project. It is read like a
// "#" ref, but a number one word of it, and at most qualifiedRefMax long.
var refToken = regexp.MustCompile(`^(?:[A-Za-z0-9_.][A-Za-z0-9_.-]*(?:/[A-Za-z0-9_.-]+)+#[0-9]{1,9}|#[0-9]{1,9}|[A-Za-z][A-Za-z0-9_-]*)`)

// qualifiedRefMax is the longest project-qualified ref the reader takes.
const qualifiedRefMax = 255

// isQualified says whether tok is a project-qualified ref.
func isQualified(tok string) bool { return strings.Contains(tok, "/") }

// ClosingRefs is the refs text says it finishes: a closing keyword
// ("Fixes", "closes:", "Resolved", "Done", any case, optional colon), then
// a ref in any source's form ("#12", "LIN-482", "mp-7f3c1a"), in order,
// without repeats, at most MaxClosingRefs. A ref must be a whole word: one
// that runs on into more of a word ("LIN-482x" is read whole, "#12a" not
// at all), or one with a prefix ("prefix#12"), counts for nothing; punctuation after it ends it ("Fixes #12: the bug",
// "Fixes LIN-482: login", "Fixes #12."; see refEnds). "#" refs are read as
// numbers ("#012" is "#12"), and so is the number of a project-qualified
// ref ("group/project#012" is "group/project#12").
//
// The text is from outside: a ref read here is only a candidate. What a
// merge ends is decided by route.Router.KnownRefs, which keeps only refs
// that exist. The router, the git host's client and the webhook all read
// refs here, so they never disagree on what a description names.
func ClosingRefs(text string) []string {
	var out []string
	seen := map[string]bool{}
	for rest := text; len(out) < MaxClosingRefs; {
		m := closingWord.FindStringIndex(rest)
		if m == nil {
			break
		}
		after := rest[m[1]:]
		rest = rest[max(m[1], 1):] // a keyword is never empty, but always move on
		tok := refToken.FindString(after)
		if tok == "" || len(tok) > RefMax && !(isQualified(tok) && len(tok) <= qualifiedRefMax) {
			continue
		}
		if !refEnds(tok, after[len(tok):]) {
			continue
		}
		ref := tok
		if tok[0] == '#' {
			n, _ := strconv.Atoi(tok[1:])
			if n <= 0 {
				continue
			}
			ref = "#" + strconv.Itoa(n)
		} else if isQualified(tok) {
			i := strings.LastIndexByte(tok, '#')
			n, _ := strconv.Atoi(tok[i+1:])
			if n <= 0 {
				continue
			}
			ref = tok[:i+1] + strconv.Itoa(n)
		}
		if !seen[ref] {
			seen[ref] = true
			out = append(out, ref)
		}
	}
	return out
}

// refEnds says whether next, the text right after ref, ends it. A "#"
// ref ends as GitHub's always has (the old closing-ref reader's "\b"):
// at anything but an ASCII letter, digit or "_", so "#12: the bug",
// "#12." and "#5-ish" name #12 and #5, and "#12a" nothing. Any other ref
// ends at anything but a word character or a character that joins it to
// more of one ("#", "/", "@", ":"), except a ":" that ends the text or
// comes before a space ("Fixes LIN-482: login"); "mergepace:docs-12"
// stays one word, not a ref.
func refEnds(ref, next string) bool {
	if next == "" {
		return true
	}
	c := next[0]
	if ref[0] == '#' || isQualified(ref) {
		return !asciiWord(c)
	}
	switch {
	case asciiWord(c), c == '-', c == '#', c == '/', c == '@':
		return false
	case c == ':':
		return len(next) == 1 || isSpace(next[1])
	case c >= 0x80: // a letter of another script runs the word on
		return false
	}
	return true
}

func asciiWord(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_'
}

func isSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' || c == '\v'
}
