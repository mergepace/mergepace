package taskform

import "testing"

func TestLabelOf(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		line, label, rest string
		ok                bool
	}{
		{"Paths: a.go", "paths", "a.go", true},
		{"- **After:** #1", "after", "#1", true},
		{"**Files**: a.go", "files", "a.go", true},
		{"## Paths", "paths", "", true},
		{"Depends on: #3", "depends on", "#3", true},
		{"Done when:", "done when", "", true},
		{"## Not in this task", "not in this task", "", true},
		{"After the review ships", "", "", false},
		{"Paths are files", "", "", false},
		{"After UTF-8 decoding", "", "", false},
		{"Home: Rules", "", "", false},
	} {
		label, rest, ok := labelOf(c.line)
		if label != c.label || rest != c.rest || ok != c.ok {
			t.Errorf("labelOf(%q) = %q, %q, %v; want %q, %q, %v", c.line, label, rest, ok, c.label, c.rest, c.ok)
		}
	}
}
