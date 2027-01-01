package mergerule

import (
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/match"
)

// reviewed is a green change by an agent, approved by one reviewer agent.
func reviewed(files ...string) Facts {
	return Facts{Number: 7, Head: "abc", Files: files, Lines: 20, CI: Passing, CIState: "passing", ByAgent: true, Reviewers: []string{"reviewer-1"}}
}

// A folder on the risky-files list needs a person however it is typed, lists
// saved before included (#1770).
func TestRiskyFolderNeedsAPersonHoweverTyped(t *testing.T) {
	t.Parallel()
	if d := Default().Decide(reviewed("internal/other/post.go")); !d.Allowed {
		t.Fatalf("a change to no risky file waits: %+v", d)
	}
	for pattern, file := range map[string]string{
		"internal/ledger/**":     "internal/ledger/post.go",
		"internal/ledger":        "internal/ledger/post.go",
		"internal/ledger/":       "internal/ledger/post.go",
		"./internal/ledger/**":   "internal/ledger/post.go",
		"/internal/ledger/**":    "internal/ledger/post.go",
		`internal\ledger\**`:     "internal/ledger/post.go",
		"Internal/Ledger":        "internal/ledger/post.go",
		"app/[tenant]/ledger/**": "app/[tenant]/ledger/route.ts",
		"app/[tenant]/ledger":    "app/[tenant]/ledger/route.ts",
	} {
		f := reviewed(file)
		f.RiskyFiles = []string{pattern}
		if d := Default().Decide(f); d.Allowed || d.Outcome.Kind != People || d.Name != LineRisky {
			t.Errorf("%q: %s merges with one reviewer agent: %s", pattern, file, d.Why)
		}
		if !Default().Risky(f) {
			t.Errorf("%q: %s isn't risky", pattern, file)
		}
		own := Policy{Rules: []Rule{{When: Cond{Touches: []string{pattern}}}}}
		if n := own.RiskyFiles([]string{file, "readme.txt"}); n != 1 {
			t.Errorf("%q: %d risky files counted, want 1", pattern, n)
		}
	}
}

// A "touches" line whose folder matched no file until now decides only where
// it is the stricter one: rules saved before never let more merge.
func TestFolderLineSavedBeforeNeverLoosens(t *testing.T) {
	t.Parallel()
	line := func(name, folder string, then Outcome) Rule {
		return Rule{Name: name, When: Cond{Touches: []string{folder}}, Then: then}
	}
	agent, reviewer, person := Outcome{Kind: AgentMerges}, Outcome{Kind: ReviewerAgent}, Outcome{Kind: People, People: 1}
	for _, c := range []struct {
		name  string
		rules []Rule
		def   Outcome
		want  string
		kind  string
	}{
		{"a looser line stays as it was", []Rule{line("Docs", "docs/", agent)}, reviewer, "Everything else", ReviewerAgent},
		{"written out, it decides", []Rule{line("Docs", "docs/**", agent)}, reviewer, "Docs", AgentMerges},
		{"a stricter line holds", []Rule{line("Guides", "docs/", person)}, reviewer, "Guides", People},
		{"a stricter line holds over a later match", []Rule{line("Guides", "docs", person), line("All", "**", agent)}, reviewer, "Guides", People},
		{"a later stricter match holds over it", []Rule{line("Docs", "docs", agent), line("All", "**", person)}, agent, "All", People},
		{"an earlier match still decides", []Rule{line("All", "**", agent), line("Guides", "docs", person)}, reviewer, "All", AgentMerges},
		{"the strictest of two holds", []Rule{line("A", "docs", reviewer), line("B", "docs/", person)}, agent, "B", People},
	} {
		p := Policy{Rules: c.rules, Default: c.def}
		if d := p.Decide(reviewed("docs/a.txt")); d.Name != c.want || d.Outcome.Kind != c.kind {
			t.Errorf("%s: decided by %q (%s), want %q (%s)", c.name, d.Name, d.Outcome.Kind, c.want, c.kind)
		}
	}
	// "Only touches" lets through, so it reads a folder as written.
	only := Policy{Rules: []Rule{{Name: "Docs", When: Cond{OnlyIn: []string{"docs/"}}, Then: agent}}, Default: person}
	if d := only.Decide(reviewed("docs/a.txt")); d.Allowed {
		t.Errorf("a saved \"only touches docs/\" now lets a change merge: %s", d.Why)
	}
}

