package web

import (
	"context"
	"html"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
)

// The page's form fields, read as a browser sends them: hidden, text and
// number inputs, ticked checkboxes and each select's chosen option.
var (
	formInput  = regexp.MustCompile(`<input type="(hidden|text|number|checkbox)"[^>]*>`)
	formAttr   = regexp.MustCompile(`\s(name|value)="([^"]*)"`)
	formSelect = regexp.MustCompile(`(?s)<select name="([^"]+)"[^>]*>(.*?)</select>`)
	formChosen = regexp.MustCompile(`<option value="([^"]*)" selected>`)
)

// customizeFields are the fields the Customize form on page sends.
func customizeFields(t *testing.T, page string) url.Values {
	t.Helper()
	i := strings.Index(page, `id="customize-form"`)
	if i < 0 {
		t.Fatalf("no Customize form:\n%s", page)
	}
	form := page[i:]
	form = form[:strings.Index(form, "</form>")]
	v := url.Values{}
	for _, in := range formInput.FindAllStringSubmatch(form, -1) {
		if in[1] == "checkbox" && !strings.Contains(in[0], " checked") {
			continue
		}
		var name, value string
		for _, a := range formAttr.FindAllStringSubmatch(in[0], -1) {
			if a[1] == "name" {
				name = html.UnescapeString(a[2])
			} else {
				value = html.UnescapeString(a[2])
			}
		}
		if name != "" {
			v.Add(name, value)
		}
	}
	for _, s := range formSelect.FindAllStringSubmatch(form, -1) {
		if m := formChosen.FindStringSubmatch(s[2]); m != nil {
			v.Set(s[1], html.UnescapeString(m[1]))
		}
	}
	return v
}

// postCustomize posts v to the Customize page with action.
func postCustomize(t *testing.T, c *http.Client, site string, v url.Values, action string) (*http.Response, string) {
	t.Helper()
	if action == "save" && !v.Has("own_save") {
		// Most tests are about the save itself: the person has pressed
		// Save again where the page said the rules become the repository's
		// own (#5897). postCustomizeRaw sends exactly v.
		v = maps.Clone(v)
		v.Set("own_save", "1")
	}
	return postCustomizeRaw(t, c, site, v, action)
}

// postCustomizeRaw is postCustomize with v sent as it is.
func postCustomizeRaw(t *testing.T, c *http.Client, site string, v url.Values, action string) (*http.Response, string) {
	t.Helper()
	w := url.Values{}
	for k, vals := range v {
		w[k] = slices.Clone(vals)
	}
	w.Set("action", action)
	req, _ := http.NewRequest(http.MethodPost, site+"/r/acme/app/rules/customize", strings.NewReader(w.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", site)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

// customizePage is GET /r/acme/app/rules/customize.
func customizePage(t *testing.T, c *http.Client, site string) string {
	t.Helper()
	code, b := get(t, c, site+"/r/acme/app/rules/customize")
	if code != http.StatusOK {
		t.Fatalf("customize: %d\n%s", code, b)
	}
	return b
}

// saveLines saves p as acme/app's rules, as if saved before.
func saveLines(t *testing.T, app *Server, p mergerule.Policy) {
	t.Helper()
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.Merge = &p }); err != nil {
		t.Fatal(err)
	}
}

// The saved state: every line as a sentence in saved order, the tests line
// "Always first", the security-alert line drawn like any other, "Everything
// else", Add a rule, Move up / Move down and Remove with labels, and the
// Save/Discard bar with nothing pending. The Rules page links here.
func TestCustomizeSaved(t *testing.T) {
	t.Parallel()

	srv, _, _ := mergeSite(t)
	c := noFollow()
	if !strings.Contains(getPage(t, srv.URL), `<a href="/r/acme/app/rules/customize">Customize your rules</a>`) {
		t.Error("the Rules page doesn't link to Customize")
	}
	b := customizePage(t, c, srv.URL)
	for _, want := range []string{
		`<h1>Customize your rules</h1>`, "‹ Back to Rules", "Your rules, in order", "The first rule that fits a pull request decides.",
		`<span class="hint">Always first</span> <span>When <strong>tests fail or haven't run</strong></span> <span>→</span> <span><strong>nothing merges</strong></span>`,
		"risky files (", "patterns) ▾",
		`<option value="some" selected>a security alert is open</option>`,
		`<option value="people" selected>people approve</option>`, `name="r2_then_people" value="1"`,
		`<span class="hint">Everything else</span>`, `<option value="reviewer" selected>reviewer agents approve</option>`, `name="default_then_reviewer" value="1"`,
		"Add a rule:", "&#43; by files or folders", "&#43; by size", "&#43; by label", "&#43; by who opened it",
		`aria-label="Move up: rule 2" disabled`, `aria-label="Move up: rule 3"`, `aria-label="Remove rule 2"`,
		"Before you save", "Nothing gets looser.", "No changes", ">Discard</a>", `value="save" class="primary">Save</button>`,
	} {
		if !strings.Contains(b, want) {
			t.Errorf("missing %q", want)
		}
	}
	if strings.Contains(b, `aria-label="Remove rule 1"`) || strings.Contains(b, `data-line="1"`) {
		t.Error("the tests line can be removed or dragged")
	}
	if strings.Contains(b, "wasn't your first rule") {
		t.Error("tests line shown as moved, but it is first")
	}
	// Saving the page as it is changes nothing.
	resp, _ := postCustomize(t, c, srv.URL, customizeFields(t, b), "save")
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/r/acme/app/rules/customize?saved=1&unchanged=1" {
		t.Fatalf("save as is: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
}

// moved_tests_line: saved rules whose first line isn't the tests line show
// it moved to the top as a pending change; Save moves it (stricter: saved
// at once).
func TestCustomizeMovedTestsLine(t *testing.T) {
	t.Parallel()

	srv, app, _ := mergeSite(t)
	c := noFollow()
	p := mergerule.Default()
	p.Rules = append(slices.Clone(p.Rules[1:]), p.Rules[0]) // tests line last
	p.Preset = ""
	saveLines(t, app, p)
	b := customizePage(t, c, srv.URL)
	for _, want := range []string{"wasn&#39;t your first rule. It goes to the top when you save",
		"Moved: &#34;Tests not passing&#34; goes to the top, so failing tests block every pull request.", "1 change"} {
		if !strings.Contains(b, want) {
			t.Errorf("missing %q\n%s", want, b)
		}
	}
	resp, _ := postCustomize(t, c, srv.URL, customizeFields(t, b), "save")
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/r/acme/app/rules/customize?saved=1" {
		t.Fatalf("save: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	if got := savedMerge(app); got == nil || !mergerule.TestsLineFirst(*got) || len(got.Rules) != len(p.Rules) {
		t.Fatalf("saved %+v", got)
	}
	if !strings.Contains(customizePage(t, c, srv.URL+""), "No changes") {
		t.Error("still pending after the save")
	}
}

// alerts_line: the security-alert line is drawn like any other: its
// condition can be changed, removed, and the line moved.
func TestCustomizeAlertsLine(t *testing.T) {
	t.Parallel()

	srv, app, _ := mergeSite(t)
	c := noFollow()
	b := customizePage(t, c, srv.URL)
	v := customizeFields(t, b)
	n := ""
	for i := 1; i <= 10; i++ {
		if v.Get("r"+fmtInt(i)+"_alerts") == mergerule.HasAlerts {
			n = fmtInt(i)
			break
		}
	}
	if n == "" {
		t.Fatalf("no security-alert line: %v", v)
	}
	for _, want := range []string{`aria-label="Move up: rule ` + n + `"`, `aria-label="Remove rule ` + n + `"`, `value="drop:` + n + `:alerts"`} {
		if !strings.Contains(b, want) {
			t.Errorf("alerts line: missing %q", want)
		}
	}
	// Removing it is looser: asked first, nothing saved; "Use it" saves.
	_, b = postCustomize(t, c, srv.URL, v, "remove:"+n)
	if !strings.Contains(b, "Looser: line "+n+" &#34;Security alert open&#34;") {
		t.Fatalf("removed alerts line not looser:\n%s", b)
	}
	v = customizeFields(t, b)
	resp, b := postCustomize(t, c, srv.URL, v, "save")
	if resp.StatusCode != http.StatusConflict || !strings.Contains(b, "Nothing is saved yet.") || !strings.Contains(b, "Looser:") || !strings.Contains(b, `value="save">Use it</button>`) {
		t.Fatalf("looser save: %d\n%s", resp.StatusCode, b)
	}
	if savedMerge(app) != nil {
		t.Fatal("saved looser rules without Use it")
	}
	// "Use it" with other lines saves nothing either.
	w := customizeFields(t, b)
	w.Set("confirm", "Looser: something else")
	if resp, _ := postCustomize(t, c, srv.URL, w, "save"); resp.StatusCode != http.StatusConflict || savedMerge(app) != nil {
		t.Fatalf("made-up confirm: %d", resp.StatusCode)
	}
	resp, _ = postCustomize(t, c, srv.URL, customizeFields(t, b), "save")
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("Use it: %d", resp.StatusCode)
	}
	if got := savedMerge(app); got == nil || len(got.Rules) != len(mergerule.Default().Rules)-1 {
		t.Fatalf("saved %+v", got)
	}
}

// Adding a rule by label: an empty label can't be saved; picked, a line
// asking a person is stricter than the reviewer agent it replaces, so it
// saves at once (people at least as many as reviewer agents, #283).
func TestCustomizeAddLabelLine(t *testing.T) {
	t.Parallel()

	srv, app, _ := mergeSite(t)
	c := noFollow()
	_, b := postCustomize(t, c, srv.URL, customizeFields(t, customizePage(t, c, srv.URL)), "add:labels")
	v := customizeFields(t, b)
	n := v.Get("n")
	if !strings.Contains(b, `name="r`+n+`_has" value="labels"`) || !strings.Contains(b, "Type a label") {
		t.Fatalf("no label line added:\n%s", b)
	}
	resp, b := postCustomize(t, c, srv.URL, v, "save")
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(b, "Line "+n+": pick at least one label, or remove that part of the line.") {
		t.Fatalf("empty label: %d", resp.StatusCode)
	}
	v.Set("r"+n+"_labels_typed", "hotfix")
	_, b = postCustomize(t, c, srv.URL, v, "preview")
	if !strings.Contains(b, "Added: line "+n+" (has the label hotfix: 1 person approves).") || !strings.Contains(b, "Nothing gets looser.") {
		t.Fatalf("preview:\n%s", b)
	}
	resp, _ = postCustomize(t, c, srv.URL, customizeFields(t, b), "save")
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("save: %d", resp.StatusCode)
	}
	got := savedMerge(app)
	if got == nil || !slices.Equal(got.Rules[len(got.Rules)-1].When.Labels, []string{"hotfix"}) {
		t.Fatalf("saved %+v", got)
	}
	// Changing it to fewer people than reviewer agents is looser.
	saveLines(t, app, mergerule.Policy{Rules: []mergerule.Rule{
		{Name: "Tests not passing", When: mergerule.Cond{CI: mergerule.NotPassing}, Then: mergerule.Outcome{Kind: mergerule.Never}},
		{Name: "Big", When: mergerule.Cond{Labels: []string{"big"}}, Then: mergerule.Outcome{Kind: mergerule.ReviewerAgent, Reviewers: 2}}},
		Default: mergerule.Outcome{Kind: mergerule.Never}})
	v = customizeFields(t, customizePage(t, c, srv.URL))
	v.Set("r2_then", "people:1")
	_, b = postCustomize(t, c, srv.URL, v, "preview")
	if !strings.Contains(b, "<p>Looser: &#34;Big&#34; was 2 reviewer agents, now 1 person.</p>") {
		t.Fatalf("2 reviewer agents → 1 person not looser:\n%s", b)
	}
}

