package taskform

import "testing"

func TestLabelOf(t *testing.T) {
	t.Parallel()
	want := map[string]string{
		"Paths: a.go":            "paths|a.go",
		"- **After:** #1":        "after|#1",
		"**Files**: a.go":        "files|a.go",
		"## Paths":               "paths|",
		"Depends on: #3":         "depends on|#3",
		"Done when:":             "done when|",
		"## Not in this task":    "not in this task|",
		"After the review ships": "",
		"Paths are files":        "",
		"After UTF-8 decoding":   "",
		"Home: Rules":            "",
	}
	for line, w := range want {
		got := ""
		if label, rest, ok := labelOf(line); ok {
			got = label + "|" + rest
		}
		if got != w {
			t.Errorf("labelOf(%q) = %q; want %q", line, got, w)
		}
	}
}
