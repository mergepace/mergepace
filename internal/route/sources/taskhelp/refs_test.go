package taskhelp

import (
	"strings"
	"testing"
)

func TestPriority(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		v, lo, hi int
		reversed  bool
		want      int
	}{
		{"already 0 to 3, low", 0, 0, 3, false, 0},
		{"already 0 to 3, urgent", 3, 0, 3, false, 3},
		{"already 0 to 3, middle", 2, 0, 3, false, 2},
		{"1 to 4 where 1 is urgent", 1, 1, 4, true, 3},
		{"1 to 4 where 4 is low", 4, 1, 4, true, 0},
		{"1 to 5 middle", 3, 1, 5, false, 2},
		{"above the scale counts as its top", 99, 0, 3, false, 3},
		{"below the scale counts as its bottom", -5, 0, 3, false, 0},
		{"below a reversed scale is the least urgent", 9, 1, 4, true, 0},
		{"a scale with no width never raises", 5, 5, 5, false, 0},
	}
	for _, tc := range cases {
		if got := Priority(tc.v, tc.lo, tc.hi, tc.reversed); got != tc.want {
			t.Errorf("%s: Priority(%d, %d, %d, %v) = %d, want %d", tc.name, tc.v, tc.lo, tc.hi, tc.reversed, got, tc.want)
		}
	}
}

func TestPatternOwnsWholeRef(t *testing.T) {
	t.Parallel()
	p := MustPattern(`[A-Z]+-[0-9]+`)
	for ref, want := range map[string]bool{"ENG-12": true, "ENG-12x": false, "xENG-12": false, "#12": false, "": false} {
		if got := p.Owns(ref); got != want {
			t.Errorf("Owns(%q) = %v, want %v", ref, got, want)
		}
	}
	if (Pattern{}).Owns("ENG-1") {
		t.Error("the zero Pattern owns a ref, want none")
	}
}

func TestNewPatternRefuses(t *testing.T) {
	t.Parallel()
	for _, expr := range []string{`(`, `.*`, `a?`} {
		if _, err := NewPattern(expr); err == nil {
			t.Errorf("NewPattern(%q) accepted it", expr)
		}
	}
}

func TestConflicts(t *testing.T) {
	t.Parallel()
	gh := Claim{"github", MustPattern(`#[1-9][0-9]*`), []string{"#12"}, false}
	lin := Claim{"linear", MustPattern(`[A-Z]+-[0-9]+`), []string{"ENG-12"}, false}
	if err := Conflicts([]Claim{gh, lin}); err != nil {
		t.Errorf("two different forms: %v", err)
	}
	// Two that start a ref with their own project's key share the form; one
	// that doesn't may not.
	a, b := Claim{"a", lin.Pattern, lin.Examples, true}, Claim{"b", lin.Pattern, lin.Examples, true}
	if err := Conflicts([]Claim{gh, a, b}); err != nil {
		t.Errorf("two keyed sources: %v", err)
	}
	if err := Conflicts([]Claim{a, lin}); err == nil {
		t.Error("a keyed source and one that isn't own the same ref, and nothing was said")
	}
	wide := Claim{"wide", MustPattern(`[#A-Z-]+[0-9]+`), []string{"#7"}, false}
	err := Conflicts([]Claim{gh, lin, wide})
	if err == nil || !strings.Contains(err.Error(), "github and wide both own the ref \"#12\"") && !strings.Contains(err.Error(), "wide and github both own the ref \"#7\"") {
		t.Errorf("overlapping forms: err = %v, want both sources and the ref named", err)
	}
	if err := Conflicts([]Claim{{"bad", MustPattern(`x[0-9]`), []string{"y1"}, false}}); err == nil {
		t.Error("an example the source doesn't own was accepted")
	}
	if err := Conflicts([]Claim{{"none", MustPattern(`x[0-9]`), nil, false}}); err == nil {
		t.Error("a source with no example refs was accepted")
	}
}
