package needslist

import (
	"html/template"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Capital is s with its first letter in capitals, as a line under a title
// starts. A text that starts with a quote mark, a digit or a symbol keeps it
// and capitals the first letter after the quote marks.
func Capital(s string) string {
	for i, r := range s {
		if unicode.IsLetter(r) {
			if unicode.IsUpper(r) {
				return s
			}
			return s[:i] + string(unicode.ToUpper(r)) + s[i+utf8.RuneLen(r):]
		}
		if !strings.ContainsRune("“\"‘'(", r) {
			return s
		}
	}
	return s
}

// CodeHTML is plain text as HTML, every `marked` part in <code>. All text
// is escaped; an odd, unclosed mark stays as it was written.
func CodeHTML(s string) template.HTML {
	parts := strings.Split(s, "`")
	if len(parts)%2 == 0 {
		return template.HTML(template.HTMLEscapeString(s))
	}
	var b strings.Builder
	for i, p := range parts {
		switch {
		case i%2 == 0:
			b.WriteString(template.HTMLEscapeString(p))
		case p == "":
			// An empty pair of marks shows nothing.
		default:
			b.WriteString("<code>" + template.HTMLEscapeString(p) + "</code>")
		}
	}
	return template.HTML(b.String())
}

// HasCode says s has a `marked` part.
func HasCode(s string) bool {
	return len(strings.Split(s, "`"))%2 == 1 && strings.Contains(s, "`")
}

// OpenAmong says whether any of refs ("PR #12", "#40") may still be open.
// Only a pull request ("PR #12") can be known finished, and only when pulls
// is the complete list of open ones (pullsComplete): one missing from a cut
// list counts as open. A task ref ("#40"), a ref that names no pull request
// ("acme/app") and an empty list all count as open (fail closed): only a note
// about nothing but pull requests that are known over is settled.
func OpenAmong(refs []string, pulls []int, pullsComplete bool) bool {
	for _, ref := range refs {
		ref = strings.TrimSpace(ref)
		rest, isPR := strings.CutPrefix(ref, "PR ")
		n, ok := pullNumber(rest)
		if !isPR || !ok || !pullsComplete || slices.Contains(pulls, n) {
			return true
		}
	}
	return len(refs) == 0
}

func pullNumber(ref string) (int, bool) {
	s := strings.TrimPrefix(strings.TrimPrefix(ref, "PR "), "#")
	n := 0
	if s == "" {
		return 0, false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return 0, false
		}
		n = n*10 + int(r-'0')
	}
	return n, true
}
