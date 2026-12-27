package web

import (
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/levels"

	"github.com/mergepace/mergepace/internal/mergerule"
)

// Path lists keep their underscores on the Saved line.
func TestUndoValueTextKeepsPathUnderscores(t *testing.T) {
	t.Parallel()
	paths := []string{"docs/one_at_a_time.md", "api/openapi.yaml"}
	for _, set := range []levels.Setting{levels.OneAtATime, levels.RiskyFiles} {
		if got, want := undoValueText(levels.Def{Setting: set}, paths), "docs/one_at_a_time.md, api/openapi.yaml"; got != want {
			t.Errorf("%s: %q, want %q", set, got, want)
		}
	}
}

// The brake's controls each sit on their own line (#4908).
func TestRulesBrakeControlsOwnLines(t *testing.T) {
	t.Parallel()

	srv, _, _, c := signedInMergeSite(t)
	_, page := get(t, c, srv.URL+"/r/acme/app/rules?open=more")
	for _, name := range []string{`name="max_per_hour"`, `name="stop_after_break"`, `name="auto_revert"`, `name="fresh_base"`} {
		i := strings.Index(page, name)
		if i < 0 {
			t.Fatalf("no %s:\n%s", name, page)
		}
		start := strings.LastIndex(page[:i], "<p ")
		if start < 0 || !strings.HasPrefix(page[start:], `<p class="brake-control"><label>`) || strings.Contains(page[start:i], "</p>") {
			t.Errorf("%s isn't in a line of its own: %.200s", name, page[start:i])
		}
	}
}

// Read-only lists (branch prefixes, authors, types) keep one entry per line
// through the one shared "lines" class.
func TestRulesReadOnlyListsKeepLines(t *testing.T) {
	t.Parallel()

	srv, app, c := stoppedRulesSite(t, "write", mergerule.StopUntilPerson)
	st, _ := app.Settings.Get("acme/app")
	st.AgentBranchPrefixes = []string{"mine/", "bot/"}
	st.AgentAuthors = []string{"my-bot[bot]", "other-bot"}
	if err := app.Settings.Set(st); err != nil {
		t.Fatal(err)
	}
	_, b := get(t, c, srv.URL+"/r/acme/app/rules?open=more")
	for _, want := range []string{`<span class="lines"><strong>mine/\s*bot/</strong></span>`, `<span class="lines"><strong>my-bot\[bot\]\s*other-bot</strong></span>`} {
		if !regexp.MustCompile(want).MatchString(b) {
			t.Errorf("page lacks %q", want)
		}
	}
	css, _ := os.ReadFile("static/app.css")
	if !strings.Contains(string(css), ".lines { white-space: pre-line; }") {
		t.Error("app.css lacks the shared .lines rule")
	}
}

// foldOf is the "More" fold that holds Branch names on page: its opening tag.
func foldOf(t *testing.T, page string) string {
	t.Helper()
	i := strings.Index(page, `id="more-branch-names"`)
	if i < 0 {
		t.Fatalf("no More fold around Branch names:\n%s", page)
	}
	j := strings.Index(page[i:], ">")
	return page[i : i+j]
}

// Branch names and Types sit in a closed "More" fold, open once a value is
// set or a save was refused.
func TestRulesBranchNamesFold(t *testing.T) {
	t.Parallel()

	srv, _, _, _, c := undoSite(t)
	_, page := get(t, c, srv.URL+"/r/acme/app/rules?open=more")
	if tag := foldOf(t, page); strings.Contains(tag, "open") {
		t.Fatalf("nothing set, fold should be closed: %s", tag)
	}
	if !regexp.MustCompile(`<summary>More</summary>\s*<section class="card" id="branch-names"`).MatchString(page) {
		t.Fatalf("Branch names is not inside the More summary:\n%s", branchSection(t, page))
	}
	// A refused save: open, with the error showing.
	code, _, body := branchPost(t, c, srv.URL, url.Values{"action": {"branch_save"}, "branch_name": {"{type}/{slug}"}})
	if code != http.StatusUnprocessableEntity || !strings.Contains(foldOf(t, body), "open") {
		t.Fatalf("error should open the fold: %d %s", code, foldOf(t, body))
	}
	// A value is set: open.
	code, loc, _ := branchPost(t, c, srv.URL, url.Values{"action": {"branch_save"}, "branch_name": {"{issue}-{slug}"}})
	if code != http.StatusSeeOther {
		t.Fatalf("save: %d %s", code, loc)
	}
	_, page = get(t, c, srv.URL+"/r/acme/app/rules?open=more")
	if tag := foldOf(t, page); !strings.Contains(tag, "open") {
		t.Fatalf("a value is set, fold should be open: %s", tag)
	}
}
