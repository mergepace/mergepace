package agentrules

import (
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/principles"
)

func TestPacksAreValidAndFitTogether(t *testing.T) {
	t.Parallel()
	var all []Pack
	for _, p := range Packs() {
		all = append(all, p)
		blocks, n, err := AddPacks("this repository", nil, []Pack{p})
		if err != nil || n != len(p.Lines) || len(blocks) != n {
			t.Fatalf("%s alone: %d added, %v", p.ID, n, err)
		}
		plain(t, p.ID, p.Asks)
		for _, l := range p.Lines {
			plain(t, p.ID+" › "+l.Block.Title, l.Says)
		}
	}
	// Every pack on one level fits the limits.
	if _, n, err := AddPacks("this repository", nil, all); err != nil || n != 10 {
		t.Fatalf("all packs: %d added, %v", n, err)
	}
}

// plain: what a set says about itself is a short sentence or two, with no name
// of a setting or an answer.
func plain(t *testing.T, of, says string) {
	t.Helper()
	if !strings.HasSuffix(says, ".") || len(strings.Fields(says)) > 30 {
		t.Errorf("%s: want a sentence or two, got %q", of, says)
	}
	for _, w := range []string{"Paths", "Advise", "Warn", "Send back", "Block merge", "until you", "checked by", "principle", "_", ":"} {
		if strings.Contains(says, w) {
			t.Errorf("%s: %q names %q", of, says, w)
		}
	}
}

func TestAddPacksRefusesWhatDoesNotFit(t *testing.T) {
	t.Parallel()
	var full []Block
	for i := 0; i < MaxBlocks-1; i++ {
		full = append(full, Block{Title: "Rule", Text: "x"})
	}
	// Small pull requests has three lines: only one block is free.
	small, _ := PackByID(PackSmall)
	out, n, err := AddPacks("this repository", full, []Pack{small})
	if err == nil || n != 0 || len(out) != len(full) {
		t.Fatalf("got %d added, %d blocks, %v; want a refusal that changes nothing", n, len(out), err)
	}
}

func TestAddPacksTwiceAddsOnce(t *testing.T) {
	t.Parallel()
	tests, _ := PackByID(PackTests)
	once, _, _ := AddPacks("x", nil, []Pack{tests})
	twice, n, err := AddPacks("x", once, []Pack{tests})
	if err != nil || n != 0 || len(twice) != len(once) {
		t.Fatalf("second add: %d added, %d blocks, %v", n, len(twice), err)
	}
}

// Security basics says plainly what holds a risky change and who decides when
// no reviewer agent is connected, and leaves out the outside-calls line.
func TestSecurityBasicsWords(t *testing.T) {
	t.Parallel()
	sec, _ := PackByID(PackSecurity)
	if want := "Keep passwords and keys out of the code. Changes to risky files wait for a reviewer agent on a strong AI model."; sec.Asks != want {
		t.Errorf("asks: %q", sec.Asks)
	}
	if strings.Contains(sec.Asks, "other services") {
		t.Errorf("asks names outside calls: %q", sec.Asks)
	}
	for _, l := range sec.Lines {
		if l.RiskyFilesRule && !strings.Contains(l.Says, "With none connected, a person has to approve it.") {
			t.Errorf("risky line says %q", l.Says)
		}
	}
}

func TestOutsideCallsLineStartsOff(t *testing.T) {
	t.Parallel()
	sec, _ := PackByID(PackSecurity)
	var off, risky int
	for _, l := range sec.Lines {
		if l.OffUntilPicked {
			off++
			if l.Block.Fails() != Advise {
				t.Errorf("outside calls starts at %s; it must stay off until a person gives the text to look for", l.Block.Fails())
			}
		}
		if l.RiskyFilesRule {
			risky++
		}
	}
	if off != 1 || risky != 1 {
		t.Fatalf("off=%d risky=%d, want 1 and 1", off, risky)
	}
}

// A ready-made rule names no language, framework or code folder: it has to
// work the same in any repository. The secret patterns are formats of keys,
// so they are left out.
func TestPacksNameNoLanguageOrFolder(t *testing.T) {
	t.Parallel()
	banned := regexp.MustCompile(`(?i)net/http|\bgolang\b|\bgo (code|files?|modules?)\b|python|javascript|typescript|\brust\b|\bruby\b|\bphp\b|django|rails|\breact\b|\.(go|py|js|ts|rb|rs|java|md)\b|\b(src|lib|app|cmd|internal|pkg|docs)/`)
	for _, p := range Packs() {
		for _, l := range p.Lines {
			b := l.Block
			texts := append([]string{b.Title, b.Text, l.Says}, b.AppliesTo...)
			if b.Check != nil {
				texts = append(texts, b.Check.Paths...)
				if b.Check.Kind != principles.AddsPattern || b.Title != "No secrets in the code" {
					texts = append(texts, b.Check.Pattern)
				}
			}
			for _, s := range texts {
				if m := banned.FindString(s); m != "" {
					t.Errorf("%s / %s names %q in %q", p.ID, b.Title, m, s)
				}
			}
		}
	}
}

// Outside calls starts off and has no text to look for; Docs change with
// code is the reviewer's, with no folders.
func TestOutsideCallsAndDocsHaveNoBuiltInLookups(t *testing.T) {
	t.Parallel()
	for _, p := range Packs() {
		for _, l := range p.Lines {
			switch l.Block.Title {
			case "Outside calls in one place":
				if l.Block.Check != nil || l.Block.Fails() != Advise || !l.OffUntilPicked {
					t.Errorf("outside calls must start off with no text to look for: %+v", l.Block)
				}
			case "Docs change with code":
				if l.Block.Check != nil || len(l.Block.AppliesTo) > 0 || l.Block.CheckedBy != ByReviewer {
					t.Errorf("docs change with code must be the reviewer's, with no folders: %+v", l.Block)
				}
			}
		}
	}
}

// Rules a repository already added stay as they are: AddPacks skips a line
// whose title is there, so the old docs and outside-calls blocks come back
// unchanged and no second copy is added.
func TestAddPacksKeepsOldRulesUnchanged(t *testing.T) {
	t.Parallel()
	oldDocs := Block{Title: "Docs change with code", Text: "old", Principle: Principle{
		CheckedBy: ByRule, WhenFails: Warn, AppliesTo: []string{"src/**"},
		Check: &principles.Check{Kind: principles.CodeWithoutDocs, Paths: []string{"docs/**"}}}}
	oldCalls := Block{Title: "Outside calls in one place", Text: "old", Principle: Principle{
		CheckedBy: ByRule, WhenFails: Warn,
		Check: &principles.Check{Kind: principles.AddsPattern, Pattern: "net/http"}}}
	saved := []Block{oldDocs, oldCalls}
	docs, _ := PackByID(PackDocs)
	sec, _ := PackByID(PackSecurity)
	out, _, err := AddPacks("x", saved, []Pack{docs, sec})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range saved {
		var found int
		for _, b := range out {
			if b.Title != want.Title {
				continue
			}
			found++
			if b.Text != want.Text || b.CheckedBy != want.CheckedBy || b.Fails() != want.Fails() ||
				!reflect.DeepEqual(b.AppliesTo, want.AppliesTo) || !reflect.DeepEqual(b.Check, want.Check) {
				t.Errorf("%s changed: %+v", want.Title, b)
			}
		}
		if found != 1 {
			t.Errorf("%s appears %d times, want 1", want.Title, found)
		}
	}
}
