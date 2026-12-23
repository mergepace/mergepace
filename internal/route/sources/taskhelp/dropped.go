package taskhelp

import "strings"

// dropped are words in the names of finished statuses for work that wasn't
// done.
var dropped = []string{"won't", "wont", "cancel", "reject", "duplicate", "declin", "abandon", "invalid"}

// Dropped says whether a finished status's name says the work was given up,
// not done ("Won't do", "Cancelled"): a merged pull request never moves a
// task there.
func Dropped(status string) bool {
	name := strings.ToLower(strings.ReplaceAll(status, "’", "'"))
	for _, w := range dropped {
		if strings.Contains(name, w) {
			return true
		}
	}
	return false
}
