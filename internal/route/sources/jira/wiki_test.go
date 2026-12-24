package jira

import "testing"

func TestWikiToPlain(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ in, want string }{
		"heading":         {"h2. Paths", "## Paths"},
		"heading h1":      {"h1.Done when", "# Done when"},
		"numbered":        {"# one\r\n## two", "- one\n- two"},
		"bullets":         {"* a\n** b", "- a\n- b"},
		"checkbox":        {"* [ ] a", "- [ ] a"},
		"monospace":       {"{{a/b.go}}, {{c.md}}", "`a/b.go`, `c.md`"},
		"bold label":      {"*Paths:* a.go", "**Paths:** a.go"},
		"plain text":      {"After: #12\nPaths: a.go", "After: #12\nPaths: a.go"},
		"bullet not bold": {"* not bold *", "- not bold *"},
	} {
		if got := wikiToPlain(c.in); got != c.want {
			t.Errorf("%s: wikiToPlain(%q) = %q, want %q", name, c.in, got, c.want)
		}
	}
}
