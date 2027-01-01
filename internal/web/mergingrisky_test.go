package web

import (
	"context"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/web/panels"
)

// Merging › Risky files: a folder typed by its name is saved as the folder,
// on top of Mergepace's own list, and the page says one thing about risky
// files (#1770).
func TestRiskyFilesPanelAddsAFolder(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	body := p.save("risky", url.Values{"risky_files": {"internal/ledger"}})
	want := []string{mergerule.RiskyMarker, "internal/ledger/**"}
	if got, _ := p.saved(levels.RiskyFiles).([]string); !slices.Equal(got, want) {
		t.Fatalf("saved %q, want %q\n%s", got, want, panelText(body))
	}
	cfg, err := p.app.repoConfigChecked(context.Background(), "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{"internal/ledger/post.go", "go.mod"} {
		f := mergerule.Facts{Head: "abc", Files: []string{file}, Lines: 3, CI: mergerule.Passing, CIState: "passing", ByAgent: true, Reviewers: []string{"rev"}}
		if d := cfg.Merge.Decide(f); d.Allowed || d.Name != mergerule.LineRisky {
			t.Errorf("%s is decided by %q: %s", file, d.Name, d.Why)
		}
	}
	panel := p.open("risky")
	has(t, panel, "internal/ledger/**", "What you write here adds to them.")
	lacks(t, panel, mergerule.RiskyMarker)

	has(t, p.open("level"), "Risky files need a person.")
	p.save("risky", url.Values{"merge.risky": {"reviewer:1"}})
	level := p.open("level")
	has(t, level, "Risky files need 1 reviewer agent.")
	lacks(t, level, "Risky files need a person.")
}

// A folder typed in the rules editor is the folder, as a ticked one is.
func TestRulesEditorReadsATypedFolder(t *testing.T) {
	t.Parallel()
	r := httptest.NewRequest("POST", "/", strings.NewReader(url.Values{"n": {"1"}, "r1_has": {condTouches}, "r1_then": {"people"}, "r1_" + condTouches + "_typed": {"src/, docs"}, "r1_" + condTouches: {"old/"}}.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if err := r.ParseForm(); err != nil {
		t.Fatal(err)
	}
	lines, _, _ := customizeForm(r, nil, panels.Files{})
	if len(lines) != 1 || !slices.Equal(lines[0].Rule.When.Touches, []string{"old/", "src/**", "docs/**"}) {
		t.Errorf("the line is read as %+v", lines)
	}
}

// A place the repository doesn't have isn't saved without a word, and what
// was typed stays in the box.
func TestRiskyFilesPanelRefusesAPlaceThatIsNotThere(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	keepTree(t, p.app)
	form := panelForm(p.open("risky"))
	form.Set("risky_files", "internal/legder")
	_, _, body := p.hx("POST", "/r/acme/app/panel/risky", form)
	if p.saved(levels.RiskyFiles) != nil {
		t.Fatalf("saved %q", p.saved(levels.RiskyFiles))
	}
	has(t, body, "internal/legder/** covers no file in this repository", ">internal/legder</textarea>")
	p.save("risky", url.Values{"risky_files": {"internal/web"}})
	has(t, p.open("risky"), "Covers 2 files now.")
}
