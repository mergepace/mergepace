package main

import (
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/principles"
)

func TestScanFindsAddedSecretLines(t *testing.T) {
	t.Parallel()
	bad := "tok" + "en: \"" + strings.Repeat("x", 12) + "\""
	diff := strings.Join([]string{
		"diff --git a/a_test.go b/a_test.go",
		"--- a/a_test.go",
		"+++ b/a_test.go",
		"@@ -1,2 +5,3 @@",
		" context",
		"+" + bad,
		"+ok := 1",
		"-" + bad,
	}, "\n")
	hits, err := scan(strings.NewReader(diff))
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 || hits[0].File != "a_test.go" || hits[0].Line != 6 {
		t.Fatalf("hits = %+v, want one at a_test.go:6", hits)
	}
}

func TestScanIgnoresRemovedAndShortValues(t *testing.T) {
	t.Parallel()
	diff := "+++ b/x.go\n@@ -1 +1 @@\n-pass" + "word = \"" + strings.Repeat("y", 20) + "\"\n+pass" + "word = \"short\"\n"
	hits, _ := scan(strings.NewReader(diff))
	if len(hits) != 0 {
		t.Fatalf("hits = %+v, want none", hits)
	}
}

func TestScanBlocksRealLookingKey(t *testing.T) {
	t.Parallel()
	diff := "+++ b/x.go\n@@ -0,0 +1 @@\n+k := \"AK" + "IA" + strings.Repeat("A", 16) + "\"\n"
	hits, _ := scan(strings.NewReader(diff))
	if len(hits) != 1 {
		t.Fatalf("hits = %+v, want the key", hits)
	}
}

// The merge rule and this check use one pattern, so they can't drift.
func TestSameAsMergeRule(t *testing.T) {
	t.Parallel()
	found := false
	for _, p := range agentrules.Packs() {
		for _, l := range p.Lines {
			c := l.Block.Check
			if l.Block.Title == "No secrets in the code" && c != nil && c.Kind == principles.AddsPattern {
				found = true
				if c.Pattern != agentrules.SecretPattern || !c.Regexp {
					t.Errorf("the rule's pattern differs from agentrules.SecretPattern")
				}
			}
		}
	}
	if !found {
		t.Fatal("rule not found in the Security pack")
	}
}
