package web

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
)

// The Rules page's "Check one pull request" applies the same holds as
// can_merge: while paused, while main is red or outside Full it never says
// "can be merged now" (#1270); outside Full it still says the rules would
// allow it (#1302).
func TestRulesTryAppliesTheHolds(t *testing.T) {
	t.Parallel()

	srv, app, h := mergeSite(t)
	h.mu.Lock()
	h.comments = `[{"body":"Review on abc123: Approve","user":{"login":"rev"}}]`
	h.mu.Unlock()
	c := noFollow()
	if _, body := get(t, c, srv.URL+"/r/acme/app/rules?pr=42"); !strings.Contains(body, "Pull request #42: can be merged now") {
		t.Fatalf("approved, not paused: want allowed:\n%s", body)
	}
	// The brake: tests failing on main hold it too, and say so, naming
	// the failing workflow (#270).
	redMain(app)
	app.forgetMerge("acme/app")
	if _, body := get(t, c, srv.URL+"/r/acme/app/rules?pr=42"); strings.Contains(body, "can be merged now") || !strings.Contains(body, "Pull request #42: can't be merged yet") || !strings.Contains(body, "ci&#34; failed on main") {
		t.Fatalf("main red: the page must say it can't merge, and why:\n%s", body)
	}
	greenMain(app)
	// Watch only holds it, but the rules' own "allowed" stays visible.
	setModeForTest(t, app, "acme/app", settings.ModeWatch)
	app.forgetMerge("acme/app")
	if _, body := get(t, c, srv.URL+"/r/acme/app/rules?pr=42"); strings.Contains(body, "can be merged now") || !strings.Contains(body, "Pull request #42: can't be merged yet") || !strings.Contains(body, "Mergepace is watching: the rules would allow this.") {
		t.Fatalf("watch only: the page must hold it and say the rules would allow it:\n%s", body)
	}
	// Hand out work holds it too: people merge, and the page says the
	// rules would allow it.
	setModeForTest(t, app, "acme/app", settings.ModeHandOut)
	if _, body := get(t, c, srv.URL+"/r/acme/app/rules?pr=42"); strings.Contains(body, "can be merged now") || !strings.Contains(body, "Pull request #42: can't be merged yet") ||
		!strings.Contains(body, "The rules would allow this.") || strings.Contains(body, "Mergepace is watching: the rules") {
		t.Fatalf("hand out work: the page must hold it and say the rules would allow it:\n%s", body)
	}
	// A mode that can't be read adds no words, and still holds it (fail
	// closed).
	app.SettingsReady = func() bool { return false }
	if _, known := app.modeOf("acme/app"); known {
		t.Fatal("the mode is known while the settings can't be read")
	}
	app.forgetMerge("acme/app")
	if _, body := get(t, c, srv.URL+"/r/acme/app/rules?pr=42"); strings.Contains(body, "can be merged now") || !strings.Contains(body, "Pull request #42: can't be merged yet") || strings.Contains(body, "rules would allow") {
		t.Fatalf("mode can't be read: the page must hold it, with no added words:\n%s", body)
	}
	app.SettingsReady = nil
	setModeForTest(t, app, "acme/app", settings.ModeFull)
	if _, err := app.setPause("acme/app", "octo", time.Time{}, mayPause); err != nil {
		t.Fatal(err)
	}
	app.forgetMerge("acme/app")
	_, body := get(t, c, srv.URL+"/r/acme/app/rules?pr=42")
	if strings.Contains(body, "rules would allow") {
		t.Fatalf("paused: the pause's words only:\n%s", body)
	}
	if strings.Contains(body, "can be merged now") || !strings.Contains(body, "Pull request #42: can't be merged yet") || !strings.Contains(body, "paused") {
		t.Fatalf("paused: the page must say it can't merge, and why:\n%s", body)
	}
}

// Most agents at once below the fewest is refused naming the fewest's
// control, which is on Team with the most (#1270, #3135).
func TestSetForYouNamesTheAdvancedSection(t *testing.T) {
	t.Parallel()

	site, app := settingsSite(t)
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.MinAgents = 2 }); err != nil {
		t.Fatal(err)
	}
	resp, body := sendSet(t, noFollow(), site.URL, app, setAgents, "max_agents", "1", false)
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "Lower “Fewest agents at once” on Team › How much agents may do first.") {
		t.Fatalf("below the fewest: %d\n%s", resp.StatusCode, body)
	}
	if !strings.Contains(body, "on Team › How much agents may do") {
		t.Fatalf("the message doesn't say where the fewest is changed:\n%s", body)
	}
}

