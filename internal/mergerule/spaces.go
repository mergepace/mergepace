package mergerule

import (
	"fmt"
	"slices"
	"strings"
)

// A file pattern may hold spaces, as a folder's name may ("My Docs/**";
// owner, 2027-01-02 on #1850). Lists are written with commas or one a line,
// so a comma still ends a pattern.

// patternList says what is wrong with g when it isn't one file pattern: it
// holds a comma or a line break, has a space at an end, or reads as
// several patterns with spaces between them: what comes before a space ends
// in / or * ("a/** b/**"), or each word holds a * ("*.go *.ts").
// Read as one, such a list would cover no file, and a rule that keeps risky
// files from merging would say nothing. "" when g is one pattern.
func patternList(g string) string {
	words := strings.Fields(g)
	globs := len(words) > 1 && !slices.ContainsFunc(words, func(w string) bool { return !strings.Contains(w, "*") })
	switch {
	case strings.TrimSpace(g) != g:
		return fmt.Sprintf("remove the space at the start or end of %q.", g)
	case globs || strings.ContainsAny(g, ",\n\t\r") || strings.Contains(g, "/ ") || strings.Contains(g, "* "):
		return fmt.Sprintf("write one file pattern at a time: %q reads as several. Put commas or new lines between them, or list them one by one in the settings file.", start(g))
	}
	return ""
}
