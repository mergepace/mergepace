package agentrules

import (
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/principles"
)

// Every looser case the design lists makes a "Looser:" line, and the same
// change the other way (stricter) makes none.
func TestLooserEveryCase(t *testing.T) {
	t.Parallel()
	with := func(b Block, id string, edit func(*Block)) Block {
		b = Clean([]Block{b})[0]
		b.ID = id
		if b.Check != nil {
			c := *b.Check
			b.Check = &c
		}
		if edit != nil {
			edit(&b)
		}
		return b
	}
	level := func(blocks ...Block) Level { return Repository("acme/app", blocks) }
	lines := principles.Check{Kind: principles.MaxLines, Max: 400}
	files := principles.Check{Kind: principles.MaxFiles, Max: 20}
	pattern := principles.Check{Kind: principles.AddsPattern, Pattern: "net/http"}
	tests := principles.Check{Kind: principles.CodeWithoutTests, Pairs: []principles.Pair{{Code: "**/*.go", Test: "**/*_test.go"}}}
	docs := principles.Check{Kind: principles.CodeWithoutDocs, Paths: []string{"docs/**"}}
	onlyIn := principles.Check{Kind: principles.OnlyIn, Paths: []string{"internal/**"}}
	touches := principles.Check{Kind: principles.Touches, Paths: []string{"ci/**", "go.mod"}}
	for _, c := range []struct {
		name     string
		old, new Block
		want     string
	}{
		{"a move down the order", ruleP("Small", SendBack, lines), ruleP("Small", BlockMerge, lines), "goes from Send back to Block merge"},
		{"to Advise", reviewerP("Clean", Warn), reviewerP("Clean", Advise), "goes from Warn to Advise"},
		{"removing the rule check", with(ruleP("Small", Warn, lines), "", func(b *Block) { b.CheckedBy = ByBoth }), reviewerP("Small", Warn), "no longer checked by a rule"},
		{"removing the reviewer check", with(ruleP("Small", Warn, lines), "", func(b *Block) { b.CheckedBy = ByBoth }), ruleP("Small", Warn, lines), "no longer checked by the reviewer"},
		{"narrowing applies to (from every file)", reviewerP("Clean", Warn), with(reviewerP("Clean", Warn), "", func(b *Block) { b.AppliesTo = []string{"internal/**"} }), "looks at fewer files"},
		{"narrowing applies to (a pattern removed)", with(reviewerP("Clean", Warn), "", func(b *Block) { b.AppliesTo = []string{"internal/**", "cmd/**"} }), with(reviewerP("Clean", Warn), "", func(b *Block) { b.AppliesTo = []string{"internal/**"} }), "looks at fewer files"},
		{"adding except in", reviewerP("Clean", Warn), with(reviewerP("Clean", Warn), "", func(b *Block) { b.ExceptIn = []string{"vendor/**"} }), "skips more files"},
		{"raising max_lines", ruleP("Small", Warn, lines), with(ruleP("Small", Warn, lines), "", func(b *Block) { b.Check.Max = 800 }), "allows more lines (800, was 400)"},
		{"raising max_files", ruleP("Small", Warn, files), with(ruleP("Small", Warn, files), "", func(b *Block) { b.Check.Max = 21 }), "allows more files (21, was 20)"},
		{"changing an adds_pattern text", ruleP("Calls", Warn, pattern), with(ruleP("Calls", Warn, pattern), "", func(b *Block) { b.Check.Pattern = "net/http\"" }), "looks for different text"},
		{"making adds_pattern a regexp", ruleP("Calls", Warn, pattern), with(ruleP("Calls", Warn, pattern), "", func(b *Block) { b.Check.Regexp = true }), "looks for different text"},
		{"adding a test pattern", ruleP("Tests", Warn, tests), with(ruleP("Tests", Warn, tests), "", func(b *Block) {
			b.Check.Pairs = append(b.Check.Pairs, principles.Pair{Code: "**/*.go", Test: "**/*.go"})
		}), "counts more files as tests"},
		{"removing a code pattern", with(ruleP("Tests", Warn, tests), "", func(b *Block) {
			b.Check.Pairs = append(b.Check.Pairs, principles.Pair{Code: "**/*.ts", Test: "**/*.test.ts"})
		}), with(ruleP("Tests", Warn, tests), "", func(b *Block) {
			b.Check.Pairs = []principles.Pair{{Code: "**/*.go", Test: "**/*_test.go"}}
		}), "counts fewer files as code"},
		{"adding a docs path", ruleP("Docs", Warn, docs), with(ruleP("Docs", Warn, docs), "", func(b *Block) { b.Check.Paths = append(b.Check.Paths, "README.md") }), "counts more files as docs"},
		{"adding an only_in entry", ruleP("Inside", Warn, onlyIn), with(ruleP("Inside", Warn, onlyIn), "", func(b *Block) { b.Check.Paths = append(b.Check.Paths, "cmd/**") }), "allows changes in more places"},
		{"removing a touches entry", ruleP("CI", Warn, touches), with(ruleP("CI", Warn, touches), "", func(b *Block) { b.Check.Paths = []string{"go.mod"} }), "watches fewer files"},
		{"another kind of check", ruleP("Small", Warn, lines), ruleP("Small", Warn, files), "checks max_files now instead of max_lines"},
		{"a reviewer-checked principle's text", reviewerP("Clean", Warn), with(reviewerP("Clean", Warn), "", func(b *Block) { b.Text = "Some dead code is fine." }), "new text for the reviewer"},
		{"not sent to reviewers", reviewerP("Clean", Warn), with(reviewerP("Clean", Warn), "", func(b *Block) { b.Roles = []string{RoleBuilder} }), "no longer sent to reviewers"},
		{"made a plain block", reviewerP("Clean", Warn), Block{Title: "Clean", Text: "Clean text"}, "is removed"},
	} {
		o, n := with(c.old, "p2", nil), with(c.new, "p2", nil)
		got := Looser(level(o), level(n))
		if len(got) == 0 || !strings.Contains(strings.Join(got, "\n"), c.want) {
			t.Errorf("%s: got %q, want a line with %q", c.name, got, c.want)
			continue
		}
		if !strings.HasPrefix(got[0], `Looser: repo:p2 "`) && !strings.HasPrefix(got[0], "Looser: repo:p2 ") {
			t.Errorf("%s: line doesn't name the principle: %q", c.name, got[0])
		}
		// The same change the other way round loosens nothing it lists
		// for this case, unless any change counts (a text or pattern).
		if c.want == "looks for different text" || c.want == "new text for the reviewer" {
			continue
		}
		if back := Looser(level(n), level(o)); strings.Contains(strings.Join(back, "\n"), c.want) {
			t.Errorf("%s: the stricter way round is looser too: %q", c.name, back)
		}
	}
}

