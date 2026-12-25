package events

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// A saved name drops control and invisible characters, runs spaces
// together and is cut to FailedNameMax bytes on a character's edge (#26).
func TestFailedName(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"  TestA/sub  ":            "TestA/sub",
		"lint\n\tjob":              "lint job",
		"a\x1b[31mb\u202ec\u200bd": "a[31mbcd",
		"\x00\u2066":               "",
	} {
		if got := FailedName(in); got != want {
			t.Errorf("FailedName(%q) = %q, want %q", in, got, want)
		}
	}
	long := FailedName(strings.Repeat("é", 80))
	if len(long) > FailedNameMax || !strings.HasPrefix(strings.Repeat("é", 80), long) || len(long) < FailedNameMax-1 {
		t.Errorf("long name cut to %q (%d bytes)", long, len(long))
	}
	kept, count := FailedNames([]string{"TestA", "", "TestA", "TestB", "TestC", "TestD"})
	if !slices.Equal(kept, []string{"TestA", "TestB", "TestC"}) || count != 4 {
		t.Errorf("FailedNames = %v, %d", kept, count)
	}
}

// A ci_failed event is matched to the saved run of its pull request and
// run name nearest to it, within minutes; none matches an older failure.
func TestFailedRunOf(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	runs := []FailedRun{
		{PR: 7, Run: "CI", At: at.Add(-time.Minute), Names: []string{"far"}},
		{PR: 7, Run: "CI", At: at.Add(2 * time.Second), Names: []string{"near"}},
		{PR: 7, Run: "Lint", At: at, Names: []string{"other run"}},
		{PR: 8, Run: "CI", At: at, Names: []string{"other pull request"}},
		{PR: 7, Run: "CI", At: at, Names: nil},
	}
	if r, ok := FailedRunOf(Event{Kind: CIFailed, PR: 7, Detail: "CI", At: at}, runs); !ok || r.Names[0] != "near" {
		t.Errorf("matched %+v, %v", r, ok)
	}
	if r, ok := FailedRunOf(Event{Kind: CIFailed, PR: 7, Detail: "CI", At: at.Add(-time.Hour)}, runs); ok {
		t.Errorf("an older failure matched %+v", r)
	}
	for c, want := range map[string]bool{"failure": true, "timed_out": true, "startup_failure": true, "success": false, "cancelled": false, "skipped": false, "": false} {
		if FailedConclusion(c) != want {
			t.Errorf("FailedConclusion(%q) != %v", c, want)
		}
	}
}
