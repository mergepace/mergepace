// Package rulefolds decides which folds of Rules › Customize are drawn open,
// and what Merge safety's says while it is closed.
package rulefolds

import (
	"fmt"
	"strings"
)

// home is the fold that holds a part a link can name (?open=). A part that
// isn't here is outside these folds, or in More, which opens by itself.
var home = map[string]string{
	"approvers":   "safety",
	"agents":      "agents",
	"answers":     "answers",
	"ci-statuses": "",
	"recent":      "recent",
}

// Open says fold is drawn open. jump is the part the page was asked to show,
// "" on the plain load. A link that names a part opens the fold it is in.
// Any other full page (a save, a question before a looser value) opens every
// fold, so what it says is in sight without script too. An answer swapped
// into the page (swapped) opens none: the page's script keeps each fold as
// the person had it.
func Open(jump, fold string, swapped bool) bool {
	if jump == "" || swapped {
		return false
	}
	if in, known := home[jump]; known {
		return in == fold
	}
	return jump == "loaded"
}

// More says the part jump names opens Rules › More: on a full page any part
// does, as More was always open then; in an answer swapped into the page only
// one that is in it.
func More(jump string, swapped bool) bool {
	if jump == "" || jump == "loaded" {
		return false
	}
	_, outside := home[jump]
	return !swapped || !outside
}

// Safety says Merge safety in a line: the pace, then what is switched on.
func Safety(perHour int, on []string) string {
	return strings.Join(append([]string{fmt.Sprintf("At most %d merges an hour", perHour)}, on...), " · ")
}