// The section the "can't be compared" refusal names is on the page, by
// that name.
func TestRulesAdvancedSectionNamed(t *testing.T) {
	t.Parallel()

	srv, _, _ := mergeSite(t)
	_, page := get(t, noFollow(), srv.URL+"/r/acme/app/rules")
	if !strings.Contains(page, "<summary><strong>"+rulesAdvanced+"</strong>") {
		t.Fatalf("no section %q on the page", rulesAdvanced)
	}
}

// foundPaths has a dependency file, a migrations folder and a lockfile for
// each of two ecosystems, so the risky-files line has something to fold.
var foundPaths = []string{"README.md", "Gemfile", "Gemfile.lock", "db/migrate/1_a.rb", "package.json", "package-lock.json", "src/app.ts"}

// found: "Also found in your repository" is folded by kind, with the full
// list and where each entry came from one click away.
func TestRulesRiskyFoundFolded(t *testing.T) {
	t.Parallel()

	site, _, _ := pickerSite(t, &pickerFake{head: "c1", paths: foundPaths})
	_, body := get(t, noFollow(), site+"/r/acme/app/rules")
	for _, w := range []string{"Also found in your repository:", "dependency files (<code>Gemfile</code>, <code>Gemfile.lock</code>)", "database changes (<code>db/migrate/</code>)",
		"<code>db/migrate/**</code> <span class=\"hint\">from <code>Gemfile</code></span>", "Don't treat as risky"} {
		if !strings.Contains(strings.ReplaceAll(body, "&#39;", "'"), w) {
			t.Errorf("missing %q in\n%s", w, found(body))
		}
	}
	if strings.Contains(body, "(at least)") {
		t.Error("said at least for a tree read in full")
	}
}

// found returns the risky files block of a page, for failure messages.
func found(body string) string {
	i := strings.Index(body, `id="found-risky"`)
	if i < 0 {
		return body
	}
	return body[i:min(len(body), i+3000)]
}

// none_found: nothing in the files adds anything.
func TestRulesRiskyNoneFound(t *testing.T) {
	t.Parallel()

	site, _, _ := pickerSite(t, &pickerFake{head: "c1", paths: []string{"README.md", "main.c"}})
	_, body := get(t, noFollow(), site+"/r/acme/app/rules")
	if !strings.Contains(body, "Nothing more found in your repository's files") && !strings.Contains(body, "Nothing more found in your repository&#39;s files") {
		t.Errorf("none_found:\n%s", found(body))
	}
	if strings.Contains(body, "Also found in your repository") {
		t.Error("line shown with nothing found")
	}
}

// "Also found" shows only what found adds to the risky-files list in force:
// under the default list, code under docs folders is already there, so the
// page is as before; under a saved list of the repository's own, it shows
// once, as "code under docs folders", whatever docs folders there are
// (#1858).
func TestRulesRiskyFoundDocsCode(t *testing.T) {
	t.Parallel()

	paths := []string{"README.md", "main.c", "docs/a.md", "site/docs/b.md"}
	site, _, _ := pickerSite(t, &pickerFake{head: "c1", paths: paths})
	_, body := get(t, noFollow(), site+"/r/acme/app/rules")
	if strings.Contains(body, "Also found in your repository") || strings.Contains(body, "code under docs folders") {
		t.Errorf("default list: docs-code entries shown:\n%s", found(body))
	}

	site, app, _ := pickerSite(t, &pickerFake{head: "c1", paths: paths})
	saved := mergerule.Answers{AgentsMerge: mergerule.MergeOnlyDocs, Rest: mergerule.Outcome{Kind: mergerule.ReviewerAgent},
		Risky: mergerule.Outcome{Kind: mergerule.People, People: 1}, RiskyFiles: []string{"**/migrations/**", "**/docs/**/*.PY"}}.Lines()
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.Merge = &saved }); err != nil {
		t.Fatal(err)
	}
	_, body = get(t, noFollow(), site+"/r/acme/app/rules")
	for _, w := range []string{"Also found in your repository:", "code under docs folders (<code>",
		"<li><code>**/docs/**/*.js</code>"} {
		if !strings.Contains(body, w) {
			t.Errorf("saved list: missing %q in\n%s", w, found(body))
		}
	}
	// Added whether or not there is a docs folder, so no "from" (#1904).
	if strings.Contains(body, "<code>**/docs/**/*.js</code> <span") || strings.Contains(body, "from <code>docs</code>") {
		t.Errorf("saved list: docs-code entries say where they came from:\n%s", found(body))
	}
	if strings.Contains(body, "dependency files") {
		t.Errorf("saved list: docs-code entries called dependency files:\n%s", found(body))
	}
	// Each once, and none the saved list already has (ignoring case).
	if n := strings.Count(body, "<li><code>**/docs/**/*.js</code>"); n != 1 {
		t.Errorf("**/docs/**/*.js listed %d times", n)
	}
	if strings.Contains(body, "<code>**/docs/**/*.py</code> <span") {
		t.Errorf("an entry the saved list has is shown:\n%s", found(body))
	}
}

