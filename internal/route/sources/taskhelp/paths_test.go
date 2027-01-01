package taskhelp

import (
	"slices"
	"testing"
)

// The parser's own tests are in route (they pass through its thin calls);
// these check the package on its own, as a source uses it.
func TestParsePathsAsASourceUsesIt(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, body string
		want       []string
		bad        string
	}{
		{"one line", "Do it.\n\nPaths: api/users.go, web/**", []string{"api/users.go", "web/**"}, ""},
		{"a list", "Paths:\n- a/b.go\n- c/**\n", []string{"a/b.go", "c/**"}, ""},
		{"none", "Nothing about files.", nil, ""},
		{"the last line wins", "Paths: a.go\n\nChanged scope.\nPaths: b.go", []string{"b.go"}, ""},
		{"no files yet", "Files: none yet", nil, ""},
		{"an entry it can't read", "Paths: and their _test.go files", nil, "and their _test.go files"},
	}
	for _, tc := range cases {
		got, bad := ParsePathsChecked(tc.body)
		if !slices.Equal(got, tc.want) || bad.Entry() != tc.bad {
			t.Errorf("%s: ParsePathsChecked = %q, %q, want %q, %q", tc.name, got, bad, tc.want, tc.bad)
		}
	}
}

func TestValidPath(t *testing.T) {
	t.Parallel()
	for _, ok := range []string{"a.go", "api/users.go", "web/src/**", "Makefile", "docs/*.md"} {
		if !ValidPath(ok) {
			t.Errorf("ValidPath(%q) = false", ok)
		}
	}
	for _, bad := range []string{"", "..", "a/../b", "/etc/passwd", "**", "*/**", "a`b", "a​b", "a\nb"} {
		if ValidPath(bad) {
			t.Errorf("ValidPath(%q) = true", bad)
		}
	}
}

// An unread entry's Fix names what to change, so the person (or planner)
// who sees "can't be read" needn't guess (#5142: a "[planner, …]" note).
func TestPathsUnreadFix(t *testing.T) {
	t.Parallel()
	cases := []struct{ name, body, want string }{
		{"a note in [ ]", "Paths: docs/x.md [planner, 2026-11-29: a.go removed]",
			"put notes in ( ) or on their own line, not in [ ]"},
		{"a path after a word", "Paths: a.go, and their _test.go files",
			"start each entry with its path, and put any note after it in ( )"},
		{"an entry ending in a colon", "Paths: a.go, b.go, Later:",
			"put notes in ( ) or on their own line"},
	}
	for _, c := range cases {
		_, u := ParsePathsChecked(c.body)
		if u == "" || u.Dropped() {
			t.Fatalf("%s: unread %q, want an unread entry", c.name, u)
		}
		if got := u.Fix(); got != c.want {
			t.Errorf("%s: Fix %q, want %q", c.name, got, c.want)
		}
	}
	// The same note in ( ) is read.
	if paths, u := ParsePathsChecked("Paths: docs/x.md (planner, 2026-11-29: a.go removed)"); u != "" || !slices.Equal(paths, []string{"docs/x.md"}) {
		t.Errorf("note in ( ): paths %v, unread %q", paths, u)
	}
}

func TestPathReadAsPaths(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		body  string
		want  []string
		lines int
	}{
		"Path:":                 {"Path: docs/a.md", []string{"docs/a.md"}, 1},
		"link":                  {"Paths: [docs/a.md](http://a.md), b.go", []string{"docs/a.md", "b.go"}, 1},
		"link in a list":        {"Paths:\n- [docs/a.md](https://a.md/)\n- c.go", []string{"docs/a.md", "c.go"}, 1},
		"glob class is no link": {"Paths: a/[id].go", []string{"a/[id].go"}, 1},
		"two lines":             {"Paths: a.go\n\nPaths: b.go", []string{"b.go"}, 2},
		"path and paths":        {"Path: a.go\nPaths: b.go", []string{"b.go"}, 2},
		"one line":              {"Paths: a.go, b.go", []string{"a.go", "b.go"}, 1},
		"none":                  {"Some text", nil, 0},
		"a note is not a line":  {"Paths: a.go\n- Paths: added b.go (why)", []string{"a.go"}, 1},
	} {
		got := ParsePaths(c.body)
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: ParsePaths = %q, want %q", name, got, c.want)
		}
		if n := PathsLines(c.body); n != c.lines {
			t.Errorf("%s: PathsLines = %d, want %d", name, n, c.lines)
		}
	}
}
