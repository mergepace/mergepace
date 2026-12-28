package docpick

import (
	"fmt"
	"slices"
	"testing"

	"github.com/mergepace/mergepace/internal/codehost"
)

var files = []string{"README.md", "main.go", "SECURITY.MD", "docs/design/app.md", "docs/rules.md", "docs/notes.markdown", "docs/logo.png", "internal/store/README.md",
	"skills/review-api/SKILL.md", "skills/review-api/notes.md", "skills/review-api/refs/more.md", ".claude/skills/release/SKILL.md", "SKILL.md", "notes.txt"}

func names(items []Item) (out []string) {
	for _, i := range items {
		s := string(i.Kind) + " " + i.Path
		if i.Kind == Folder {
			s += fmt.Sprint(" ", i.Files)
		}
		out = append(out, s)
	}
	return out
}

func TestFind(t *testing.T) {
	tree := codehost.NewTree(files, true)
	usual := []string{"folder docs 2", "document docs/notes.markdown", "document docs/rules.md", "skill skills/review-api", "skill .claude/skills/release",
		"folder docs/design 1", "document docs/design/app.md", "document README.md", "document SECURITY.MD", "document notes.txt",
		"folder internal/store 1", "document internal/store/README.md"}
	for _, x := range []struct {
		q     string
		most  int
		total int
		want  []string
	}{
		{"", 50, 12, usual},
		{"", 3, 12, usual[:3]},
		{"  RULES docs ", 8, 1, []string{"document docs/rules.md"}},
		{"docs rules", 8, 1, []string{"document docs/rules.md"}},
		{"readme", 8, 2, []string{"document README.md", "document internal/store/README.md"}},
		{"design", 8, 2, []string{"folder docs/design 1", "document docs/design/app.md"}},
		{"store", 8, 2, []string{"folder internal/store 1", "document internal/store/README.md"}},
		{"review", 8, 1, []string{"skill skills/review-api"}}, // never its files
		{"more", 8, 0, nil},
		{"SKILL.md", 8, 0, nil},
		{"main.go", 8, 0, nil},
	} {
		got, total := Find(tree, x.q, x.most)
		if total != x.total || !slices.Equal(names(got), x.want) {
			t.Errorf("Find(%q, %d) = %d %q, want %d %q", x.q, x.most, total, names(got), x.total, x.want)
		}
	}
	if !Whole(tree) || Whole(codehost.NewTree(files, false)) {
		t.Error("a list cut short counts as whole, or a whole one doesn't")
	}
}

func TestStart(t *testing.T) {
	tree := codehost.NewTree([]string{"docs/old/architecture.md", "docs/architecture-overview.md", "SECURITY.md", "docs/security-notes.md", ".github/CONTRIBUTING.md", "docs/contributing/how.md",
		"skills/b/SKILL.md", "skills/a/SKILL.md", "README.md"}, true)
	want := []string{"document docs/architecture-overview.md", "document .github/CONTRIBUTING.md", "document SECURITY.md", "skill skills/a", "skill skills/b"}
	if got := names(Start(tree)); !slices.Equal(got, want) {
		t.Fatalf("%q, want %q", got, want)
	}
	if got := Start(codehost.NewTree([]string{"README.md", "main.go"}, true)); len(got) != 0 {
		t.Fatalf("%v", got)
	}
}
