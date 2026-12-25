package archcheck

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// scripts/check.sh is what an agent runs before it pushes, so it runs every
// check script CI runs on pull requests, but for those listed here, and the
// rule tests it names exist.
func TestCheckScriptRunsWhatCIChecks(t *testing.T) {
	t.Parallel()
	read := func(pattern string) string {
		t.Helper()
		ps, _ := filepath.Glob("../../" + pattern)
		if len(ps) != 1 {
			t.Fatalf("%s: found %v, want one file", pattern, ps)
		}
		b, err := os.ReadFile(ps[0])
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	check, ci := read("scripts/check.sh"), read(".*/workflows/ci.yml")
	slow := []string{"scripts/stress-changed.sh"} // minutes: AGENTS.md asks for the 20-run check instead
	found := 0
	for _, m := range regexp.MustCompile(`(?m)run:.*?(scripts/[a-z-]+\.sh)`).FindAllStringSubmatch(ci, -1) {
		found++
		if !strings.Contains(check, m[1]) && !slices.Contains(slow, m[1]) {
			t.Errorf("CI runs %s and scripts/check.sh doesn't: add it, or list it here with why", m[1])
		}
	}
	if found < 2 {
		t.Errorf("found %d check scripts in ci.yml: the pattern here no longer matches it", found)
	}
	for _, name := range regexp.MustCompile(`Test[A-Za-z]+`).FindAllString(check, -1) {
		dirs := map[string]string{"TestNoVendorNameOutsideAdapters": "internal/codehost", "TestUsageReadersListsEveryReader": "internal/web",
			"TestComponentsUseScales": "internal/web", "TestLauncherDBHasEveryStorePartWebLooksFor": "cmd/mergepace"}
		if dirs[name] == "" {
			t.Errorf("scripts/check.sh names %s: list its folder here", name)
			continue
		}
		if !testExists(t, "../../"+dirs[name], name) {
			t.Errorf("scripts/check.sh runs %s, which %s no longer has", name, dirs[name])
		}
	}
}

func testExists(t *testing.T, dir, name string) bool {
	t.Helper()
	es, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	return slices.ContainsFunc(es, func(e os.DirEntry) bool {
		if !strings.HasSuffix(e.Name(), "_test.go") {
			return false
		}
		b, err := os.ReadFile(dir + "/" + e.Name())
		return err == nil && strings.Contains(string(b), "func "+name+"(")
	})
}
