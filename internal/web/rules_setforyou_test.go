package web

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// #3037: "Set for you" is open under the merge choice, outside the folded
// "More settings", and holds the limits (most agents at once, reviewers at
// once, agent starts a day) with no other copy of them on the page.
func TestRulesSetForYouIsOpenUnderTheMergeChoice(t *testing.T) {
	t.Parallel()

	srv, _, _ := mergeSite(t)
	page := getPage(t, srv.URL)
	outside, inside, _ := moreSettings(t, page)

	set := strings.Index(outside, `id="set-for-you"`)
	if set < 0 || strings.Contains(inside, `id="set-for-you"`) {
		t.Fatal(`"Set for you" is not outside More settings`)
	}
	question := strings.Index(outside, "When can agents' pull requests merge?")
	if question < 0 || question > set {
		t.Error(`"Set for you" does not come after the merge choice`)
	}
	// Not wrapped in a closed <details>: the text before it opens no
	// <details> it hasn't closed.
	// The Customize fold (#195) holds the whole merge form, so it is the
	// one fold allowed around it.
	before := strings.Replace(outside[:set], `<details class="ui-fold rules-customize"`, "", 1)
	if strings.Count(before, "<details") != strings.Count(before, "</details>") {
		t.Error(`"Set for you" sits inside a folded section`)
	}
	// The limits are not rows of Set for you any more: they have one home,
	// Agents (#3135).
	for _, limit := range []string{"Most agents at once", "Fewest agents at once", "Reviewers at once", "Agent starts a day", `id="most-agents"`, `id="fewest-agents"`, `id="reviewers-at-once"`} {
		if strings.Contains(outside[set:], limit) {
			t.Errorf("Set for you still has %q", limit)
		}
	}
	for _, limit := range []string{"Most agents at once", "Reviewers at once", "Agent starts a day"} {
		if strings.Contains(inside, limit) {
			t.Errorf("%q is also under More settings", limit)
		}
	}
}

// #3135: the Rules page shows the limits in force in one line and links to
// Team › How much agents may do, their one home.
func TestRulesLimitsCardLinksToAgents(t *testing.T) {
	t.Parallel()

	srv, _, _ := mergeSite(t)
	page := getPage(t, srv.URL)
	outside, _, _ := moreSettings(t, page)
	card := strings.Index(outside, `id="pace"`)
	set := strings.Index(outside, `id="set-for-you"`)
	question := strings.Index(outside, "When can agents' pull requests merge?")
	if card < 0 || set < question || card < set {
		t.Fatalf("the limits card isn't after the merge choice and Set for you (%d, %d, %d)", question, set, card)
	}
	line, _, _ := strings.Cut(outside[card:], "</li>")
	for _, want := range []string{"How much agents may do", " at once · ", " reviewers · ", " agent starts a day", `href="/r/acme/app/agents?open=atonce"`, "Set in one place, on Team."} {
		if !strings.Contains(line, want) {
			t.Errorf("the limits card lacks %q:\n%s", want, line)
		}
	}
}

// No page says "Set for you" about a limit, nor the old names for them.
func TestTemplatesNameNoOldLimitHome(t *testing.T) {
	t.Parallel()

	files, err := filepath.Glob("templates/*.html")
	if err != nil || len(files) == 0 {
		t.Fatalf("templates: %v, %d", err, len(files))
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, bad := range []string{"How much can agents use?", "tasks a day", "starts a day are under Set for you", "under Rules › Set for you"} {
			if strings.Contains(string(b), bad) {
				t.Errorf("%s still says %q", f, bad)
			}
		}
	}
}
