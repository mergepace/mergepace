package taskhelp

import (
	"slices"
	"strconv"
	"strings"
	"testing"
)

// The one reader of a description's closing refs (#976): refs of any
// source's form, in order, without repeats, whole words only, at most
// MaxClosingRefs. route.ClosingRefs's own tests cover the forms in full.
func TestClosingRefs(t *testing.T) {
	t.Parallel()
	for text, want := range map[string][]string{
		"Fixes LIN-482 and closes #012. Fixes LIN-482": {"LIN-482", "#12"},
		"Resolves: group/project#7":                    {"group/project#7"},
		"Fixes LIN-482x, fixes mergepace:docs-12":      {"LIN-482x"},
		"Fixes " + strings.Repeat("a", RefMax+1):       nil,
		"no keyword names LIN-482":                     nil,
	} {
		if got := ClosingRefs(text); !slices.Equal(got, want) {
			t.Errorf("ClosingRefs(%q) = %q, want %q", text, got, want)
		}
	}
	var many strings.Builder
	for i := range MaxClosingRefs + 5 {
		many.WriteString("Fixes T-" + strconv.Itoa(i) + " ")
	}
	if got := ClosingRefs(many.String()); len(got) != MaxClosingRefs {
		t.Fatalf("%d refs read, want at most %d", len(got), MaxClosingRefs)
	}
}
