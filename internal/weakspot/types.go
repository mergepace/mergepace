package weakspot

import (
	"regexp"
	"slices"
	"strings"
)

// Shape is what a repository's rough type is worked out from: facts
// Mergepace has read already. A zero field isn't known, and isn't said.
type Shape struct {
	Files    int    // files in the tree, 0 when it wasn't read
	Language string // the main one, as repoprompt names it
	Tests    bool   // of a tree that was read
	Host     string // the code host's own name
	Queue    bool   // merges through the host's merge queue
	Settings bool   // Queue is known
}

var plainName = regexp.MustCompile(`^[A-Z][A-Za-z+# ]{0,19}$`)

// Types is s as the short words kept for a repository, sorted.
func (s Shape) Types() []string {
	var out []string
	switch {
	case s.Files == 0:
	case s.Files <= 500:
		out = append(out, "small")
	case s.Files <= 5000:
		out = append(out, "medium")
	default:
		out = append(out, "large")
	}
	if s.Files > 0 {
		out = append(out, either(s.Tests, "tests", "no_tests"))
	}
	if s.Settings {
		out = append(out, either(s.Queue, "queue", "no_queue"))
	}
	if plainName.MatchString(s.Language) {
		out = append(out, "language "+s.Language)
	}
	if plainName.MatchString(s.Host) {
		out = append(out, "host "+s.Host)
	}
	slices.Sort(out)
	return out
}

func either(yes bool, a, b string) string {
	if yes {
		return a
	}
	return b
}

var typeWords = map[string]string{"small": "up to 500 files", "medium": "501 to 5,000 files", "large": "over 5,000 files",
	"tests": "with tests", "no_tests": "without tests", "queue": "with a merge queue", "no_queue": "without a merge queue"}

// TypeWords says a type in words, "" for one it doesn't know.
func TypeWords(t string) string {
	if w := typeWords[t]; w != "" {
		return w
	}
	name, ok := strings.CutPrefix(t, "language ")
	if ok && plainName.MatchString(name) {
		return "mostly " + name
	}
	if name, ok = strings.CutPrefix(t, "host "); ok && plainName.MatchString(name) {
		return "on " + name
	}
	return ""
}
