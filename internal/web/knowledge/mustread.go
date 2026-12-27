package knowledge

import (
	"fmt"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/wording"
)

// Often is what a must-read costs, in words: its size (about a quarter
// of a token to a character, as everywhere here) and how many runs got it in
// the last 30 days. "" when neither is known.
func Often(size int, runs map[int64]int, id int64) string {
	var out string
	if size > 0 {
		out = fmt.Sprintf("About %s tokens each time it is sent.", wording.Thousands((size+3)/4))
	}
	if runs != nil {
		n := runs[id]
		if out != "" {
			out += " "
		}
		if n == 0 {
			return out + "Not sent in the last 30 days."
		}
		out += "Sent with " + wording.Count(n, "task", "tasks") + " in the last 30 days."
	}
	return out
}

// FollowNow says, in words, which must-read references went from "Stay on"
// a version to "Follow the source" in a save (docs/design/mustread): from
// then on their version can change by itself. "" when none did. It is said
// after the save and decides nothing (moving to Follow is looser: the
// "Looser:" list asks first where it applies).
func FollowNow(was, now []agentrules.Reference) string {
	before := map[string]bool{}
	for _, r := range agentrules.CleanReferences(was) {
		if r.MustRead && r.Stays() {
			before[r.Key()] = true
		}
	}
	var titles []string
	for _, r := range agentrules.CleanReferences(now) {
		if r.MustRead && !r.Stays() && before[r.Key()] {
			titles = append(titles, r.Title)
		}
	}
	switch len(titles) {
	case 0:
		return ""
	case 1:
		return "“" + titles[0] + "” now follows its source: the version agents get can change by itself."
	}
	return "These now follow their source: the version agents get can change by itself."
}