// Move up / Move down (and a drag, posted as move:<from>:<to>) reorder the
// lines; "Moved:" names the line moved. The tests line stays first.
func TestCustomizeMove(t *testing.T) {
	t.Parallel()

	srv, _, _ := mergeSite(t)
	c := noFollow()
	v := customizeFields(t, customizePage(t, c, srv.URL))
	name2, name3 := v.Get("r2_name"), v.Get("r3_name")
	_, b := postCustomize(t, c, srv.URL, v, "down:2")
	w := customizeFields(t, b)
	if w.Get("r2_name") != name3 || w.Get("r3_name") != name2 || w.Get("r3_dragged") != "1" {
		t.Fatalf("down:2: %v", w)
	}
	if !strings.Contains(b, "Moved: &#34;"+name2+"&#34; is now line 3 (was line 2).") {
		t.Fatalf("moved line not named:\n%s", b)
	}
	// A drag back puts it where it was: nothing pending.
	_, b = postCustomize(t, c, srv.URL, w, "move:3:2")
	if w := customizeFields(t, b); w.Get("r2_name") != name2 || !strings.Contains(b, "No changes") {
		t.Fatalf("move back: %v", w)
	}
	// Nothing goes above the tests line.
	_, b = postCustomize(t, c, srv.URL, v, "move:2:1")
	if w := customizeFields(t, b); w.Get("r1_ci") != mergerule.NotPassing || w.Get("r2_name") != name2 {
		t.Fatalf("moved above the tests line: %v", w)
	}
}

// A Save from a page shown before the rules changed saves nothing and shows
// the rules as they are now.
func TestCustomizeStale(t *testing.T) {
	t.Parallel()

	srv, app, _ := mergeSite(t)
	c := noFollow()
	v := customizeFields(t, customizePage(t, c, srv.URL))
	saveLines(t, app, mergerule.Default())
	p, _ := mergerule.Preset("people_approve")
	saveLines(t, app, p)
	v.Set("default_then", "people:2")
	resp, b := postCustomize(t, c, srv.URL, v, "save")
	if resp.StatusCode != http.StatusConflict || !strings.Contains(b, "Nothing was saved: these rules changed since you opened the page.") {
		t.Fatalf("stale: %d", resp.StatusCode)
	}
	if got := savedMerge(app); got == nil || got.Default != p.Default {
		t.Fatalf("stale save saved %+v", got)
	}
}

