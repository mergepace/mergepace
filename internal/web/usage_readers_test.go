package web

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// Every reader looked up on Server.Usage is in UsageReaders, so the server
// doesn't build with a store that is missing one: the weekly suggestions
// found no usage that way, and gave no error.
func TestUsageReadersListsEveryReader(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	lookup := regexp.MustCompile(`\.Usage\.\((\w+)\)`)
	list := regexp.MustCompile(`(?s)\ntype UsageReaders interface \{\n(.*?)\n\}`)
	var asked, listed []string
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range lookup.FindAllSubmatch(b, -1) {
			asked = append(asked, string(m[1]))
		}
		if m := list.FindSubmatch(b); m != nil {
			listed = strings.Fields(string(m[1]))
		}
	}
	if len(asked) == 0 || len(listed) == 0 {
		t.Fatalf("found %d lookups and %d readers in the list", len(asked), len(listed))
	}
	for _, name := range asked {
		if !slices.Contains(listed, name) {
			t.Errorf("Server.Usage is asked for a %s, which UsageReaders doesn't list: add it", name)
		}
	}
}
