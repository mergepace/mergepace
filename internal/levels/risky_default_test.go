package levels

import (
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/mergerule"
)

// A risky-files list that adds to Mergepace's own names it (RiskyMarker), and
// a change of the list says only what really goes (#1770).
func TestRiskyListChangesSayWhatGoes(t *testing.T) {
	t.Parallel()
	d, _ := Lookup(RiskyFiles)
	list := func(l ...string) Resolved { return Resolved{Value: l, Set: len(l) > 0} }
	for _, c := range []struct {
		name     string
		was, now Resolved
		looser   string // "" : nothing gets looser
	}{
		{"one added to Mergepace's own", list(), list(mergerule.RiskyMarker, "src/**"), ""},
		{"the folder written out", list("src/"), list("src/**"), ""},
		{"a wider folder", list("src/db/**", "a.go"), list("src", "a.go"), ""},
		{"Mergepace's own back", list("src/**"), list(mergerule.RiskyMarker, "src/**"), ""},
		{"one taken away", list(mergerule.RiskyMarker, "src/**", "web/**"), list(mergerule.RiskyMarker, "src/**"), "1 pattern is no longer on the list"},
		{"a narrower folder", list("src/**"), list("src/db/**"), "src/**"},
		{"Mergepace's own replaced", list(), list("src/**"), "patterns are no longer on the list"},
		{"Mergepace's own taken away", list(mergerule.RiskyMarker, "src/**"), list("src/**"), "patterns are no longer on the list"},
	} {
		var ch change
		said := &listsSaid{}
		settingLines(&ch, d, c.was, c.now, said)
		got := strings.Join(ch.looser, "\n")
		if (got == "") != (c.looser == "") || !strings.Contains(got, c.looser) {
			t.Errorf("%s: looser lines %q, want %q", c.name, got, c.looser)
		}
		if strings.Contains(got, mergerule.RiskyMarker) {
			t.Errorf("%s: the line names %s: %q", c.name, mergerule.RiskyMarker, got)
		}
	}
}