// Read-only: people without admin access see the sentences without
// controls, and a post is refused; without saved settings the rules come
// from .mergepace.yml.
func TestCustomizeReadOnly(t *testing.T) {
	t.Parallel()

	site, _ := connectorApp(t, "write")
	browser, _ := signIn(t, site, "good")
	_, b := get(t, browser, site.URL+"/r/acme/app/rules/customize")
	if !strings.Contains(b, "Only the repository&#39;s admins can change these rules.") || strings.Contains(b, "Add a rule:") ||
		strings.Contains(b, `value="save"`) || strings.Contains(b, "<select") || !strings.Contains(b, "<strong>nothing merges</strong>") {
		t.Fatalf("read-only page:\n%s", b)
	}
	resp, _ := postRules(t, browser, site.URL, "/r/acme/app/rules/customize", url.Values{"action": {"save"}, "n": {"0"}, "default_then": {"agent_merges"}})
	if resp != http.StatusForbidden {
		t.Fatalf("read-only post: %d", resp)
	}

	srv, app, _ := mergeSite(t)
	app.Settings = nil
	_, b = get(t, noFollow(), srv.URL+"/r/acme/app/rules/customize")
	if !strings.Contains(b, "These rules come from .mergepace.yml") || strings.Contains(b, `value="save"`) {
		t.Fatalf("from .mergepace.yml:\n%s", b)
	}
	if code, _ := postRules(t, noFollow(), srv.URL, "/r/acme/app/rules/customize", url.Values{"action": {"save"}}); code != http.StatusNotFound {
		t.Fatalf("post without settings: %d", code)
	}
}

// Each line counts the open pull requests it decides, from the facts
// already held; a pull request whose facts can't be read now is never
// counted (as fine or otherwise), and the page says how many.
func TestCustomizeLineCounts(t *testing.T) {
	t.Parallel()

	srv, app, _ := mergeSite(t)
	src := &pullSource{pulls: []github.PullRequest{openPull(42, "abc123", 1), openPull(43, "def456", 2)}}
	store, _ := lease.Open("")
	app.Router = &route.Router{Src: src, Leases: store, Config: app.Config, ConfigFor: byName(app.Settings), Now: time.Now}
	saveLines(t, app, mergerule.Policy{Rules: []mergerule.Rule{
		{Name: "Tests not passing", When: mergerule.Cond{CI: mergerule.NotPassing}, Then: mergerule.Outcome{Kind: mergerule.Never}},
		{Name: "Docs", When: mergerule.Cond{OnlyIn: []string{"docs/**"}}, Then: mergerule.Outcome{Kind: mergerule.AgentMerges}}},
		Default: mergerule.Outcome{Kind: mergerule.ReviewerAgent}})
	// #42's facts are held: only docs, tests pass. #43's can't be read.
	keepFacts(app, 42, "abc123", mergerule.Facts{Files: []string{"docs/a.md"}, Lines: 1, CI: mergerule.Passing}, time.Now())
	b := customizePage(t, noFollow(), srv.URL)
	line := func(n string) string {
		i := strings.Index(b, `id="line-`+n+`"`)
		if i < 0 {
			t.Fatalf("no line %s:\n%s", n, b)
		}
		return b[i : i+strings.Index(b[i:], "</li>")]
	}
	if !strings.Contains(line("2"), "1 open pull request</span>") {
		t.Errorf("the Docs line doesn't count #42:\n%s", line("2"))
	}
	if strings.Contains(line("1"), "open pull request") {
		t.Errorf("the tests line counts a pull request whose tests pass:\n%s", line("1"))
	}
	if !strings.Contains(b, "Counts are of your open pull requests. 1 can't be checked right now and aren't counted.") {
		t.Errorf("unread #43 not said:\n%s", b)
	}
}

// With nobody but the person who opens pull requests able to approve, a
// line that needs a person shows the one-person warning; once someone else
// can approve, or no line needs a person, it doesn't.
func TestCustomizeNoApprovers(t *testing.T) {
	t.Parallel()

	srv, app, _ := mergeSite(t)
	approvers := []string{"octo"}
	app.approversFn = func(context.Context, string, string) ([]string, error) { return approvers, nil }
	saveLines(t, app, mergerule.Policy{Rules: []mergerule.Rule{
		{Name: "Tests not passing", When: mergerule.Cond{CI: mergerule.NotPassing}, Then: mergerule.Outcome{Kind: mergerule.Never}},
		{Name: "Big", When: mergerule.Cond{Labels: []string{"big"}}, Then: mergerule.Outcome{Kind: mergerule.People, People: 1}}},
		Default: mergerule.Outcome{Kind: mergerule.ReviewerAgent}})
	const warn = "Only you can approve pull requests here, and agents open theirs under your account, so you can't approve those."
	if b := customizePage(t, noFollow(), srv.URL); !strings.Contains(b, htmlText(warn)) {
		t.Fatalf("no one-person warning:\n%s", b)
	}
	// No line needs a person any more (not saved yet): no warning.
	v := customizeFields(t, customizePage(t, noFollow(), srv.URL))
	v.Set("r2_then", "reviewer:1")
	if _, b := postCustomize(t, noFollow(), srv.URL, v, "preview"); strings.Contains(b, warn) {
		t.Errorf("warning with no line needing a person:\n%s", b)
	}
	// "Everything else" needing a person warns too.
	v.Set("default_then", "people:1")
	if _, b := postCustomize(t, noFollow(), srv.URL, v, "preview"); !strings.Contains(b, htmlText(warn)) {
		t.Errorf("no warning for Everything else needing a person:\n%s", b)
	}
	approvers = []string{"octo", "lead"}
	app.approvers = nil // read again (made again on use)
	if b := customizePage(t, noFollow(), srv.URL); strings.Contains(b, warn) {
		t.Errorf("warning though lead can approve:\n%s", b)
	}
}

// The files picker offers "Risky files" as one box: ticking it puts the
// marker @risky on the line (the default list, followed as it grows, never
// a copy: #2919), unticking takes it off; the button then names the list
// by its pattern count.
func TestCustomizeRiskyFilesBox(t *testing.T) {
	t.Parallel()

	srv, app, _ := mergeSite(t)
	c := noFollow()
	_, b := postCustomize(t, c, srv.URL, customizeFields(t, customizePage(t, c, srv.URL)), "add:touches")
	v := customizeFields(t, b)
	n := v.Get("n")
	count := strconv.Itoa(len(mergerule.Sensitive))
	box := `name="r` + n + `_touches_risky" value="1"> Risky files (` + count + ` patterns)`
	if !strings.Contains(b, box) || !strings.Contains(b, `aria-controls="pick-`+n+`-touches" aria-expanded="true"`) {
		t.Fatalf("new files line: no open picker with the risky box:\n%s", b)
	}
	v.Set("r"+n+"_touches_risky", "1")
	_, b = postCustomize(t, c, srv.URL, v, "preview")
	if !strings.Contains(b, "risky files ("+count+" patterns) ▾") || !strings.Contains(b, `_touches_risky" value="1" checked`) {
		t.Fatalf("risky box ticked:\n%s", b)
	}
	resp, _ := postCustomize(t, c, srv.URL, customizeFields(t, b), "save")
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("save: %d", resp.StatusCode)
	}
	got := savedMerge(app)
	if got == nil || !slices.Equal(got.Rules[len(got.Rules)-1].When.Touches, []string{mergerule.RiskyMarker}) {
		t.Fatalf("saved %+v", got)
	}
	// A pattern added to the default list later is on the saved line.
	later := append(slices.Clone(mergerule.Sensitive), "**/newly-risky/**")
	if l := got.WithRiskyFiles(later).Rules[len(got.Rules)-1]; !slices.Contains(l.When.Touches, "**/newly-risky/**") {
		t.Errorf("the saved line doesn't follow the list: %v", l.When.Touches)
	}
	// Saving the page again as it is changes nothing.
	if resp, _ := postCustomize(t, c, srv.URL, customizeFields(t, customizePage(t, c, srv.URL)), "save"); resp.Header.Get("Location") != "/r/acme/app/rules/customize?saved=1&unchanged=1" {
		t.Errorf("saving the page as it is: %s", resp.Header.Get("Location"))
	}
	// Unticked, with docs/ typed: only docs/** is left.
	v = customizeFields(t, customizePage(t, c, srv.URL))
	v.Del("r" + n + "_touches_risky")
	v.Set("r"+n+"_touches_typed", "docs/**")
	_, b = postCustomize(t, c, srv.URL, v, "preview")
	if w := customizeFields(t, b); !slices.Equal(w["r"+n+"_touches"], []string{"docs/**"}) || w.Get("r"+n+"_touches_risky") != "" {
		t.Fatalf("risky box unticked: %v", w)
	}
}

