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

// OpenAmong says whether any of refs ("#12", "PR #12") is still open: a pull
// number in pulls or a task ref in tasks. A ref that names no pull request or
// task ("acme/app") counts as open, as does an empty list: only a note that
// is about nothing but finished things is settled.
func OpenAmong(refs []string, pulls []int, tasks []string) bool {
	named := false
	for _, ref := range refs {
		ref = strings.TrimSpace(ref)
		if !strings.Contains(ref, "#") {
			return true
		}
		named = true
		n, ok := pullNumber(ref)
		if slices.Contains(tasks, ref) || ok && slices.Contains(pulls, n) {
			return true
		}
	}
	return !named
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
