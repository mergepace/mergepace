package web

import (
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// A part that asks for itself and swaps itself (hx-get, hx-swap="outerHTML")
// names its own target. Without one htmx uses the target of a part around it:
// the question about errors on Rules, with nothing to ask, emptied the whole
// page that way.
func TestPartsThatLoadThemselvesNameTheirTarget(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob(filepath.Join("templates", "*.html"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no templates: %v", err)
	}
	tag := regexp.MustCompile(`<[a-z]+\b(?:[^<>{]|\{\{[^}]*\}\}|\{)*>`)
	disinherits := regexp.MustCompile(`hx-disinherit="([^"]*)"`)
	seen := 0
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, el := range tag.FindAllString(string(b), -1) {
			if !strings.Contains(el, "hx-get=") || !strings.Contains(el, `hx-swap="outerHTML"`) {
				continue
			}
			seen++
			if !strings.Contains(el, "hx-target=") {
				t.Errorf(`%s: add hx-target="this" hx-disinherit="hx-target" to %.140s…`, f, el)
			}
			// What it takes from its own answer is for itself too: a button in
			// it that opens the side panel took that part from the panel's
			// answer, found none, and left the page frozen with no panel.
			if out := disinherits.FindStringSubmatch(el); strings.Contains(el, `hx-target="this"`) && strings.Contains(el, "hx-select=") &&
				(out == nil || !slices.Contains(strings.Fields(out[1]), "hx-select")) {
				t.Errorf(`%s: add hx-select to the hx-disinherit of %.140s…`, f, el)
			}
		}
	}
	if seen < 20 {
		t.Errorf("found %d parts that load themselves, want 20 or more: does the pattern still match?", seen)
	}
}

// What a save on Agents did, asks or refuses stands under the row that was
// changed; a size, which changes several, says it over them.
func TestTeamAnswersUnderTheRow(t *testing.T) {
	t.Parallel()
	u, _ := limitsLevelsSite(t)
	limits := "/r/acme/app/agents/limits"
	usage := "/r/acme/app/agents/usage"
	for _, c := range []struct {
		name, post, row, want string
		form                  url.Values
	}{
		{"saved", limits, "limit-run_minutes", "Saved: Longest run 180 minutes → 120 minutes", url.Values{"run_minutes": {"120"}, "v": {u.limitsVersion()}}},
		{"asked", limits, "limit-merges_per_hour", "Looser: ", url.Values{"merges_per_hour": {"40"}}},
		{"refused", limits, "limit-review_rounds", "Nothing was saved: Review rounds must be a whole number", url.Values{"review_rounds": {"0"}}},
		{"a small form", limits, "limit-plan_limit", "Saved: Plan limits 95% → 90%", url.Values{"limit": {"plan_limit"}, "percent": {"90"}}},
		{"a usage row", usage, "usage-row-reviewers", "Reviewers at once 2 → 1", url.Values{"reviewers": {"1"}, "back": {"agents"}}},
		{"a size", usage, "", "Agent starts a day 24 → 10", url.Values{"preset": {"small"}, "back": {"agents"}}},
	} {
		if c.form.Get("v") == "" {
			c.form.Set("v", u.limitsVersion())
			if c.post == usage {
				c.form.Set("v", u.version())
			}
		}
		code, _, body := postHX(t, u.c, u.srv.URL, c.post, c.form)
		if code != http.StatusOK || strings.Count(body, c.want) != 1 {
			t.Errorf("%s: %d, %q shows %d times, want once\n%s", c.name, code, c.want, strings.Count(body, c.want), body)
			continue
		}
		at := ""
		if m := regexp.MustCompile(`<li class="ui-row" id="([^"]+)"`).FindAllStringSubmatch(body[:strings.Index(body, c.want)], -1); len(m) > 0 {
			at = m[len(m)-1][1]
		}
		if at != c.row {
			t.Errorf("%s: %q stands under row %q, want %q", c.name, c.want, at, c.row)
		}
	}
}