// riskyRules are saved lines whose line 2 touches list: tests not
// passing, then that line, then a reviewer agent for everything else.
func riskyRules(list []string) mergerule.Policy {
	return mergerule.Policy{Rules: []mergerule.Rule{
		{Name: mergerule.LineTests, When: mergerule.Cond{CI: mergerule.NotPassing}, Then: mergerule.Outcome{Kind: mergerule.Never}},
		{Name: mergerule.LineRisky, When: mergerule.Cond{Touches: list}, Then: mergerule.Outcome{Kind: mergerule.People, People: 1}},
	}, Default: mergerule.Outcome{Kind: mergerule.ReviewerAgent}}
}

// Ticking a folder on a line that follows the risky-files list keeps the
// marker and every pattern the line had: nothing gets looser (#2919).
func TestCustomizeRiskyFolderKeepsList(t *testing.T) {
	t.Parallel()

	srv, app, _ := mergeSite(t)
	app.pickerHost = &pickerFake{head: "h1", paths: []string{"deploy/run.yaml", "internal/access/a.go", "docs/a.md"}}
	saveLines(t, app, riskyRules([]string{mergerule.RiskyMarker, "**/migrations/**", "internal/old/**"}))
	c := noFollow()
	b := customizePage(t, c, srv.URL)
	if !strings.Contains(b, "risky files ("+strconv.Itoa(len(mergerule.Sensitive))+" patterns) and 1 more ▾") {
		t.Fatalf("summary doesn't count the default list and the line's own pattern:\n%s", b)
	}
	v := customizeFields(t, b)
	if v.Get("r2_touches_risky") != "1" || !slices.Equal(v["r2_touches_kept"], []string{"**/migrations/**"}) || !slices.Contains(v["r2_touches"], "internal/old/**") {
		t.Fatalf("fields: %v", v)
	}
	v.Add("r2_touches", "deploy/**")
	_, b = postCustomize(t, c, srv.URL, v, "preview")
	if strings.Contains(b, "Looser") {
		t.Fatalf("ticking a folder is looser:\n%s", b)
	}
	resp, _ := postCustomize(t, c, srv.URL, customizeFields(t, b), "save")
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("save: %d", resp.StatusCode)
	}
	got := savedMerge(app).Rules[1].When.Touches
	if !sameSet(got, []string{mergerule.RiskyMarker, "**/migrations/**", "internal/old/**", "deploy/**"}) {
		t.Errorf("saved %v", got)
	}
}

// A copy of the default list saved earlier shows "N new risky patterns
// since you saved. Add them?"; the button saves the marker (stricter: no
// "Looser:"), keeping every pattern the copy had. With other changes on
// the page it only switches the line, for Save.
func TestCustomizeOldRiskyCopy(t *testing.T) {
	t.Parallel()

	srv, app, _ := mergeSite(t)
	old := append(slices.Clone(mergerule.Sensitive[:len(mergerule.Sensitive)-3]), "deploy/**")
	saveLines(t, app, riskyRules(old))
	c := noFollow()
	b := customizePage(t, c, srv.URL)
	if !strings.Contains(b, `3 new risky patterns since you saved. Add them?</span> <button type="submit" name="action" value="risky:2">Add them</button>`) {
		t.Fatalf("no note for the old copy:\n%s", b)
	}
	// Read-only: no note, nothing to press.
	if v := app.customizeFor(context.Background(), "acme/app", linesOf(riskyRules(old)), mergerule.Outcome{Kind: mergerule.ReviewerAgent}, riskyRules(old), false); v.Lines[1].Conds[0].NewRisky != 0 {
		t.Error("note shown to someone who can't change the rules")
	}

	// Another change pending: the button only switches the line.
	v := customizeFields(t, b)
	v.Set("default_then", "people:1")
	_, b = postCustomize(t, c, srv.URL, v, "risky:2")
	if w := customizeFields(t, b); w.Get("r2_touches_risky") != "1" || strings.Contains(b, "new risky patterns") {
		t.Fatalf("not switched:\n%s", b)
	}
	if got := savedMerge(app).Rules[1].When.Touches; slices.Contains(got, mergerule.RiskyMarker) {
		t.Fatalf("saved with other changes pending: %v", got)
	}

	// Nothing else pending: one press saves it.
	resp, b := postCustomize(t, c, srv.URL, customizeFields(t, customizePage(t, c, srv.URL)), "risky:2")
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("Add them: %d\n%s", resp.StatusCode, b)
	}
	got := savedMerge(app).Rules[1].When.Touches
	if got[0] != mergerule.RiskyMarker || !sameSet(got[1:], old) {
		t.Fatalf("saved %v", got)
	}
	if b := customizePage(t, c, srv.URL); strings.Contains(b, "new risky patterns") || !strings.Contains(b, `r2_touches_risky" value="1" checked`) {
		t.Errorf("after Add them:\n%s", b)
	}
}

// A copy with patterns removed by hand gets the same note and is left as
// it is until the button is pressed.
func TestCustomizeTrimmedRiskyCopy(t *testing.T) {
	t.Parallel()

	srv, app, _ := mergeSite(t)
	trimmed := slices.Clone(mergerule.Sensitive[1:])
	saveLines(t, app, riskyRules(trimmed))
	b := customizePage(t, noFollow(), srv.URL)
	if !strings.Contains(b, "1 new risky pattern since you saved. Add it?") {
		t.Fatalf("no note:\n%s", b)
	}
	if got := savedMerge(app).Rules[1].When.Touches; !slices.Equal(got, trimmed) {
		t.Errorf("changed by showing the page: %v", got)
	}
}

// sameSet reports whether a and b hold the same patterns, ignoring case
// and order.
func sameSet(a, b []string) bool {
	return len(withoutFold(a, b)) == 0 && len(withoutFold(b, a)) == 0
}