// cut_short: a tree the code host cut short says "at least".
func TestRulesRiskyCutShort(t *testing.T) {
	t.Parallel()

	site, _, _ := pickerSite(t, &pickerFake{head: "c1", paths: foundPaths, truncated: true})
	_, body := get(t, noFollow(), site+"/r/acme/app/rules")
	if !strings.Contains(body, "Also found in your repository (at least):") {
		t.Errorf("cut_short:\n%s", found(body))
	}
}

// cant_read: when the repository can't be read, the last saved entries stay
// in force and the page says from when.
func TestRulesRiskyCantRead(t *testing.T) {
	t.Parallel()

	fake := &pickerFake{head: "c1", paths: foundPaths}
	site, _, now := pickerSite(t, fake)
	get(t, noFollow(), site+"/r/acme/app/rules")
	fake.mu.Lock()
	fake.fail = true
	fake.mu.Unlock()
	*now = now.Add(48 * time.Hour)
	// The page answers at once from what it keeps, and says so; its own
	// request for the rest (#1028) says the repository can't be read.
	if _, first := get(t, noFollow(), site+"/r/acme/app/rules"); !strings.Contains(first, "Updated 2 days ago · updating") || !strings.Contains(first, `hx-get="/r/acme/app/rules?refreshed=1"`) {
		t.Errorf("kept list without its age or its refresh:\n%s", first)
	}
	_, body := get(t, noFollow(), site+"/r/acme/app/rules?refreshed=1")
	if !strings.Contains(body, "Can't read your repository right now: using what was found on 8 Nov 2026.") {
		t.Errorf("cant_read:\n%s", found(body))
	}
	if !strings.Contains(body, "dependency files") {
		t.Errorf("saved entries not shown:\n%s", found(body))
	}
	// With nothing saved the page says the list alone is used.
	down := &pickerFake{head: "c1", paths: foundPaths, fail: true}
	site, _, _ = pickerSite(t, down)
	_, body = get(t, noFollow(), site+"/r/acme/app/rules")
	if !strings.Contains(body, "Can't read your repository right now: only the list above is used.") {
		t.Errorf("cant_read, nothing saved:\n%s", found(body))
	}
}

func sendFound(t *testing.T, site string, action, pattern, version string, confirm bool) (*http.Response, string) {
	t.Helper()
	v := url.Values{"repo": {"acme/app"}, "action": {action}, "pattern": {pattern}, "v": {version}}
	if confirm {
		v.Set("confirm", "1")
	}
	return sendForm(t, noFollow(), site, v)
}

