package knowledge

import (
	"github.com/mergepace/mergepace/internal/agentrules"
)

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