// The folder tree opens two levels; a deeper folder's own folders come on
// demand ("Show folders in …"), indented one more step, and stay open on
// the next redraw. A picker opens and closes with its button (pick:…).
func TestCustomizeFoldersOnDemand(t *testing.T) {
	t.Parallel()

	srv, app, _ := mergeSite(t)
	app.pickerHost = &pickerFake{head: "h1", paths: []string{"docs/design/ui/mockups/a.html", "docs/a.md", "cmd/x/main.go"}}
	c := noFollow()
	_, b := postCustomize(t, c, srv.URL, customizeFields(t, customizePage(t, c, srv.URL)), "add:only")
	n := customizeFields(t, b).Get("n")
	for _, want := range []string{
		`<label class="depth-0"><input type="checkbox" name="r` + n + `_only" value="docs/**"> docs/</label>`,
		`<label class="depth-1"><input type="checkbox" name="r` + n + `_only" value="docs/design/**"> docs/design/</label>`,
		`value="open:` + n + `:only:docs/design" class="more depth-2">Show folders in docs/design/</button>`,
	} {
		if !strings.Contains(b, want) {
			t.Fatalf("missing %q:\n%s", want, b)
		}
	}
	if strings.Contains(b, "docs/design/ui/</label>") {
		t.Fatal("a third level shows before it is asked for")
	}
	_, b = postCustomize(t, c, srv.URL, customizeFields(t, b), "open:"+n+":only:docs/design")
	want := `<label class="depth-2"><input type="checkbox" name="r` + n + `_only" value="docs/design/ui/**"> docs/design/ui/</label>`
	if !strings.Contains(b, want) || !strings.Contains(b, `value="open:`+n+`:only:docs/design/ui"`) {
		t.Fatalf("docs/design not opened:\n%s", b)
	}
	v := customizeFields(t, b)
	if v.Get("open_pick") != n+":only" || v.Get("r"+n+"_only_open") != "docs/design" {
		t.Fatalf("opened state not kept: %v", v)
	}
	v.Add("r"+n+"_only", "docs/design/ui/**")
	_, b = postCustomize(t, c, srv.URL, v, "preview")
	if !strings.Contains(b, strings.Replace(want, `**">`, `**" checked>`, 1)) {
		t.Fatalf("redraw lost the opened folder or its tick:\n%s", b)
	}
	// Its button closes it (something is picked); again opens it.
	_, b = postCustomize(t, c, srv.URL, customizeFields(t, b), "pick:"+n+":only")
	if !strings.Contains(b, `id="pick-`+n+`-only" hidden>`) {
		t.Fatalf("pick didn't close the panel:\n%s", b)
	}
	_, b = postCustomize(t, c, srv.URL, customizeFields(t, b), "pick:"+n+":only")
	if strings.Contains(b, `id="pick-`+n+`-only" hidden>`) {
		t.Fatal("pick didn't open the panel again")
	}
}

func TestOutcomeValuePeopleWithoutNumber(t *testing.T) {
	t.Parallel()
	// An old saved People outcome without a number reads as 1 person, as
	// Decide counts it, never "people:0", which is no pick on the page.
	for _, c := range []struct {
		o    mergerule.Outcome
		want string
	}{
		{mergerule.Outcome{Kind: mergerule.People}, "people:1"},
		{mergerule.Outcome{Kind: mergerule.People, People: 3}, "people:3"},
	} {
		got := outcomeValue(c.o)
		if got != c.want {
			t.Errorf("outcomeValue(%+v) = %q, want %q", c.o, got, c.want)
		}
		if _, ok := parseOutcome(got); !ok {
			t.Errorf("parseOutcome(%q) refused the value outcomeValue wrote", got)
		}
	}
}

// #2357: a draft that adds an opened_by line counts a claimed task's pull
// request as the agent's on that line before saving, though the facts
// held were read under saved rules that don't ask (without claims).
func TestCustomizeLineCountsOpenedBy(t *testing.T) {
	t.Parallel()

	srv, app, h := mergeSite(t)
	src := &pullSource{pulls: []github.PullRequest{openPull(42, "abc123", 1)}}
	store, _ := lease.Open("")
	app.Router = &route.Router{Src: src, Leases: store, Config: app.Config, ConfigFor: byName(app.Settings), Now: time.Now}
	h.mu.Lock()
	h.ref, h.body = "fix-login", "Closes #7" // not an agent's branch: only the claim says so
	h.mu.Unlock()
	app.Events.Add(events.Event{At: time.Now(), Repo: "acme/app", Kind: events.ClaimGranted, Agent: "builder-1", Task: "#7"})
	saved := mergerule.Policy{Rules: []mergerule.Rule{
		{Name: "Tests not passing", When: mergerule.Cond{CI: mergerule.NotPassing}, Then: mergerule.Outcome{Kind: mergerule.Never}}},
		Default: mergerule.Outcome{Kind: mergerule.ReviewerAgent}}
	saveLines(t, app, saved)
	f := mergerule.Facts{Number: 42, Head: "abc123", Files: []string{"web/a.ts"}, Lines: 10, CI: mergerule.Passing}
	app.keepAnswer(mergeAnswer{Repo: "acme/app", PR: 42, Head: "abc123", Checked: time.Now(), facts: f, hasFacts: true, sortedBy: approvalsKey(saved)})

	c := noFollow()
	_, b := postCustomize(t, c, srv.URL, customizeFields(t, customizePage(t, c, srv.URL)), "add:"+condBy)
	n := customizeFields(t, b).Get("n")
	i := strings.Index(b, `id="line-`+n+`"`)
	if i < 0 {
		t.Fatalf("no line %s added:\n%s", n, b)
	}
	end := strings.Index(b[i:], "</li>")
	if end < 0 {
		t.Fatalf("line %s added without its end (</li>):\n%s", n, b[i:])
	}
	if line := b[i : i+end]; !strings.Contains(line, "1 open pull request</span>") {
		t.Errorf("the draft's opened_by line doesn't count the claimed task's #42:\n%s", line)
	}
	if !strings.Contains(b, "Counts are of your open pull requests.") || strings.Contains(b, "can't be checked right now") {
		t.Errorf("#42 not counted:\n%s", b)
	}
}

// The "Outside its task's Paths" line (#1026) shows its condition, keeps it
// when the lines are saved, and the condition can be added to a new rule.
func TestCustomizeOutsideLine(t *testing.T) {
	t.Parallel()

	srv, app, _ := mergeSite(t)
	c := noFollow()
	b := customizePage(t, c, srv.URL)
	if !strings.Contains(b, "it changes files outside its task&#39;s Paths") {
		t.Fatalf("no outside condition on the page:\n%s", b)
	}
	v := customizeFields(t, b)
	if !slices.Contains(v["r4_has"], "outside") {
		t.Fatalf("line 4 conditions: %v", v["r4_has"])
	}
	// A stricter "Everything else" saves at once, with the line as it was.
	v.Set("default_then", "people:1")
	if resp, b := postCustomize(t, c, srv.URL, v, "save"); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("save: %d\n%s", resp.StatusCode, b)
	}
	got := savedMerge(app)
	if got == nil || len(got.Rules) != len(mergerule.Default().Rules) || !got.Rules[3].When.OutsidePaths ||
		got.Rules[3].When.Describe() != (mergerule.Cond{OutsidePaths: true}).Describe() {
		t.Fatalf("saved %+v", got)
	}
	// "Add a rule: + by its task's Paths" makes a line with it.
	b = customizePage(t, c, srv.URL)
	_, b = postCustomize(t, c, srv.URL, customizeFields(t, b), "add:outside")
	w := customizeFields(t, b)
	last := fmtInt(len(got.Rules) + 1)
	if !slices.Contains(w["r"+last+"_has"], "outside") {
		t.Fatalf("added line %s conditions: %v\n%s", last, w["r"+last+"_has"], b)
	}
}

