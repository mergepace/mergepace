package web

import (
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/store"
)

// foundPaths has a dependency file, a migrations folder and a lockfile for
// each of two ecosystems, so the risky-files line has something to fold.
var foundPaths = []string{"README.md", "Gemfile", "Gemfile.lock", "db/migrate/1_a.rb", "package.json", "package-lock.json", "src/app.ts"}

// found returns the risky files block of a page, for failure messages.
func found(body string) string {
	i := strings.Index(body, `id="found-risky"`)
	if i < 0 {
		return body
	}
	return body[i:min(len(body), i+3000)]
}

func sendFound(t *testing.T, site string, action, pattern, version string, confirm bool) (*http.Response, string) {
	t.Helper()
	v := url.Values{"repo": {"acme/app"}, "action": {action}, "pattern": {pattern}, "v": {version}}
	if confirm {
		v.Set("confirm", "1")
	}
	return sendForm(t, noFollow(), site, v)
}

// A found entry with no source shows no "from" hint; one with a source
// shows it (#1904).
func TestRulesFoundEntryFrom(t *testing.T) {
	t.Parallel()

	_, app, _ := pickerSite(t, &pickerFake{})
	v := foundView{Repo: "acme/app", Entries: []foundEntry{{"db/migrate/**", "Gemfile"}, {"**/docs/**/*.go", ""}},
		Kinds: []foundKind{{Name: "database changes"}, {Name: "code under docs folders"}}}
	var b strings.Builder
	if err := app.pageTemplates("rules").ExecuteTemplate(&b, "found-risky", &v); err != nil {
		t.Fatal(err)
	}
	got := b.String()
	if !strings.Contains(got, `<code>db/migrate/**</code> <span class="hint">from <code>Gemfile</code></span>`) {
		t.Errorf("entry with a source lost its hint:\n%s", got)
	}
	if strings.Count(got, "from <code>") != 1 || strings.Contains(got, "from <code></code>") {
		t.Errorf("entry with no source shows a hint:\n%s", got)
	}
}

// The risky files block draws read_only (no control, and why) and locked
// (no control, and why).
func TestRulesRiskyReadOnlyAndLocked(t *testing.T) {
	t.Parallel()

	_, app, _ := pickerSite(t, &pickerFake{})
	draw := func(v foundView) string {
		t.Helper()
		var b strings.Builder
		if err := app.pageTemplates("rules").ExecuteTemplate(&b, "found-risky", &v); err != nil {
			t.Fatal(err)
		}
		return strings.ReplaceAll(b.String(), "&#39;", "'")
	}
	base := foundView{Repo: "acme/app", Entries: []foundEntry{{"db/migrate/**", "Gemfile"}}, Kinds: []foundKind{{Name: "database changes", Examples: []string{"db/migrate/"}}}}
	if got := draw(base); strings.Contains(got, "Don't treat as risky") || !strings.Contains(got, "Only the repository's admins can turn one off.") {
		t.Errorf("read_only:\n%s", got)
	}
	admin := base
	admin.CanEdit = true
	if got := draw(admin); !strings.Contains(got, `value="found_off"`) || strings.Contains(got, "Only the repository's admins") {
		t.Errorf("admin:\n%s", got)
	}
	locked := admin
	locked.Locked = true
	if got := draw(locked); strings.Contains(got, `value="found_off"`) || !strings.Contains(got, "A level above this repository sets which found files are risky") {
		t.Errorf("locked:\n%s", got)
	}
}

// moreSettings splits the Rules page into what shows with "More settings"
// closed and what sits under it, by counting <details> depth.
func moreSettings(t *testing.T, page string) (outside, inside, openTag string) {
	t.Helper()
	i := strings.Index(page, `<details class="limit-group more-settings" id="more-settings"`)
	if i < 0 {
		t.Fatalf("no More settings:\n%s", page)
	}
	j := strings.Index(page[i:], ">") + i + 1
	depth, k := 1, j
	for depth > 0 {
		o, c := strings.Index(page[k:], "<details"), strings.Index(page[k:], "</details>")
		if c < 0 {
			t.Fatal("More settings is not closed")
		}
		if o >= 0 && o < c {
			depth++
			k += o + len("<details")
		} else {
			depth--
			k += c + len("</details>")
		}
	}
	return page[:i] + page[k:], page[j:k], page[i:j]
}

var (
	scriptOrStyle = regexp.MustCompile(`(?s)<(script|style)[^>]*>.*?</(script|style)>`)
	anyTag        = regexp.MustCompile(`(?s)<[^>]*>`)
)

