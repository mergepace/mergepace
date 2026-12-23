package taskhelp

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// Priority maps a priority on a source's own scale to Mergepace's 0 to 3
// (3 is urgent). lo and hi are the scale's ends; reversed is true when a
// smaller number means more urgent (a tracker whose 1 is "urgent" and 4 is
// "low"). A value off the scale counts as the nearest end, and a scale with
// no width (lo >= hi) gives 0, so a priority Mergepace can't read never
// raises a task.
func Priority(v, lo, hi int, reversed bool) int {
	if hi <= lo {
		return 0
	}
	v = min(max(v, lo), hi)
	if reversed {
		v = hi - (v - lo)
	}
	// Round to the nearest step of the 0 to 3 scale.
	return ((v-lo)*3*2 + (hi - lo)) / (2 * (hi - lo))
}

// Pattern is the form of ref a source owns ("#12", "ENG-123"), as a regular
// expression that has to match the whole ref.
type Pattern struct {
	expr string
	re   *regexp.Regexp
}

// NewPattern reads expr as a pattern that matches a whole ref. It refuses an
// expression that doesn't compile or that matches the empty ref.
func NewPattern(expr string) (Pattern, error) {
	re, err := regexp.Compile(`^(?:` + expr + `)$`)
	if err != nil {
		return Pattern{}, fmt.Errorf("the ref pattern %q isn't valid: %v", expr, err)
	}
	if re.MatchString("") {
		return Pattern{}, fmt.Errorf("the ref pattern %q matches an empty ref: a source owns refs of a form, not every ref", expr)
	}
	return Pattern{expr: expr, re: re}, nil
}

// MustPattern is NewPattern for a pattern written in code; it panics on a
// mistake, which start-up catches.
func MustPattern(expr string) Pattern {
	p, err := NewPattern(expr)
	if err != nil {
		panic("taskhelp: " + err.Error())
	}
	return p
}

// String is the pattern as written.
func (p Pattern) String() string { return p.expr }

// Owns says whether ref is in this form. The zero Pattern owns nothing.
func (p Pattern) Owns(ref string) bool { return p.re != nil && p.re.MatchString(ref) }

// Claim is one source's form of ref and refs of that form, for Conflicts.
type Claim struct {
	Name     string
	Pattern  Pattern
	Examples []string // refs the source says it owns
	// Keyed says a ref starts with the key of the one project the source is
	// set to ("ENG-12"), so two such sources may share the form: a ref
	// belongs to the one that has it among its tasks.
	Keyed bool
}

// Conflicts checks that no ref belongs to two sources. Patterns can't be
// compared directly, so each source gives example refs of its form: it is
// an error when a source doesn't own one of its own examples, or when
// another source's pattern owns it too (two Keyed ones aside). It says which two sources and which
// ref, in plain words.
func Conflicts(claims []Claim) error {
	var problems []string
	sorted := append([]Claim(nil), claims...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Name < sorted[j].Name })
	for _, c := range sorted {
		if len(c.Examples) == 0 {
			problems = append(problems, fmt.Sprintf("%s gives no example refs, so its form can't be checked against the other sources", c.Name))
		}
		for _, ex := range c.Examples {
			if !c.Pattern.Owns(ex) {
				problems = append(problems, fmt.Sprintf("%s doesn't own its own example ref %q", c.Name, ex))
				continue
			}
			for _, o := range sorted {
				if o.Name != c.Name && !(o.Keyed && c.Keyed) && o.Pattern.Owns(ex) {
					problems = append(problems, fmt.Sprintf("%s and %s both own the ref %q: each source must own its own form of ref", c.Name, o.Name, ex))
				}
			}
		}
	}
	if len(problems) > 0 {
		return fmt.Errorf("task sources: %s", strings.Join(problems, "; "))
	}
	return nil
}
