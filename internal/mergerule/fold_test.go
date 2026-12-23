package mergerule

import (
	"slices"
	"strings"
	"testing"
	"unicode"
)

// fold's short way for plain ASCII gives what folding letter by letter
// gives, for every ASCII letter, alone and beside a letter outside ASCII.
func TestFoldASCII(t *testing.T) {
	t.Parallel()
	for r := rune(0); r < unicode.MaxASCII+1; r++ {
		for _, s := range []string{string(r), "Web/" + string(r) + "X", string(r) + "Σ"} {
			if got, want := fold(s), strings.Map(foldRune, s); got != want {
				t.Errorf("fold(%q) = %q, letter by letter %q", s, got, want)
			}
		}
	}
	// The Kelvin sign and the long s are in the families of "k" and "s".
	for a, b := range map[string]string{"\u212a": "K", "\u017f": "S"} {
		if fold(a) != fold(b) || !strings.EqualFold(a, b) {
			t.Errorf("fold(%q) = %q, fold(%q) = %q, want the same", a, fold(a), b, fold(b))
		}
	}
}

// BenchmarkWithFound joins 40 found entries into the starter rules, as
// every read of a repository's settings does.
func BenchmarkWithFound(b *testing.B) {
	p, found := Policy{Rules: []Rule{{When: Cond{Touches: []string{RiskyMarker}}}}}, []string{}
	for _, d := range []string{"a", "b", "c", "d", "e", "f", "g", "h"} {
		found = append(found, d+"/migrations/**", d+"/auth/**", d+"/package.json", d+"/Dockerfile", d+"/go.mod")
	}
	b.ReportAllocs()
	for b.Loop() {
		p.WithFound(found)
	}
}

// The list in force takes the marker's place, in order, each pattern once
// whatever its case.
func TestWithRiskyOrder(t *testing.T) {
	t.Parallel()
	got := withRisky([]string{"a/**", RiskyMarker, "B/**", "", "z", RiskyMarker}, []string{"b/**", "A/**", "c"})
	if want := []string{"a/**", "b/**", "c", "z"}; !slices.Equal(got, want) {
		t.Errorf("withRisky = %v, want %v", got, want)
	}
}

// BenchmarkWithRisky puts the default list in place of the marker in a line
// that names 20 patterns of its own.
func BenchmarkWithRisky(b *testing.B) {
	list := []string{RiskyMarker}
	for i := range 20 {
		list = append(list, "services/part"+string(rune('a'+i))+"/**")
	}
	b.ReportAllocs()
	for b.Loop() {
		withRisky(list, nil)
	}
}
