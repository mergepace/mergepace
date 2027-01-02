package knowledge

import (
	"net/url"
	"testing"

	"github.com/mergepace/mergepace/internal/agentrules"
)

func TestLocateFindsARuleByWhatItWasNotByPlace(t *testing.T) {
	t.Parallel()
	a := agentrules.Block{Title: "Small steps", Text: "One change per pull request."}
	b := agentrules.Block{Title: "Clear names", Text: "Name things well."}
	was := Print(b)
	if at, w := Locate([]agentrules.Block{a, b}, was, b.Title); at != 1 || w != Unmoved {
		t.Errorf("unmoved: %d %v", at, w)
	}
	if at, w := Locate([]agentrules.Block{b}, was, b.Title); at != 0 || w != Unmoved {
		t.Errorf("moved up: %d %v", at, w)
	}
	b2 := b
	b2.Text = "Changed."
	if at, w := Locate([]agentrules.Block{a, b2}, was, b.Title); at != 1 || w != Changed {
		t.Errorf("changed: %d %v", at, w)
	}
	if at, w := Locate([]agentrules.Block{a}, was, b.Title); at != -1 || w != Removed {
		t.Errorf("removed must not fall back to another rule: %d %v", at, w)
	}
}

func TestPanelOfNeverOpensAnotherRule(t *testing.T) {
	t.Parallel()
	a := agentrules.Block{Title: "Small steps", Text: "One."}
	b := agentrules.Block{Title: "Clear names", Text: "Two."}
	form := url.Values{"action": {"save"}, "rule_title.1": {"x"}, WasField + ".1": {Print(b)}, NameField + ".1": {b.Title}}
	if got := PanelOf(form, []agentrules.Block{a, b}, nil, false); got != Of(ToldID, Print(b)) {
		t.Errorf("found: %q", got)
	}
	// b is gone and a sits at 0: index 1 is past the end, and a at 1 must not be opened.
	if got := PanelOf(form, []agentrules.Block{a}, nil, false); got != "addrule" {
		t.Errorf("gone: %q", got)
	}
	if got := PanelOf(form, []agentrules.Block{a, {Title: "Third", Text: "3."}}, nil, false); got != "addrule" {
		t.Errorf("gone, another at its place: %q", got)
	}
}

func TestRemapMovesTypedTextToTheRuleItWasFor(t *testing.T) {
	t.Parallel()
	a := agentrules.Block{Title: "Small steps", Text: "One."}
	b := agentrules.Block{Title: "Clear names", Text: "Two."}
	form := url.Values{"rule_title.1": {"typed"}, WasField + ".1": {Print(b)}, NameField + ".1": {b.Title}, "action": {"save"}}
	got := Remap(form, []agentrules.Block{b})
	if got.Get("rule_title.0") != "typed" || got.Has("rule_title.1") || got.Get("action") != "save" {
		t.Errorf("remap: %v", got)
	}
	if got := Remap(form, []agentrules.Block{a}); got.Has("rule_title.0") || got.Has("rule_title.1") {
		t.Errorf("a gone rule keeps no fields: %v", got)
	}
}

func TestSameWordsIgnoresCaseSpacesAndEndPunctuation(t *testing.T) {
	t.Parallel()
	if !SameWords("Every change  comes with a TEST.", " every change comes with a test ") {
		t.Error("should match")
	}
	if SameWords("Every change comes with a test", "Every change comes with docs") || SameWords("", "") {
		t.Error("should not match")
	}
}

func TestLooksSecretPassesWordsAboutSecrets(t *testing.T) {
	t.Parallel()
	for _, ok := range []string{"Never put passwords in code", "Keep the token out of logs", "Use the API key from the environment"} {
		if agentrules.LooksSecret(ok) {
			t.Errorf("%q refused", ok)
		}
	}
	for _, bad := range []string{"password = \"" + "hunter2hunter2" + "\"", "-----BEGIN RSA " + "PRIVATE KEY-----", "AKIA" + "ABCDEFGHIJKLMNOP"} {
		if !agentrules.LooksSecret(bad) {
			t.Errorf("%q passed", bad)
		}
	}
}