// #3060: keeping only the tests line and letting the agent merge anything
// else lists, before anything is saved, a "Looser:" line for every line
// that goes and for "Everything else", not only for the strictest one.
func TestCustomizeEveryLooserLine(t *testing.T) {
	t.Parallel()

	srv, app, _ := mergeSite(t)
	p, ok := mergerule.Preset(mergerule.MergeOnlyDocs)
	if !ok {
		t.Fatal("no only_docs preset")
	}
	saveLines(t, app, p)
	c := noFollow()
	v := customizeFields(t, customizePage(t, c, srv.URL))
	v.Set("n", "1") // only the tests line
	v.Set("default_then", mergerule.AgentMerges)
	resp, b := postCustomize(t, c, srv.URL, v, "save")
	if resp.StatusCode != http.StatusConflict || !strings.Contains(b, "Nothing is saved yet.") || !strings.Contains(b, "Looser:") {
		t.Fatalf("looser save: %d\n%s", resp.StatusCode, b)
	}
	for _, want := range []string{
		"Looser: line 2 &#34;Risky files&#34;", "Looser: line 3 &#34;Security alert open&#34;",
		"Looser: line 4 &#34;Outside its task&#39;s Paths&#34;",
		"Looser: &#34;Everything else&#34; was a reviewer agent, now the agent merges it.",
	} {
		if !strings.Contains(b, want) {
			t.Errorf("the confirmation misses %q", want)
		}
	}
	if strings.Contains(b, "Removed: line 3") || strings.Contains(b, "Removed: line 4") {
		t.Error("a line that gets looser is listed only as removed")
	}
	if got := savedMerge(app); got == nil || len(got.Rules) != len(p.Rules) {
		t.Fatalf("saved looser rules without Use it: %+v", got)
	}
}

// #3041: each remove button names its part, so screen readers can tell
// them apart; removing a line's size limit is listed once, under
// "Looser:" (not under "Changed:" too), and counted once in the bar.
func TestCustomizeDropPartNamedAndCountedOnce(t *testing.T) {
	t.Parallel()

	srv, app, _ := mergeSite(t)
	saveLines(t, app, mergerule.Policy{Rules: []mergerule.Rule{
		{Name: "Tests not passing", When: mergerule.Cond{CI: mergerule.NotPassing}, Then: mergerule.Outcome{Kind: mergerule.Never}},
		{Name: "Docs", When: mergerule.Cond{OnlyIn: []string{"docs/**"}, MaxLines: 300, OpenedBy: mergerule.ByAgent}, Then: mergerule.Outcome{Kind: mergerule.AgentMerges}}},
		Default: mergerule.Outcome{Kind: mergerule.ReviewerAgent}})
	c := noFollow()
	b := customizePage(t, c, srv.URL)
	for _, want := range []string{
		`aria-label="Remove 'only docs/' from rule 2"`,
		`aria-label="Remove 'at most 300 lines' from rule 2"`,
		`aria-label="Remove 'opened by an agent' from rule 2"`,
	} {
		if !strings.Contains(b, want) {
			t.Errorf("missing %s", want)
		}
	}
	if strings.Contains(b, "Remove this part") {
		t.Error("a remove button still has the shared name")
	}
	_, b = postCustomize(t, c, srv.URL, customizeFields(t, b), "drop:2:lines")
	if !strings.Contains(b, "Looser: &#34;Docs&#34; now checks") {
		t.Fatalf("removing the size limit isn't looser:\n%s", b)
	}
	if strings.Contains(b, "Changed: &#34;Docs&#34;") {
		t.Error(`the change is listed under both "Looser:" and "Changed:"`)
	}
	if !strings.Contains(b, `<span class="hint">1 change</span>`) {
		t.Errorf("the bar doesn't count one change:\n%s", b[strings.Index(b, `id="customize-bar"`):])
	}
}

// holdingHost is pickerFake whose folder and label reads don't answer until
// the test ends: a code host too slow for the page.
type holdingHost struct {
	*pickerFake
	done chan struct{}
}

func (f holdingHost) BranchHead(ctx context.Context, o, n, b string) (string, error) {
	select {
	case <-f.done:
	case <-ctx.Done():
	}
	return f.pickerFake.BranchHead(ctx, o, n, b)
}

func (f holdingHost) ListLabels(ctx context.Context, o, n string) ([]string, error) {
	select {
	case <-f.done:
	case <-ctx.Done():
	}
	return f.pickerFake.ListLabels(ctx, o, n)
}

// #3276: a cold Customize doesn't wait on the code host: it answers with the
// saved rules, says it is still reading, and asks again by itself once. A
// save still compares versions (the form carries the one it was shown).
func TestCustomizeColdLoadDoesNotWaitOnHost(t *testing.T) {
	t.Parallel()

	fake := holdingHost{&pickerFake{head: "c1", labels: []string{"bug"}, paths: []string{"a/b.go"}}, make(chan struct{})}
	defer close(fake.done)
	site, app, _ := pickerSite(t, fake.pickerFake)
	app.pickerHost = fake
	// The host never answers here, so the page's own short wait, not the
	// patient one page tests get (pageWait), is what this test is about.
	app.customizeWaitTest = customizeWait
	saveLines(t, app, riskyRules([]string{"a/**"}))
	code, b := get(t, noFollow(), site+"/r/acme/app/rules/customize")
	if code != http.StatusOK {
		t.Fatalf("customize: %d\n%s", code, b)
	}
	for _, want := range []string{"Your rules, in order", "Still reading your folders, labels and open pull requests.",
		`hx-get="/r/acme/app/rules/customize?refreshed=1" hx-trigger="load delay:3s"`, `data-skip-if-editing="customize-form"`, `name="v"`} {
		if !strings.Contains(b, want) {
			t.Errorf("missing %q", want)
		}
	}

	// The refresh asks once: its own answer, still waiting, has no hook.
	code, b = get(t, noFollow(), site+"/r/acme/app/rules/customize?refreshed=1")
	if code != http.StatusOK {
		t.Fatalf("refreshed customize: %d\n%s", code, b)
	}
	if !strings.Contains(b, "Still reading your folders") {
		t.Errorf("refreshed page lost the reading note")
	}
	if strings.Contains(b, `hx-trigger="load delay:3s"`) {
		t.Errorf("refreshed page asks again")
	}
}

// noLabelsYet is pickerFake whose label reads never answer within the wait.
type noLabelsYet struct{ *pickerFake }