// Removing a principle that isn't Advise is looser; removing an Advise
// one, a plain block, or changing an Advise principle isn't; adding one
// isn't; a stricter override removed or eased is looser.
func TestLooserRemovalsAndOverrides(t *testing.T) {
	t.Parallel()
	p := func(b Block, id string) Block { b = Clean([]Block{b})[0]; b.ID = id; return b }
	warn, advise := p(reviewerP("Clean", Warn), "p1"), p(reviewerP("Docs", Advise), "p2")
	plain := Block{Title: "Plain", Text: "x"}
	repo := func(blocks ...Block) Level { return Repository("acme/app", blocks) }
	if got := Looser(repo(warn, advise, plain), repo()); len(got) != 1 || got[0] != `Looser: repo:p1 "Clean" is removed.` {
		t.Fatalf("removing: %q", got)
	}
	easedAdvise := advise
	easedAdvise.Text = "changed"
	easedAdvise.AppliesTo = []string{"docs/**"}
	if got := Looser(repo(advise), repo(easedAdvise)); got != nil {
		t.Fatalf("an Advise principle loosens nothing: %q", got)
	}
	if got := Looser(repo(), repo(warn, plain)); got != nil {
		t.Fatalf("adding: %q", got)
	}
	// A principle whose id changed counts as removed (ids are never reused).
	moved := warn
	moved.ID = "p3"
	if got := Looser(repo(warn), repo(moved)); len(got) != 1 || !strings.Contains(got[0], "is removed") {
		t.Fatalf("a new id: %q", got)
	}
	// Unchanged: nothing.
	if got := Looser(repo(warn, advise, plain), repo(warn, advise, plain)); got != nil {
		t.Fatalf("unchanged: %q", got)
	}

	with := func(o ...Override) Level { l := repo(); l.Overrides = o; return l }
	strict := Override{Principle: "server:p1", WhenFails: SendBack}
	if got := Looser(with(strict), with()); len(got) != 1 || got[0] != "Looser: the stricter override of server:p1 (Send back) is removed." {
		t.Fatalf("override removed: %q", got)
	}
	if got := Looser(with(strict), with(Override{Principle: "server:p1", WhenFails: Warn})); len(got) != 1 || !strings.Contains(got[0], "goes from Send back to Warn") {
		t.Fatalf("override eased: %q", got)
	}
	if got := Looser(with(), with(strict)); got != nil {
		t.Fatalf("override added: %q", got)
	}
}

// Taking a must-read mark off, removing a marked reference, or marking it
// for fewer roles or files is looser; marking one, or for more, isn't.
func TestReferencesLooser(t *testing.T) {
	t.Parallel()
	marked := Reference{Source: "web", Address: "https://docs.example.com/db", Title: "Database guide", MustRead: true,
		Roles: []string{"builder", "reviewer"}, Files: []string{"internal/store/**"}}
	edit := func(f func(*Reference)) []Reference {
		r := marked
		f(&r)
		return []Reference{r}
	}
	for _, c := range []struct {
		name string
		now  []Reference
		want string
	}{
		{"unmarked", edit(func(r *Reference) { r.MustRead = false }), `Looser: agents no longer must read "Database guide" (this repository): the mark is off.`},
		{"removed", nil, `Looser: agents no longer must read "Database guide" (this repository): it is removed.`},
		{"fewer roles", edit(func(r *Reference) { r.Roles = []string{"builder"} }), `Looser: "Database guide" (this repository) must be read by fewer roles.`},
		{"fewer files", edit(func(r *Reference) { r.Files = []string{"internal/store/a.go"} }), `Looser: "Database guide" (this repository) must be read on fewer tasks (files).`},
	} {
		got := ReferencesLooser("this repository", []Reference{marked}, c.now)
		if len(got) != 1 || got[0] != c.want {
			t.Errorf("%s: %q; want %q", c.name, got, c.want)
		}
	}
	for _, c := range []struct {
		name     string
		old, now []Reference
	}{
		{"marked", edit(func(r *Reference) { r.MustRead = false }), []Reference{marked}},
		{"every role", []Reference{marked}, edit(func(r *Reference) { r.Roles = nil })},
		{"every file", []Reference{marked}, edit(func(r *Reference) { r.Files = nil })},
		{"stay", []Reference{marked}, edit(func(r *Reference) { r.Version = VersionStay })},
		{"unmarked removed", edit(func(r *Reference) { r.MustRead = false }), nil},
	} {
		if got := ReferencesLooser("this repository", c.old, c.now); got != nil {
			t.Errorf("%s: %q; want nothing looser", c.name, got)
		}
	}
}