// The closed Rules page is the mode, the merge question, "Set for you" (the
// limits, always open, #3037), the "Always on" line and the open pull
// requests; every other setting sits under one "More settings", closed by
// default and reachable by anchor (#2763).
func TestRulesPageFoldsMoreSettings(t *testing.T) {
	t.Parallel()

	srv, _, _ := mergeSite(t)
	// A plain load leaves More's contents out: they come when it is opened
	// (#6056), so the first load is light.
	_, closed, open := moreSettings(t, getPlainPage(t, srv.URL))
	if strings.Contains(open, " open") {
		t.Fatalf("More settings starts open: %s", open)
	}
	if strings.Contains(closed, `id="handout"`) || strings.Contains(closed, `value="save_all"`) {
		t.Error("a plain load carries More's contents")
	}
	page := getPage(t, srv.URL) // More drawn in the page (?open=more)
	outside, inside, _ := moreSettings(t, page)
	for _, want := range []string{"What Mergepace does", "When can agents' pull requests merge?", "Always:", "When tests pass:", "What this means for your open pull requests"} {
		if !strings.Contains(outside, want) {
			t.Errorf("closed page lacks %q", want)
		}
	}
	// Each folded part is under More settings and nowhere else, and has
	// its anchor for the script that opens More settings.
	// "Merge safety" (id "advanced") is the one part of the old fold that
	// moved out: it shows on the closed page (#3352).
	if !strings.Contains(outside, `id="advanced"`) || strings.Contains(inside, `id="advanced"`) {
		t.Error("#advanced (Merge safety) is not only outside More settings")
	}
	for _, id := range []string{"customize", "handout", "stop-using"} {
		a := `id="` + id + `"`
		if !strings.Contains(inside, a) || strings.Contains(outside, a) {
			t.Errorf("#%s is not only under More settings", id)
		}
	}
	for _, gone := range []string{"Customize your rules", "Stop using Mergepace", "Advanced:"} {
		if strings.Contains(anyTag.ReplaceAllString(outside, " "), gone) {
			t.Errorf("%q shows on the closed page", gone)
		}
	}
	// One save model: no Save button outside; the one Save is under More settings.
	if strings.Contains(outside, `value="save_all"`) {
		t.Error("a Save button sits outside More settings")
	}
	if !strings.Contains(inside, `value="save_all" class="secondary">Save</button>`) || !strings.Contains(inside, ">Discard</a>") {
		t.Error("Save and Discard are not under More settings")
	}
	// The page holds no inline script for anchors (its Content-Security-
	// Policy blocks it); app.js opens the folds (#3219).
	if strings.Contains(page, "location.hash") {
		t.Error("the page has an inline script for anchors; app.js opens folds")
	}
	// Under ~1000 words: the 700 of before, "Merge safety" (#3352) and
	// "Undo the merge by itself" with the hint its issue asks for (#5306),
	// and the "Trusted CI statuses" fold in Merge safety (#5888).
	text := anyTag.ReplaceAllString(scriptOrStyle.ReplaceAllString(outside, " "), " ")
	// Plus the top of Rules (#195): the one choice, the gates, what agents
	// should know and when work gets stuck, with Customize's way-in list.
	if n := len(strings.Fields(text)); n >= 1450 {
		t.Errorf("closed page has %d words, want under 1450", n)
	}
}

// Today's "And N more under What changed here" lands on that panel (#3783),
// which lists them.
func TestChangesLinkFromToday(t *testing.T) {
	t.Parallel()
	v := &sinceLastView{Repo: "acme/app", More: 2}
	rows := v.Rows()
	if at := rows[len(rows)-1].Href; at != changesAt("acme/app") {
		t.Errorf("more leads to %q", at)
	}
	rl := &recentLevels{list: []store.RecentChange{{Setting: levels.Label, By: store.ServerWho, At: time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC), After: "ready"}}}
	url, _ := recentSite(t, func(fl *fakeLevels) LevelsStore { rl.fakeLevels = fl; return rl })
	_, page := get(t, noFollow(), url+changesAt("acme/app"))
	if !strings.Contains(panelOf(page), "Task label: not set") {
		t.Errorf("the panel doesn't list the change:\n%s", panelOf(page))
	}
}

func moreOpenTag(page string) string {
	i := strings.Index(page, `<details class="limit-group more-settings" id="more-settings"`)
	if i < 0 {
		return ""
	}
	return page[i : i+strings.Index(page[i:], ">")]
}
