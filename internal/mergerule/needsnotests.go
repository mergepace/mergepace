package mergerule

import (
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/match"
)

// "Needs no tests" (docs/design/trust/README.md, section 8, "Changes no
// tests run on"): merge.needs_no_tests lists path patterns whose changes
// may merge with no checks at all, still under every other condition of
// the rules. Fewer patterns is stricter.

// ciStateNone is Facts.CIState when no check at all ran on the commit.
const ciStateNone = "none"

// NoTestsAfter is how long a head commit must have had no check at all
// before "Needs no tests" counts it (the design's 15 minutes): right after
// a push no check has registered yet, though CI is about to start.
const NoTestsAfter = 15 * time.Minute

// noTestsExamples are risky files shown as the example when a pattern
// starting with a wildcard is refused, the first one it matches.
var noTestsExamples = []string{".mergepace.yml", "AGENTS.md", "CLAUDE.md", ".github/workflows/ci.yml", "go.mod", "package.json", ".env", "Dockerfile", "Makefile"}

// NeedsNoTestsProblem says why pattern g can't be in "Needs no tests", in
// words for the page and the file, or "" when it can. risky is the
// risky-files list in force (Policy.RiskyPaths, plus the repository's own
// list). A pattern is refused when:
//   - its first folder is a wildcard ("**", "*.md", "*/x"): it reaches
//     files anywhere, risky ones included;
//   - it could match a path of a risky pattern that names a fixed place
//     (one not starting with "**/": .github/**, .mergepace.yml, a
//     repository's own internal/auth/**).
//
// Risky patterns that match anywhere (**/AGENTS.md) don't refuse a folder
// such as docs/**: a pull request touching any risky file never counts as
// needing no tests (Decide), so docs/AGENTS.md still needs tests.
func NeedsNoTestsProblem(g string, risky []string) string {
	segs := strings.Split(fold(g), "/")
	refuse := func(example string) string {
		return fmt.Sprintf("Needs no tests: %q also matches files that need a review (%s). Pick a narrower folder: a pattern starts with a folder name, not a wildcard, and stays out of folders that hold risky files.", g, example)
	}
	if hasMeta(segs[0]) {
		for _, e := range noTestsExamples {
			if anyFold([]string{g}, e) {
				return refuse(e)
			}
		}
		return refuse("risky files in any folder")
	}
	for _, r := range risky {
		if r == "" || r == RiskyMarker || strings.HasPrefix(r, "**/") {
			continue
		}
		if !readablePattern(r) || mayOverlap(segs, strings.Split(match.FolderPattern(fold(r)), "/")) {
			return refuse(r)
		}
	}
	return ""
}

