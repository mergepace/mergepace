package knowledge

import (
	"net/url"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/principles"
	"github.com/mergepace/mergepace/internal/web/ui"
)

func numberRule(text string) Rule {
	b := agentrules.Block{Title: "Few lines", Text: text, CheckedBy: agentrules.ByRule, WhenFails: agentrules.Warn,
		Check: &principles.Check{Kind: principles.MaxLines, Max: 400}}
	return Rule{ID: "r1.p1", Block: b, Key: "p1"}
}

func hasField(fs []ui.Field, name, value string) bool {
	for _, f := range fs {
		if f.Name == name && f.Value == value {
			return true
		}
	}
	return false
}

// After the words said 50, the panel offers "Check 50" and "Only change the
// words", each carrying what was typed.
func TestRuleNumberAskPanel(t *testing.T) {
	t.Parallel()
	r := numberRule("Keep a pull request to 400 changed lines or fewer.")
	d := Desk{At: at, Base: "/r/acme/app", May: true, Checked: "v1", Posted: url.Values{
		"title": {"Few lines"}, "text": {"Keep a pull request to 50 changed lines or fewer."}, "number": {"400"}}}
	var p ui.Panel
	p.Problem = "x"
	d.Show(&p, r)
	if p.Problem != "Mergepace still checks 400 lines. Check 50 too?" || p.Save == nil || p.Save.Label != "Check 50" ||
		p.Second == nil || p.Second.Label != "Only change the words" {
		t.Fatalf("panel: %+v", p)
	}
	if !hasField(p.Save.Fields, "number", "50") || !hasField(p.Save.Fields, NumberChoiceField, "check") ||
		!hasField(p.Second.Fields, "number", "400") || !hasField(p.Second.Fields, NumberChoiceField, "words") ||
		!hasField(p.Second.Fields, "text", "Keep a pull request to 50 changed lines or fewer.") {
		t.Fatalf("fields: %+v / %+v", p.Save.Fields, p.Second.Fields)
	}
}

// With several numbers or none, the panel says what is checked and lets the
// number change; with one, it shows nothing extra.
func TestRuleNumberShownBesideCheck(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		text string
		want bool
	}{{"Keep it small.", true}, {"400 lines, or 50 lines in risky folders.", true}, {"Keep to 400 lines.", false}} {
		var p ui.Panel
		Desk{At: at, Base: "/r/acme/app", May: true, Checked: "v1"}.Show(&p, numberRule(c.text))
		shown := false
		for _, f := range p.Fields {
			shown = shown || f.Name == "number" && strings.Contains(f.Label, "Checked: 400 lines")
		}
		if shown != c.want || c.want && !strings.Contains(p.Now, "Checked: 400 lines") || c.want && hasField(p.Save.Fields, "number", "400") {
			t.Errorf("%q: shown %v, want %v (%+v)", c.text, shown, c.want, p)
		}
	}
}
