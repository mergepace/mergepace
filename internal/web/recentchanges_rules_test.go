package web

import (
	"context"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/store"
)

func rulesSite(t *testing.T, current []agentrules.Block) (*panelSite, *histLevels) {
	t.Helper()
	p := newPanelSite(t)
	hl := p.hl
	hl.fakeLevels.set(&hl.fakeLevels.repo, levelsRepo, levels.AgentRules, levels.Entry{Value: current})
	b := func(t, x string) agentrules.Block { return agentrules.Block{Title: t, Text: x} }
	// Two saves in the past: B was removed (version 1), then Z added (2).
	hl.hist[levels.AgentRules] = []store.HistoryEntry{
		{Version: 2, ValueBefore: []agentrules.Block{b("A", "a"), b("C", "c")}},
		{Version: 1, ValueBefore: []agentrules.Block{b("A", "a"), b("B", "b"), b("C", "c")}},
	}
	p.app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return recentHist{hl} })
	return p, hl
}

var ruleUndoRe = regexp.MustCompile(`name="undo" value="([^"]*)"><button type="submit" aria-label="Undo: House rules ([^"]*)"`)

func undoTokens(body string) map[string]string {
	out := map[string]string{}
	for _, m := range ruleUndoRe.FindAllStringSubmatch(body, -1) {
		out[m[2]] = strings.NewReplacer("&amp;", "&", "&#43;", "+").Replace(m[1])
	}
	return out
}

func titlesOf(v any) []string {
	var out []string
	for _, b := range v.([]agentrules.Block) {
		out = append(out, b.Title)
	}
	return out
}

// Each line about a house rule has its own Undo, which puts back that rule
// and leaves every later change of other rules as it is.
func TestRuleUndoPutsBackOnlyThatRule(t *testing.T) {
	t.Parallel()
	b := func(t, x string) agentrules.Block { return agentrules.Block{Title: t, Text: x} }
	p, hl := rulesSite(t, []agentrules.Block{b("A", "a"), b("C", "c"), b("Z", "z")})
	_, _, body := p.hx(http.MethodGet, "/r/acme/app/panel/changes", nil)
	tokens := undoTokens(body)
	removed, added := tokens["removed “B”"], tokens["added “Z”"]
	if removed == "" || added == "" || len(tokens) != 2 {
		t.Fatalf("want an Undo on each of the two lines, got %v\n%s", tokens, panelText(body))
	}
	before := len(hl.savesMade())
	code, _, body := p.hx(http.MethodPost, "/r/acme/app/panel/changes", url.Values{"undo": {removed}})
	// Putting a rule back changes what agents are told, so it asks first,
	// as every Undo does; nothing is saved until the yes button.
	if !strings.Contains(body, `class="ui-looser"`) || len(hl.savesMade()) != before {
		t.Fatalf("want the question first and no save: %d\n%s", code, panelText(body))
	}
	code, _, body = p.hx(http.MethodPost, "/r/acme/app/panel/changes", panelUseIt(body))
	if code != http.StatusOK || strings.Contains(body, "Nothing was undone") {
		t.Fatalf("Undo: %d\n%s", code, panelText(body))
	}
	saves := hl.savesMade()
	if len(saves) != before+1 {
		t.Fatalf("saves %d, want one more than %d", len(saves), before)
	}
	got := titlesOf(saves[len(saves)-1].changes[0].Value)
	if want := []string{"A", "B", "C", "Z"}; !slices.Equal(got, want) {
		t.Errorf("after Undo: %v, want %v (B back, Z left alone)", got, want)
	}
}

// When that rule changed again since, there is no Undo, and a press that
// still comes says so and changes nothing.
func TestRuleUndoSaysChangedAgain(t *testing.T) {
	t.Parallel()
	b := func(t, x string) agentrules.Block { return agentrules.Block{Title: t, Text: x} }
	p, hl := rulesSite(t, []agentrules.Block{b("A", "a"), b("C", "c"), b("Z", "z")})
	_, _, body := p.hx(http.MethodGet, "/r/acme/app/panel/changes", nil)
	added := undoTokens(body)["added “Z”"]
	if added == "" {
		t.Fatalf("no Undo on the added rule:\n%s", panelText(body))
	}
	// Z was edited after it was added: a change of its own in the history.
	hl.fakeLevels.set(&hl.fakeLevels.repo, levelsRepo, levels.AgentRules, levels.Entry{Value: []agentrules.Block{b("A", "a"), b("C", "c"), b("Z", "edited")}})
	hl.hmu.Lock()
	hl.hist[levels.AgentRules] = append([]store.HistoryEntry{{Version: 3, ValueBefore: []agentrules.Block{b("A", "a"), b("C", "c"), b("Z", "z")}}}, hl.hist[levels.AgentRules]...)
	hl.hmu.Unlock()
	_, _, body = p.hx(http.MethodGet, "/r/acme/app/panel/changes", nil)
	if _, ok := undoTokens(body)["added “Z”"]; ok {
		t.Error("offered Undo on a rule that changed again")
	}
	before := len(hl.savesMade())
	_, _, body = p.hx(http.MethodPost, "/r/acme/app/panel/changes", url.Values{"undo": {added}})
	if !strings.Contains(panelText(body), "changed again since") || len(hl.savesMade()) != before {
		t.Errorf("want \"changed again\" and no save, saves %d→%d:\n%s", before, len(hl.savesMade()), panelText(body))
	}
}

// Names: a rename says so, and one press that changes one rule is one line.
func TestNamedChangesSayRenamed(t *testing.T) {
	t.Parallel()
	b := func(t, x string) agentrules.Block { return agentrules.Block{Title: t, Text: x} }
	got := namedChanges([]agentrules.Block{b("Old", "x"), b("Keep", "k")}, []agentrules.Block{b("New", "x"), b("Keep", "k")})
	if got != "renamed “Old” to “New”" {
		t.Errorf("got %q", got)
	}
	got = namedChanges([]agentrules.Block{b("Same", "x")}, []agentrules.Block{b("Same", "x"), b("Same", "x")})
	if got != "added “Same”" {
		t.Errorf("a second identical rule: %q", got)
	}
}