// hasMeta reports whether a path segment holds a wildcard or an escape.
func hasMeta(seg string) bool { return strings.ContainsAny(seg, `*?[\`) }

// mayOverlap reports whether some path could match both patterns a and b
// (split into folders). It answers yes when unsure: a "**" on either side
// from where both still agree, or two segments that both hold wildcards.
func mayOverlap(a, b []string) bool {
	for i := 0; ; i++ {
		switch {
		case i == len(a) && i == len(b):
			return true
		case i < len(a) && a[i] == "**", i < len(b) && b[i] == "**":
			return true
		case i == len(a) || i == len(b):
			return false
		}
		x, y := a[i], b[i]
		switch {
		case !hasMeta(x) && !hasMeta(y):
			if x != y {
				return false
			}
		case !hasMeta(x):
			if ok, err := path.Match(y, x); err == nil && !ok {
				return false
			}
		case !hasMeta(y):
			if ok, err := path.Match(x, y); err == nil && !ok {
				return false
			}
		}
	}
}

// noTestsPatterns are the patterns of p's "Needs no tests" that count:
// those NeedsNoTestsProblem accepts against the risky-files list in force
// for f. A saved pattern the list now refuses (the list grew) is left out,
// never used (fail closed).
func (p Policy) noTestsPatterns(f Facts) []string {
	risky := append(p.RiskyPaths(), f.RiskyFiles...)
	var out []string
	for _, g := range p.NeedsNoTests {
		if g != "" && readablePattern(g) && !strings.HasPrefix(g, "@") && NeedsNoTestsProblem(g, risky) == "" {
			out = append(out, g)
		}
	}
	return out
}

// needsNoTests reports whether f counts as tests passing under p's "Needs
// no tests": no check at all ran on its commit (CIState none; CI may say
// not passing, as the facts from the code host write it then; any check
// reported, pending or failing, keeps CI as it is) for at least
// NoTestsAfter since its head was pushed (an age that can't be read never
// counts), every changed file could be listed and matches a pattern that
// counts, no submodule changed, and it touches no risky file in force.
func (p Policy) needsNoTests(f Facts) bool {
	if len(p.NeedsNoTests) == 0 || f.CI == Passing || f.CIState != ciStateNone || f.HeadAge < NoTestsAfter {
		return false
	}
	if f.Partial || len(f.Files) == 0 || len(f.Submodules) > 0 || p.Risky(f) {
		return false
	}
	pats := p.noTestsPatterns(f)
	if len(pats) == 0 {
		return false
	}
	for _, file := range f.Files {
		if !anyFold(pats, file) {
			return false
		}
	}
	return true
}

// noTestsText is the sentence a decision adds when "Needs no tests" counts
// a pull request's tests as passing.
func noTestsText(p Policy, f Facts) string {
	return "No tests ran within 15 minutes of its last push, and every changed file is in \"Needs no tests\" (" + list(p.noTestsPatterns(f)) + "), so tests count as passing"
}

// validateNeedsNoTests checks "Needs no tests": the form of each pattern,
// and, when readable (Validate, not ValidateSaved), that it is readable and
// NeedsNoTestsProblem accepts it against p's risky files. A saved pattern
// the risky files now refuse is kept, as Decide leaves it out.
func (p Policy) validateNeedsNoTests(readable bool) error {
	if len(p.NeedsNoTests) > MaxPatterns {
		return fmt.Errorf("Needs no tests: keep to %d file patterns or fewer.", MaxPatterns)
	}
	risky := p.RiskyPaths()
	for _, g := range p.NeedsNoTests {
		if g == "" || len(g) > MaxPattern || badText(g) {
			return fmt.Errorf("Needs no tests: each file pattern must be 1 to %d characters, without commas or hidden characters.", MaxPattern)
		}
		if why := patternList(g); why != "" {
			return fmt.Errorf("Needs no tests: %s", why)
		}
		if strings.HasPrefix(g, "@") {
			return fmt.Errorf("Needs no tests: %q isn't a file pattern: patterns here can't start with @. Write the folder, like docs/**.", g)
		}
		if !readable {
			continue
		}
		if !readablePattern(g) {
			return fmt.Errorf("Needs no tests: this file pattern can't be read: %q. Check its [ ] brackets and \\ characters, or remove it.", g)
		}
		if why := NeedsNoTestsProblem(g, risky); why != "" {
			return fmt.Errorf("%s", why)
		}
	}
	return nil
}

// NeedsNoTestsChanges says what changes in merge.needs_no_tests from saved
// to now: a pattern added is looser (its changes may merge with no tests),
// one removed stricter. Patterns are compared ignoring case.
func NeedsNoTestsChanges(saved, now Policy) []Change {
	var out []Change
	if added := missing(now.NeedsNoTests, saved.NeedsNoTests); len(added) > 0 {
		out = append(out, Change{ChangeLooser, "Looser: changes in these paths may merge with no tests: " + firstFew(added) + "."})
	}
	if removed := missing(saved.NeedsNoTests, now.NeedsNoTests); len(removed) > 0 {
		out = append(out, Change{ChangeStricter, "Stricter: changes in these paths need tests again: " + firstFew(removed) + "."})
	}
	return out
}
