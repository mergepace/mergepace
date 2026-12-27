package web

import (
	"html"
	"regexp"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/settings"
)

// #3354: each setting under Rules › More is a fold whose summary line says its
// value, so nobody opens a fold to find out. Settings are saved by the same
// handlers as before (their tests are unchanged).

// moreSummary is the summary line of the fold id on page, tags stripped.
func moreSummary(t *testing.T, page, id string) string {
	t.Helper()
	re := regexp.MustCompile(`(?s)<details[^>]*id="` + id + `"[^>]*>\s*<summary>(.*?)</summary>`)
	m := re.FindStringSubmatch(page)
	if m == nil {
		t.Fatalf("no fold %s with a summary line", id)
	}
	return strings.Join(strings.Fields(html.UnescapeString(anyTag.ReplaceAllString(m[1], " "))), " ")
}

// Each value follows its setting.
func TestSettingsFormMoreValue(t *testing.T) {
	t.Parallel()

	base := settings.Settings{Label: "agent-ready"}
	tests := []struct {
		name string
		f    settingsForm
		item string
		want string
	}{
		{"label", settingsForm{Settings: settings.Settings{Label: "go-agent"}}, "more-labels", "Task label: go-agent"},
		{"label default", settingsForm{Base: base}, "more-labels", "Task label: agent-ready"},
		{"conflicts on", settingsForm{TeamConflicts: true}, "more-conflicts", "On"},
		{"conflicts off", settingsForm{}, "more-conflicts", "Off"},
		{"unknown", settingsForm{}, "more-nothing", ""},
	}
	for _, tc := range tests {
		if got := tc.f.MoreValue(tc.item); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

// A problem in the form opens the folds so it is seen.
func TestRulesMoreOpenWhenFormNeedsALook(t *testing.T) {
	t.Parallel()

	if (settingsForm{}).MoreOpen() {
		t.Error("an untouched form opens the folds")
	}
	for name, f := range map[string]settingsForm{
		"problem": {Problem: "x"}, "bar problem": {BarProblem: "x"}, "looser": {Looser: []string{"Looser: x"}},
	} {
		if !f.MoreOpen() {
			t.Errorf("%s does not open the folds", name)
		}
	}
}