// Turning a found entry off is looser: it shows "Looser:" first, saves only
// on "Use it", and turned_off shows it with a way back that saves at once.
func TestRulesRiskyTurnOffAndOn(t *testing.T) {
	t.Parallel()

	site, app, _ := pickerSite(t, &pickerFake{head: "c1", paths: foundPaths})
	get(t, noFollow(), site+"/r/acme/app/rules")
	was := policyOf(t, app, "acme/app")
	if !strings.Contains(strings.Join(was.RiskyPaths(), " "), "db/migrate/**") {
		t.Fatalf("found entry not in force: %v", was.RiskyPaths())
	}

	resp, body := sendFound(t, site, setFoundOff, "db/migrate/**", foundVersion(nil), false)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "Looser: db/migrate/** is no longer risky.") || !strings.Contains(body, "Use it") {
		t.Fatalf("looser: %d\n%s", resp.StatusCode, body)
	}
	if st, _ := app.Settings.Get("acme/app"); len(st.RiskyFoundOff) != 0 {
		t.Fatalf("saved before Use it: %v", st.RiskyFoundOff)
	}
	if resp, _ := sendFound(t, site, setFoundOff, "db/migrate/**", foundVersion(nil), true); resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/r/acme/app/rules?saved=set#set-for-you" {
		t.Fatalf("Use it: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	st, _ := app.Settings.Get("acme/app")
	if strings.Join(st.RiskyFoundOff, ",") != "db/migrate/**" {
		t.Fatalf("saved %v", st.RiskyFoundOff)
	}
	if now := policyOf(t, app, "acme/app"); strings.Contains(strings.Join(now.RiskyPaths(), " "), "db/migrate/**") {
		t.Errorf("still risky: %v", now.RiskyPaths())
	}
	_, page := get(t, noFollow(), site+"/r/acme/app/rules")
	if !strings.Contains(page, "Turned off:") || !strings.Contains(page, "Treat as risky again") {
		t.Errorf("turned_off:\n%s", found(page))
	}

	// A click made on an old version saves nothing.
	if resp, _ := sendFound(t, site, setFoundOn, "db/migrate/**", foundVersion(nil), false); resp.StatusCode != http.StatusConflict {
		t.Errorf("stale: %d", resp.StatusCode)
	}
	// Back on: stricter, so it saves at once.
	if resp, _ := sendFound(t, site, setFoundOn, "db/migrate/**", foundVersion(st.RiskyFoundOff), false); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("back on: %d", resp.StatusCode)
	}
	if st, _ := app.Settings.Get("acme/app"); len(st.RiskyFoundOff) != 0 {
		t.Errorf("still off: %v", st.RiskyFoundOff)
	}
	// Twice saves once.
	if resp, _ := sendFound(t, site, setFoundOn, "db/migrate/**", foundVersion(nil), false); !strings.Contains(resp.Header.Get("Location"), "unchanged=1") {
		t.Errorf("second click: %s", resp.Header.Get("Location"))
	}
}

// Only an entry that is found can be turned off: anything else saves nothing.
func TestRulesRiskyTurnOffOnlyFound(t *testing.T) {
	t.Parallel()

	site, app, _ := pickerSite(t, &pickerFake{head: "c1", paths: foundPaths})
	get(t, noFollow(), site+"/r/acme/app/rules")
	for _, p := range []string{".github/**", "a b", "", "*"} {
		if resp, _ := sendFound(t, site, setFoundOff, p, foundVersion(nil), true); resp.StatusCode != http.StatusUnprocessableEntity {
			t.Errorf("%q: %d", p, resp.StatusCode)
		}
	}
	if st, _ := app.Settings.Get("acme/app"); len(st.RiskyFoundOff) != 0 {
		t.Errorf("saved %v", st.RiskyFoundOff)
	}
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

// Customize shows what was turned off beside the ticked "Risky files" box.
func TestCustomizeShowsFoundOff(t *testing.T) {
	t.Parallel()

	site, _, _ := pickerSite(t, &pickerFake{head: "c1", paths: foundPaths})
	get(t, noFollow(), site+"/r/acme/app/rules")
	if resp, _ := sendFound(t, site, setFoundOff, "db/migrate/**", foundVersion(nil), true); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("turn off: %d", resp.StatusCode)
	}
	_, body := get(t, noFollow(), site+"/r/acme/app/rules/customize")
	if !strings.Contains(body, "without the found files you turned off: <code>db/migrate/**</code>") {
		t.Errorf("customize:\n%s", body)
	}
}

