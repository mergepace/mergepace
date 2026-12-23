package web

import (
	"fmt"

	"github.com/mergepace/mergepace/internal/github"
)

// failedJob names the CI check that failed on a head and gives its page,
// from the failed check runs the CI read already carried (github.CI.Failed;
// no other read, #328): the first one's name, with "and N more" when
// several failed (more says the read kept only some, so the count is a
// floor). A cancelled sibling never appears: only runs that failed count.
// "" when nothing failed by name (a failed commit status, or none).
func failedJob(failed []github.FailedCheck, more bool) (name, url string) {
	if len(failed) == 0 {
		return "", ""
	}
	name, url = failed[0].Name, failed[0].URL
	switch n := len(failed) - 1; {
	case n > 0 && more:
		name += fmt.Sprintf(" and %d or more others", n)
	case n > 0:
		name += fmt.Sprintf(" and %d more", n)
	case more:
		name += " and others"
	}
	return name, url
}

// linkNote is " Open it: <url>" for a check page, "" without one.
func linkNote(url string) string {
	if url == "" {
		return ""
	}
	return " Open it: " + url
}