func (f noLabelsYet) ListLabels(ctx context.Context, o, n string) ([]string, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

// While Customize still reads, its first line says so and nothing else is
// drawn for it, so no rule moves under the pointer when the reads are in;
// and what a save said is still there after the page's own refresh.
func TestCustomizeStaysStillWhileItReads(t *testing.T) {
	t.Parallel()

	fake := &pickerFake{head: "c1", labels: []string{"bug"}, paths: []string{"a/b.go"}}
	site, app, _ := pickerSite(t, fake)
	app.pickerHost, app.customizeWaitTest = noLabelsYet{fake}, time.Nanosecond
	saveLines(t, app, riskyRules([]string{"a/**"}))
	for ask, said := range map[string]string{
		"":             "",
		"&saved=1":     "Saved.",
		"&unchanged=1": "Nothing changed. These were already the rules.",
	} {
		_, b := get(t, noFollow(), site+"/r/acme/app/rules/customize?"+ask)
		lede := between(b, `<p class="lede"`, `</p>`)
		if again := `?refreshed=1` + strings.Replace(ask, "&", "&amp;", 1) + `"`; !strings.Contains(lede, "Still reading your folders") || !strings.Contains(lede, again) || strings.Count(b, "Still reading your folders") != 1 {
			t.Errorf("%q: the first line doesn't say it is reading, or doesn't ask for %s: %s", ask, again, lede)
		}
		if _, b = get(t, noFollow(), site+"/r/acme/app/rules/customize?refreshed=1"+ask); !strings.Contains(b, said) {
			t.Errorf("%q: the refreshed page lost %q", ask, said)
		}
	}
}

// #2932: after a real Save, the page the person lands on says "Saved." and
// lists the saved rules, with no pending changes (not the old rules with "N
// changes").
func TestCustomizeSaveShowsSavedRules(t *testing.T) {
	t.Parallel()

	srv, app, _ := mergeSite(t)
	c := noFollow()
	v := customizeFields(t, customizePage(t, c, srv.URL))
	v.Set("default_then", "people:1")
	resp, _ := postCustomize(t, c, srv.URL, v, "save")
	loc := resp.Header.Get("Location")
	if resp.StatusCode != http.StatusSeeOther || loc != "/r/acme/app/rules/customize?saved=1" {
		t.Fatalf("save: %d %s", resp.StatusCode, loc)
	}
	if got := savedMerge(app); got == nil || got.Default.Kind != mergerule.People {
		t.Fatalf("saved %+v", got)
	}
	code, b := get(t, c, srv.URL+loc)
	if code != http.StatusOK {
		t.Fatalf("after save: %d", code)
	}
	if !strings.Contains(b, `<p>Saved.</p>`) || !strings.Contains(b, "No changes") || strings.Contains(b, "1 change") ||
		!strings.Contains(b, `<option value="people" selected>people approve</option>`) {
		t.Fatalf("after save, not the saved rules:\n%s", b)
	}
}

// #2932: Move up is disabled on the first rule you can move and Move down on
// the last; the style for a disabled button is in app.css. The note about
// the counts shows only when a count does.
var countHintRE = regexp.MustCompile(`<span class="hint">\d+ open pull request`)

func TestCustomizeDisabledMovesAndCountNote(t *testing.T) {
	t.Parallel()

	srv, _, _ := mergeSite(t)
	b := customizePage(t, noFollow(), srv.URL)
	if !strings.Contains(b, `aria-label="Move up: rule 2" disabled`) || strings.Contains(b, `aria-label="Move up: rule 3" disabled`) {
		t.Errorf("Move up isn't disabled only on the first movable rule")
	}
	if strings.Count(b, `aria-label="Move up: rule `) < 2 || strings.Count(b, `aria-label="Move down: rule `)-strings.Count(b, `disabled>Move down`) < 1 {
		t.Errorf("Move down isn't disabled only on the last rule")
	}
	// The note about the counts shows only when some line shows a count (a
	// count hint, not the "Still reading ... open pull requests" notice,
	// which shows while the first read is running).
	if shown, note := countHintRE.MatchString(b), strings.Contains(b, "Counts are of"); shown != note {
		t.Errorf("counts shown %v, counts note shown %v", shown, note)
	}
	css, err := os.ReadFile("static/app.css")
	if err != nil || !strings.Contains(string(css), ".custom-lines .then button:disabled") {
		t.Errorf("no style for a disabled Move button: %v", err)
	}
}

// #2932: a full copy of the default risky-files list (saved through
// Customize before the marker) reads as the Risky files box ticked, and the
// next Save stores the marker; the box counts the list in force (the default
// list and what was found), not other lines' own patterns.
func TestCustomizeFullRiskyCopyReadsTicked(t *testing.T) {
	t.Parallel()

	srv, app, _ := mergeSite(t)
	c := noFollow()
	p := mergerule.Default()
	p.Preset = ""
	n := 0
	for i := range p.Rules {
		if len(p.Rules[i].When.Touches) > 0 {
			p.Rules[i].When.Touches = append([]string(nil), mergerule.Sensitive...)
			n = i + 1
		}
	}
	if n == 0 {
		t.Skip("the default rules have no files line")
	}
	saveLines(t, app, p)
	b := customizePage(t, c, srv.URL)
	count := strconv.Itoa(len(mergerule.Sensitive))
	if !strings.Contains(b, "risky files ("+count+" patterns)") || strings.Contains(b, " and "+count+" more") {
		t.Fatalf("a full copy isn't read as the box ticked:\n%s", b)
	}
	v := customizeFields(t, b)
	if got := v.Get("r" + strconv.Itoa(n) + "_touches_risky"); got != "1" {
		t.Fatalf("box not ticked: %q", got)
	}
}

// #3424: a redraw still on its way when the form is submitted must not swap
// the old view in. The form says so (data-drop-late, and a newer redraw
// replaces an older one), and app.js cancels the request on submit and
// drops its answer. The redraw leaves the form's buttons on, so Save can be
// pressed meanwhile; pressed, the form posts once and its button is busy
// (e2e/answers.mjs presses them).
func TestCustomizeDropsLateRedraw(t *testing.T) {
	t.Parallel()

	srv, _, _ := mergeSite(t)
	b := customizePage(t, noFollow(), srv.URL)
	for _, want := range []string{`hx-sync="this:replace" data-drop-late`, `hx-trigger="change"`, `novalidate data-once `} {
		if !strings.Contains(b, want) {
			t.Errorf("Customize's form lacks %q", want)
		}
	}
	js, err := os.ReadFile("static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`hasAttribute("data-drop-late")`, `f._mpSubmitted = true`, `trigger(f, "htmx:abort")`,
		`"htmx:beforeSwap"`, `e.detail.shouldSwap = false`,
		`if (el.hasAttribute("data-drop-late")) return;`,
	} {
		if !strings.Contains(string(js), want) {
			t.Errorf("app.js lacks %q", want)
		}
	}
}

// Enter in a box presses a form's first submit button. On Customize that is
// one that only shows what the change does, never a rule's own: the first of
// those takes a condition off.
func TestCustomizeEnterOnlyRedraws(t *testing.T) {
	t.Parallel()

	srv, _, _ := mergeSite(t)
	c := noFollow()
	page := customizePage(t, c, srv.URL)
	first := between(between(page, `id="customize-form"`, `</form>`), `<button type="submit"`, `>`)
	if !strings.Contains(first, `name="action" value="show"`) {
		t.Fatalf("the form's first submit button is %s", first)
	}
	// Without script the form posts: the answer says what the box changed,
	// or that it changed nothing. The page's own redraw has no such line.
	const same = "Nothing changed. These were already the rules."
	v := customizeFields(t, page)
	if _, b := postCustomize(t, c, srv.URL, v, "show"); !strings.Contains(b, same) {
		t.Errorf("Enter with nothing changed says nothing:\n%s", b)
	}
	v.Set("action", "preview")
	if _, _, b := postHX(t, c, srv.URL, "/r/acme/app/rules/customize", v); strings.Contains(b, same) {
		t.Error("a redraw says nothing changed")
	}
	v.Set("default_then", "people")
	if _, b := postCustomize(t, c, srv.URL, v, "show"); strings.Contains(b, same) || !strings.Contains(b, `<span class="hint">1 change</span>`) {
		t.Errorf("Enter with a change doesn't show it:\n%s", b)
	}
}

// A hand-made post that changes, moves or drops the "Always first" tests
// line is ignored: the line stays as saved and the page doesn't say it
// changed.
func TestCustomizeFixedTestsLineIgnoresPost(t *testing.T) {
	t.Parallel()

	srv, app, _ := mergeSite(t)
	c := noFollow()
	p := mergerule.Default()
	p.Preset = ""
	saveLines(t, app, p)
	b := customizePage(t, c, srv.URL)
	v := customizeFields(t, b)
	if v.Get("r1_ci") != mergerule.NotPassing {
		t.Fatalf("first line isn't the tests line: %v", v)
	}
	before := *savedMerge(app)
	for name, edit := range map[string]func(url.Values){
		"condition": func(w url.Values) { w.Set("r1_ci", mergerule.Passing) },
		"outcome":   func(w url.Values) { w.Set("r1_then", "people:1") },
	} {
		w := customizeFields(t, b)
		edit(w)
		_, page := postCustomize(t, c, srv.URL, w, "preview")
		if !strings.Contains(page, "No changes") || strings.Contains(page, "Looser:") {
			t.Errorf("%s: the page says the fixed line changed:\n%s", name, page)
		}
		if got := customizeFields(t, page); got.Get("r1_ci") != mergerule.NotPassing {
			t.Errorf("%s: line 1 is now %v", name, got)
		}
		resp, _ := postCustomize(t, c, srv.URL, w, "save")
		if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/r/acme/app/rules/customize?saved=1&unchanged=1" {
			t.Errorf("%s: save: %d %s", name, resp.StatusCode, resp.Header.Get("Location"))
		}
		if got := savedMerge(app); got == nil || len(got.Rules) != len(before.Rules) || !reflect.DeepEqual(got.Rules[0], before.Rules[0]) {
			t.Errorf("%s: saved %+v", name, got)
		}
	}
}