// #1465: "Set for you" shows "Reviewers at once", so the value saved by
// the Overview's "Raise the limit", which comes back to it, shows there.
func TestSetForYouShowsReviewersAtOnce(t *testing.T) {
	t.Parallel()

	site, app := settingsSite(t)
	c := noFollow()
	code, body := get(t, c, site.URL+"/r/acme/app/rules")
	if code != http.StatusOK || !strings.Contains(body, " · 2 reviewers · ") ||
		!strings.Contains(body, `href="/r/acme/app/agents?open=atonce"`) {
		t.Fatalf("rules page (%d) doesn't show the default reviewers at once:\n%s", code, body)
	}
	cfg, rev, ok := app.usageNow(context.Background(), "acme/app")
	if !ok {
		t.Fatal("settings not known")
	}
	// There is no stepper on Rules any more (#3135); the admin note
	// doesn't show an API path.
	if strings.Contains(body, `name="review_parallel"`) {
		t.Error("the Rules page still has a Reviewers at once stepper")
	}
	if strings.Contains(body, "resume-all") {
		t.Error("the rules page shows an API path")
	}
	v := url.Values{"repo": {"acme/app"}, "action": {setReviewers}, "review_parallel": {"4"}, "v": {limitVersion(setReviewers, cfg, rev)}, "confirm": {"1"}}
	resp, _ := sendForm(t, c, site.URL, v)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("Use it: %d", resp.StatusCode)
	}
	code, body = get(t, c, site.URL+resp.Header.Get("Location"))
	if code != http.StatusOK || !strings.Contains(body, "Saved.") || !strings.Contains(body, " · 4 reviewers · ") {
		t.Fatalf("after saving (%d), the page doesn't show the new value", code)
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

// News under More settings (a saved line) opens it.
func TestRulesPageOpensMoreSettingsOnNews(t *testing.T) {
	t.Parallel()

	srv, _, _ := mergeSite(t)
	_, b := get(t, noFollow(), srv.URL+"/r/acme/app/rules?saved=settings")
	if _, _, open := moreSettings(t, b); !strings.Contains(open, " open") {
		t.Errorf("saved=settings does not open More settings: %s", open)
	}
}

// Every link the Overview makes into the Rules tab lands on an element that
// exists, with the fold it sits in drawn open (#3034). The server can't see
// #anchors, so each link also names the part in ?open=.
func TestOverviewRulesLinksLandOpen(t *testing.T) {
	t.Parallel()

	src, err := os.ReadFile("sincelast.go")
	if err != nil {
		t.Fatal(err)
	}
	links := regexp.MustCompile(`/rules(\?open=([a-z]+))?#([a-z-]+)`).FindAllStringSubmatch(string(src), -1)
	if len(links) == 0 {
		t.Fatal("the Overview links to no part of Rules")
	}
	srv, _, _, c := signedInMergeSite(t)
	for _, l := range links {
		anchor, jump := l[3], l[2]
		if anchor == "merge-stop" {
			continue // a card that shows only while merging is stopped, never folded
		}
		if jump == "" {
			t.Errorf("#%s link names no ?open= part: its fold would stay closed", anchor)
			continue
		}
		_, page := get(t, c, srv.URL+"/r/acme/app/rules?open="+jump)
		if anchor == "recent-changes" {
			continue // drawn only when the server keeps history: TestRulesRecentLinkFromToday
		}
		if !strings.Contains(page, `id="`+anchor+`"`) {
			t.Errorf("Rules has no element #%s", anchor)
		}
		if !strings.Contains(moreOpenTag(page), "open") {
			t.Errorf("?open=%s leaves More settings closed", jump)
		}
	}
}

// Today's "And N more on Rules › Recent changes" lands on Recent changes
// (#3783): the link names the part, and Rules draws it with that part open.
func TestRulesRecentLinkFromToday(t *testing.T) {
	t.Parallel()
	if !rulesJumps["recent"] {
		t.Fatal(`rulesJumps has no "recent"`)
	}
	src, err := os.ReadFile("sincelast.go")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(src), `/rules?open=recent#recent-changes"`) {
		t.Error("Today's \"more\" link doesn't land on Recent changes")
	}
	rl := &recentLevels{list: []store.RecentChange{{Setting: levels.Label, By: store.ServerWho, At: time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC), After: "ready"}}}
	url, _ := recentSite(t, func(fl *fakeLevels) LevelsStore { rl.fakeLevels = fl; return rl })
	_, page := get(t, noFollow(), url+"/r/acme/app/rules?open=recent")
	if !strings.Contains(page, `id="recent-changes"`) {
		t.Error("Rules has no Recent changes")
	}
	if !strings.Contains(moreOpenTag(page), "open") {
		t.Error("?open=recent leaves More settings closed")
	}
}

func moreOpenTag(page string) string {
	i := strings.Index(page, `<details class="limit-group more-settings" id="more-settings"`)
	if i < 0 {
		return ""
	}
	return page[i : i+strings.Index(page[i:], ">")]
}
