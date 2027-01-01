package taskhelp

import (
	"fmt"
	"strings"
)

// Place is one place in a tracker that holds tasks: a team, a project.
type Place struct {
	// Key is what a person gives for it ("ENG"), Name what the tracker
	// calls it ("Engine").
	Key, Name string
}

// String is the place as a person knows it: "Engine (ENG)", or its key when
// it has no other name.
func (p Place) String() string {
	name := strings.TrimSpace(p.Name)
	if name == "" || !PlainText(name) || strings.EqualFold(name, p.Key) {
		return p.Key
	}
	return name + " (" + p.Key + ")"
}

// maxNamed is how many places CanSee names.
const maxNamed = 10

// CanSee says which of a tracker's places a key can see, to end the message
// that it can't see the one a person gave. kind is what the tracker calls
// one, such as "team".
func CanSee(kind string, places []Place) string {
	if len(places) == 0 {
		return "It can't see any " + kind + "."
	}
	keys := make([]string, 0, maxNamed)
	for _, p := range places[:min(len(places), maxNamed)] {
		keys = append(keys, p.Key)
	}
	more := ""
	if n := len(places) - len(keys); n > 0 {
		more = fmt.Sprintf(" and %d more", n)
	}
	return strings.ToUpper(kind[:1]) + kind[1:] + "s it can see: " + strings.Join(keys, ", ") + more + "."
}
