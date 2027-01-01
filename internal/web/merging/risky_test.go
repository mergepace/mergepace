package merging

import (
	"slices"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/match"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/web/panels"
	"github.com/mergepace/mergepace/internal/web/ui"
)

// How careful says who risky files need as it is set, not as it came.
func TestLevelLineSaysWhoRiskyFilesNeed(t *testing.T) {
	t.Parallel()
	p, _ := mergerule.Preset("tests_pass")
	const line = "Changes merge once tests pass. Risky files need a person."
	for _, c := range []struct {
		then mergerule.Outcome
		want string
	}{
		{mergerule.Outcome{Kind: mergerule.People, People: 1}, line},
		{mergerule.Outcome{Kind: mergerule.People, People: 2}, "Changes merge once tests pass. Risky files need 2 people."},
		{mergerule.Outcome{Kind: mergerule.ReviewerAgent}, "Changes merge once tests pass. Risky files need 1 reviewer agent."},
		{mergerule.Outcome{Kind: mergerule.ReviewerAgent, Reviewers: 2}, "Changes merge once tests pass. Risky files need 2 reviewer agents."},
	} {
		if got := LevelLine(line, panels.WithRisky(p, c.then)); got != c.want {
			t.Errorf("%+v: %q, want %q", c.then, got, c.want)
		}
	}
	if got := LevelLine(line, mergerule.Policy{}); got != line {
		t.Errorf("rules of the repository's own: %q", got)
	}
}

// The row and the panel count the same thing: files.
func TestRiskyRowCountsFiles(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		f    Facts
		want string
	}{
		{Facts{Known: true, Risky: 1}, "1 file is risky: sign-in, keys, database changes."},
		{Facts{Known: true, Risky: 2300}, "2,300 files are risky: sign-in, keys, database changes."},
		{Facts{Known: true, Risky: 23, AtLeast: true}, "At least 23 files are risky: sign-in, keys, database changes."},
		{Facts{Known: true}, "as it was"},
	} {
		row := ui.Row{Line: "as it was"}
		if c.f.Show("risky", &row); row.Line != c.want {
			t.Errorf("%q, want %q", row.Line, c.want)
		}
	}
}

// The panel says what each line covers, whose list it is, and the code in
// docs folders, which every repository gets, in one row (T1-35: two files
// were said to hold 23 entries).
func TestRiskyListSaysWhatEachLineCovers(t *testing.T) {
	t.Parallel()
	files := panels.Files{Paths: []string{"internal/ledger/a.go", "internal/ledger/b.go", "go.mod"}, Whole: true}
	found := match.Find(match.Input{Tree: files.Paths}).Risky
	says, rows := RiskyList([]string{mergerule.RiskyMarker, "internal/ledger", "internal/legder/**"}, files)
	rows = append(rows, FoundRows(found, files, 50, true)...)
	if !strings.Contains(says, "adds to them") {
		t.Errorf("a list that adds: %q", says)
	}
	want := []ui.Row{
		{Title: "internal/ledger", Line: "Covers 2 files now."},
		{Title: "internal/legder/**", Line: "Covers no file now. Check the name, or remove it.", Tone: ui.ToneWarn},
		{Title: "go.mod", Line: "From go.mod. Covers 1 file now."},
	}
	for _, w := range want {
		if !slices.ContainsFunc(rows, func(r ui.Row) bool { return r.Title == w.Title && r.Line == w.Line && r.Tone == w.Tone }) {
			t.Errorf("no row %+v in %+v", w, rows)
		}
	}
	if n := len(rows); n != len(found)-len(match.DocsCode)+3 {
		t.Errorf("%d rows for %d found entries: %+v", n, len(found), rows)
	}
	if n := len(FoundRows(found, files, 50, false)); n != len(found) { // each can be typed as it was found
		t.Errorf("%d rows, want all %d", n, len(found))
	}
	if n := len(FoundRows(found, files, 2, false)); n != 2 {
		t.Errorf("%d rows, want at most 2", n)
	}
	if says, _ := RiskyList([]string{"internal/ledger/**"}, files); !strings.Contains(says, "in place of") {
		t.Errorf("a list that replaced Mergepace's own doesn't say so: %q", says)
	}
	if says, rows := RiskyList(nil, panels.Files{}); !strings.Contains(says, "adds to them") || len(rows) != 0 {
		t.Errorf("no list: %q, %+v", says, rows)
	}
}

// The row counts the folders rules name beside a ready-made answer too: the
// panel under it lists that rule.
func TestFoldersCountsARuleBesideAnAnswer(t *testing.T) {
	t.Parallel()
	p, _ := mergerule.Preset("only_docs")
	if got := Folders(p); len(got) != 0 {
		t.Fatalf("a ready-made answer names %q", got)
	}
	p.Rules = append(slices.Clone(p.Rules), mergerule.Rule{Name: "Deploys", When: mergerule.Cond{Touches: []string{"deploy/**", "internal/access/**"}}, Then: p.Default})
	if _, _, ready := mergerule.ReadBack(p); !ready {
		t.Fatal("the rules aren't read as an answer any more: the test needs another rule")
	}
	if got := Folders(p); !slices.Equal(got, []string{"deploy/", "internal/access/"}) {
		t.Errorf("Folders = %q", got)
	}
	row := ui.Row{}
	if (Facts{Policy: p, Known: true}).Show("folders", &row); row.Value != "2 folders" {
		t.Errorf("the row says %q", row.Value)
	}
}
