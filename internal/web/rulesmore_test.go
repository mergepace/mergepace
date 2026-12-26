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

func TestRulesMoreFoldsShowTheirValue(t *testing.T) {
	t.Parallel()

	site, _ := settingsSite(t)
	_, page := get(t, noFollow(), site.URL+"/r/acme/app/rules?open=more")
	for id, want := range map[string]string{
		"more-labels":    "Task labels Task label: agent-ready",
		"more-conflicts": "Fix merge conflicts ",
		"more-tasks":     "Where tasks come from GitHub issues",
		"more-stop":      "Stop using Mergepace here ",
	} {
		if got := moreSummary(t, page, id); !strings.HasPrefix(got, want) {
			t.Errorf("%s: summary %q, want it to start %q", id, got, want)
		}
	}
	// Left out until built, not shown empty.
	for _, gone := range []string{"Shared notifications"} {
		if strings.Contains(page, gone) {
			t.Errorf("Rules › More shows %q, which is not built yet", gone)
		}
	}
	// Folds sit under More and start closed when nothing needs a look.
	_, inside, _ := moreSettings(t, page)
	for _, id := range []string{"more-labels", "more-conflicts", "more-tasks", "more-stop"} {
		tag := regexp.MustCompile(`<details[^>]*id="` + id + `"[^>]*>`).FindString(inside)
		if tag == "" {
			t.Errorf("#%s is not under More", id)
		} else if strings.Contains(tag, " open") {
			t.Errorf("#%s starts open: %s", id, tag)
		}
	}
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
		{"digest on", settingsForm{Digest: &digestSettings{Connected: true}}, "more-digest", "Sent once a day"},
		{"digest off", settingsForm{}, "more-digest", "Off"},
		{"unknown", settingsForm{}, "more-nothing", ""},
	}
	for _, tc := range tests {
		if got := tc.f.MoreValue(tc.item); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

// Every anchor another page links to lands on an element under More, and the
// fold that holds it is the one app.js opens (it opens each closed fold
// around the target). The old anchors stay, so links in agents' notes and
// bookmarks keep working.
func TestRulesMoreDeepLinks(t *testing.T) {
	t.Parallel()

	site, _ := settingsSite(t)
	_, page := get(t, noFollow(), site.URL+"/r/acme/app/rules?open=more")
	_, inside, _ := moreSettings(t, page)
	for anchor, fold := range map[string]string{
		"more-labels": "more-labels", "more-conflicts": "more-conflicts", "more-stop": "more-stop",
		"focus": "more-labels", "conflicts": "more-conflicts", "stop-using": "more-stop",
	} {
		at := strings.Index(inside, `id="`+anchor+`"`)
		if at < 0 {
			t.Errorf("#%s is not under More", anchor)
			continue
		}
		fi := strings.Index(inside, `id="`+fold+`"`)
		if fi < 0 || fi > at {
			t.Errorf("#%s does not sit in the #%s fold", anchor, fold)
			continue
		}
		// The fold is not closed again before the anchor.
		rest := inside[fi:at]
		if strings.Count(rest, "</details>") > strings.Count(rest, "<details") {
			t.Errorf("#%s is outside the #%s fold", anchor, fold)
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
