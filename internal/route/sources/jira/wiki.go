package jira

import (
	"regexp"
	"strings"
)

// Jira holds a description as wiki markup ("h2. Paths", "{{a.go}}", "# one"
// for a numbered list, "*Done when:*" for bold). The task reader
// (internal/taskform) reads plain text, so the adapter turns the markup into
// it first, and no other source does.
var (
	wikiHeading = regexp.MustCompile(`^\s*h([1-6])\.\s*(.*)$`)
	wikiNumber  = regexp.MustCompile(`^\s*#+\s+(.*)$`)
	wikiBullet  = regexp.MustCompile(`^\s*\*+\s+(.*)$`)
	wikiBold    = regexp.MustCompile(`^(\s*)\*([^\s*][^*\n]*?)\*`)
	wikiMono    = regexp.MustCompile(`\{\{(.+?)\}\}`)
)

// wikiToPlain turns Jira's markup in a description into plain text: a
// heading ("h2. Paths") into "## Paths", a numbered or bulleted list item
// into "- item", a leading bold word into the "**bold**" form and
// "{{code}}" into code marks.
func wikiToPlain(desc string) string {
	lines := strings.Split(strings.ReplaceAll(desc, "\r\n", "\n"), "\n")
	for i, line := range lines {
		switch {
		case wikiHeading.MatchString(line):
			m := wikiHeading.FindStringSubmatch(line)
			lines[i] = strings.Repeat("#", int(m[1][0]-'0')) + " " + m[2]
		case wikiNumber.MatchString(line):
			lines[i] = "- " + wikiNumber.FindStringSubmatch(line)[1]
		case wikiBullet.MatchString(line):
			lines[i] = "- " + wikiBullet.FindStringSubmatch(line)[1]
		default:
			lines[i] = wikiBold.ReplaceAllString(line, "$1**$2**")
		}
		lines[i] = wikiMono.ReplaceAllString(lines[i], "`$1`")
	}
	return strings.Join(lines, "\n")
}