// #5860: rules a repository follows from a level above (this server's, or
// an organization's) that keep an old copy of the risky-files list. Add
// them says first that it saves them as the repository's own, so later
// changes above no longer reach it: a post that wasn't told so (a page
// from before) saves nothing and says why; Save after it saves.
func TestCustomizeOldRiskyCopyFromAbove(t *testing.T) {
	t.Parallel()

	old := append(slices.Clone(mergerule.Sensitive[:len(mergerule.Sensitive)-3]), "deploy/**")
	for _, c := range []struct {
		name, place, link string
		site              func(t *testing.T) (string, *Server, func() *mergerule.Policy)
	}{
		{"server", "this server", "", func(t *testing.T) (string, *Server, func() *mergerule.Policy) {
			srv, app, _ := mergeSite(t)
			app.Settings.Base.Merge = riskyRules(old)
			return srv.URL, app, func() *mergerule.Policy { return savedMerge(app) }
		}},
		{"organization", "organization acme", `href="/w/acme/rules"`, func(t *testing.T) (string, *Server, func() *mergerule.Policy) {
			site, app, fl := foundLevelsSite(t)
			fl.set(&fl.org, levelsOrg, levels.Merge, levels.Entry{Value: riskyRules(old)})
			app.LevelsChanged()
			return site, app, func() *mergerule.Policy {
				fl.mu.Lock()
				defer fl.mu.Unlock()
				if fl.repo != nil {
					if p, ok := fl.repo.Level.Settings[levels.Merge].Value.(mergerule.Policy); ok {
						return &p
					}
				}
				return savedMerge(app)
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			site, _, own := c.site(t)
			cl := noFollow()
			b := html.UnescapeString(customizePage(t, cl, site))
			said := "Your rules come from " + c.place + ". Adding them here saves the rules as this repository's own, so later changes to " + c.place + "'s rules no longer reach it."
			if !strings.Contains(b, "3 new risky patterns since these rules were saved. "+said) ||
				!strings.Contains(b, `<button type="submit" name="action" value="risky:2">Add them here</button>`) || !strings.Contains(b, `name="own" value="1"`) {
				t.Fatalf("Add them doesn't say first that the rules become the repository's own:\n%s", b)
			}
			if c.link != "" && !strings.Contains(b, "An admin of "+c.place+" can add them there instead") {
				t.Errorf("no word that an admin of %s can add them there:\n%s", c.place, b)
			}

			// A post that wasn't told (no own): nothing saved, and why.
			v := customizeFields(t, b)
			v.Del("own")
			resp, nb := postCustomize(t, cl, site, v, "risky:2")
			if nb = html.UnescapeString(nb); resp.StatusCode != http.StatusConflict || !strings.Contains(nb, said) || !strings.Contains(nb, "Nothing was saved.") {
				t.Fatalf("Add them without own = %d, want 409 saying why:\n%s", resp.StatusCode, nb)
			}
			if p := own(); p != nil {
				t.Fatalf("saved as the repository's own without saying so: %v", p.Rules)
			}

			// The page shows the line switched, waiting for Save, which
			// saves it as the repository's own.
			if !strings.Contains(nb, "Press Save if you still want this repository to have rules of its own.") {
				t.Errorf("the refusal doesn't say what to press:\n%s", nb)
			}
			if !strings.Contains(nb, `name="own_save" value="1"`) {
				t.Errorf("the refusal doesn't carry the go-ahead for the next Save:\n%s", nb)
			}
			// #5897: a Save that wasn't told (no own_save, even with own)
			// saves nothing and says why first.
			sv := customizeFields(t, nb)
			sv.Del("own_save")
			resp, sb := postCustomizeRaw(t, cl, site, sv, "save")
			if sb = html.UnescapeString(sb); resp.StatusCode != http.StatusConflict || !strings.Contains(sb, said) || !strings.Contains(sb, "Nothing was saved.") {
				t.Fatalf("Save without own_save = %d, want 409 saying why:\n%s", resp.StatusCode, sb)
			}
			if p := own(); p != nil {
				t.Fatalf("Save made the rules from above the repository's own without saying so: %v", p.Rules)
			}
			resp, nb = postCustomize(t, cl, site, customizeFields(t, nb), "save")
			if resp.StatusCode != http.StatusSeeOther {
				t.Fatalf("Add them here = %d:\n%s", resp.StatusCode, nb)
			}
			p := own()
			if p == nil || p.Rules[1].When.Touches[0] != mergerule.RiskyMarker || !sameSet(p.Rules[1].When.Touches[1:], old) {
				t.Fatalf("saved %v, want the marker and the old copy", p)
			}
		})
	}
}

// #5860: on Today › Needs you, rules that come from this server show what
// Add them does before it is pressed; a press that wasn't told saves
// nothing, and the one from the row saves them as the repository's own.
func TestRiskyNewAddThemFromAbove(t *testing.T) {
	t.Parallel()
	srv, app, c, _ := heldSite(t, "admin")
	app.Settings.Base.Merge = riskyRules(riskyNewOld())
	_, body := get(t, c, srv.URL+"/r/acme/app/live")
	body = html.UnescapeString(body)
	said := "Your rules come from this server. Adding them here saves the rules as this repository's own, so later changes to this server's rules no longer reach it."
	if !strings.Contains(body, "3 risky-file patterns aren't covered yet") || !strings.Contains(body, said) || !strings.Contains(body, "Add them here") {
		t.Fatalf("Needs you doesn't say first what Add them does:\n%s", body)
	}
	code, _, b := postHX(t, c, srv.URL, "/r/acme/app"+riskyNewAddPath, nil)
	if b = html.UnescapeString(b); code != http.StatusOK || !strings.Contains(b, "Nothing was saved.") || savedMerge(app) != nil {
		t.Fatalf("Add them without own = %d, saved %v:\n%s", code, savedMerge(app), b)
	}
	code, _, b = postHX(t, c, srv.URL, "/r/acme/app"+riskyNewAddPath, url.Values{"own": {"1"}})
	if code != http.StatusOK || strings.Contains(b, "covered yet") {
		t.Fatalf("Add them here = %d, want the row gone:\n%s", code, b)
	}
	if p := savedMerge(app); p == nil || p.Rules[1].When.Touches[0] != mergerule.RiskyMarker {
		t.Fatalf("saved %v, want the marker", p)
	}
}