// A folder that needs no tests stays out of a risky folder, however that one
// is typed.
func TestNeedsNoTestsStaysOutOfATypedRiskyFolder(t *testing.T) {
	t.Parallel()
	for _, risky := range []string{"internal/ledger", "/internal/ledger/", "internal/ledger/**"} {
		if NeedsNoTestsProblem("internal/ledger/docs/**", []string{risky}) == "" {
			t.Errorf("internal/ledger/docs/** needs no tests though %q is risky", risky)
		}
		if why := NeedsNoTestsProblem("internal/other/**", []string{risky}); why != "" {
			t.Errorf("internal/other/** is refused for %q: %s", risky, why)
		}
		p, f := Policy{NeedsNoTests: []string{"internal/ledger/docs/**"}}, reviewed("internal/ledger/docs/a.md")
		f.RiskyFiles, f.CI, f.CIState, f.HeadAge = []string{risky}, NotPassing, "none", 2*NoTestsAfter
		if p.needsNoTests(f) {
			t.Errorf("a change in the risky folder %q needs no tests", risky)
		}
	}
}

// Mergepace's own list stays in force beside a team's own entries when the
// saved list names it (RiskyMarker).
func TestRiskyListCanAddToTheDefault(t *testing.T) {
	t.Parallel()
	for _, file := range []string{"go.mod", "internal/ledger/post.go"} {
		f := reviewed(file)
		f.RiskyFiles = []string{RiskyMarker, "internal/ledger/**"}
		if d := Default().Decide(f); d.Name != LineRisky {
			t.Errorf("%s: decided by %q, want the risky files line: %s", file, d.Name, d.Why)
		}
		if strings.Contains(Default().Decide(f).Why, RiskyMarker) {
			t.Errorf("the reason names %s: %s", RiskyMarker, Default().Decide(f).Why)
		}
	}
	f := reviewed("go.mod")
	if f.RiskyFiles = []string{"internal/ledger/**"}; Default().Decide(f).Name == LineRisky {
		t.Error("a list that replaced the default one names go.mod risky")
	}
	if got := RiskyList([]string{RiskyMarker, "a/**", Sensitive[0]}); len(got) != len(Sensitive)+1 {
		t.Errorf("RiskyList has %d entries, want %d", len(got), len(Sensitive)+1)
	}
	if len(RiskyList(nil)) != len(Sensitive) {
		t.Error("no list isn't the default one")
	}
}

// A linked folder with brackets in its name holds its files.
func TestLinkedFolderWithBrackets(t *testing.T) {
	t.Parallel()
	dirs, _ := LinkedOf([]string{"app/[slug] + api/slug"}).Widen([]string{"app/[slug]/page.tsx"}, []string{"app/[slug]"}, false)
	if len(dirs) != 2 {
		t.Errorf("a change in app/[slug] counts for %q, want api/slug too", dirs)
	}
}

// What CODEOWNERS names is risky, brackets and all.
func TestOwnedFolderWithBracketsIsRisky(t *testing.T) {
	t.Parallel()
	var found []string
	for _, e := range match.Find(match.Input{Tree: []string{"app/[tenant]/ledger/route.ts"}, Codeowners: "/app/[tenant]/ledger/ @acme/finance\n"}).Risky {
		found = append(found, e.Pattern)
	}
	if d := Default().WithFound(found).Decide(reviewed("app/[tenant]/ledger/route.ts")); d.Allowed {
		t.Errorf("an owned file merges with one reviewer agent: %s", d.Why)
	}
}
