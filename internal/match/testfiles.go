package match

import (
	"path"
	"strings"
)

// testFileRule is one language's test-file naming: a source file whose name
// ends in ext has its tests in the same folder, in the file of the same name
// with suffix before ext. Adding a language is adding one value to
// testFileRules.
type testFileRule struct {
	ext    string // ".go"
	suffix string // "_test"
}

var testFileRules = []testFileRule{
	{ext: ".go", suffix: "_test"},
}

// TestFilesOf returns the test files of source file p by its language's
// naming ("internal/web/repo.go" gives "internal/web/repo_test.go"), or nil
// when p is a pattern, a folder, a test file itself or a file of a language
// with no rule. Claims use it so a task's source file keeps its own test
// file free for that task (#1149); it never adds to the paths a claim
// stores, which the merge rules read.
func TestFilesOf(p string) []string {
	if p == "" || Wild(p) || strings.HasSuffix(p, "/") {
		return nil
	}
	base := path.Base(p)
	var out []string
	for _, r := range testFileRules {
		name, ok := strings.CutSuffix(base, r.ext)
		if !ok || name == "" || strings.HasSuffix(name, r.suffix) {
			continue
		}
		out = append(out, p[:len(p)-len(base)]+name+r.suffix+r.ext)
	}
	return out
}

// IsTestFile reports whether p is a test file by its language's naming
// ("internal/web/repo_test.go"): a plain file whose name is a source name
// plus the rule's suffix before its extension.
func IsTestFile(p string) bool {
	if p == "" || Wild(p) || strings.HasSuffix(p, "/") {
		return false
	}
	base := path.Base(p)
	for _, r := range testFileRules {
		name, ok := strings.CutSuffix(base, r.ext)
		if !ok {
			continue
		}
		if stem, ok := strings.CutSuffix(name, r.suffix); ok && stem != "" {
			return true
		}
	}
	return false
}
