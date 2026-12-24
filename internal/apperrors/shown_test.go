package apperrors

import (
	"slices"
	"testing"

	"github.com/mergepace/mergepace/internal/recovery"
)

// The page reads back what noted wrote: the helper's name, its lines and
// the task it waits for.
func TestParseShownReadsWhatNotedWrote(t *testing.T) {
	t.Parallel()
	n := Notes{By: "the helper", ErrorNotes: recovery.ErrorNotes{Title: "Nil user", Cause: "The cache is empty.", HowBad: recovery.BadSome, Files: []string{"a.go"}}}
	text := "Before.\n" + notesText(n) + "\nWaits for `err-abc`: the helper thinks they share a cause.\n"
	got := ParseShown(text)
	if got.By != "the helper" || got.WaitsFor != "err-abc" {
		t.Fatalf("by %q waits %q", got.By, got.WaitsFor)
	}
	want := []string{"Title: Nil user", "Likely cause: The cache is empty.", "How bad: broken for some people", "Files to look at: a.go"}
	if !slices.Equal(got.Lines, want) {
		t.Fatalf("lines %q", got.Lines)
	}
	if s := ParseShown("An error.\n- Kind: `x`\n"); s.By != "" || s.WaitsFor != "" || len(s.Lines) != 0 {
		t.Fatalf("nothing to read: %+v", s)
	}
}
