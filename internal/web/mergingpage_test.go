package web

import (
	"context"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/featurelist"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/web/merging"
)

// Merging (mergingpage.go): how careful before a change joins main, and what
// when it goes wrong.

func mergingOf(t *testing.T, c *http.Client, site, query string) string {
	t.Helper()
	code, page := get(t, c, site+"/r/acme/app/merging"+query)
	if code != http.StatusOK || !strings.Contains(page, "<h1>Merging</h1>") {
		t.Fatalf("Merging: %d\n%s", code, page)
	}
	return html.UnescapeString(page)
}

// The page has its three sections in order under its question, and every row
// opens a panel.
func TestMergingSections(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	page := mergingOf(t, p.c, p.srv.URL, "")
	var got []string
	for _, m := range knowledgeSectRe.FindAllStringSubmatch(page, -1) {
		got = append(got, m[1])
	}
	if want := []string{"Your choices", "When something goes wrong", "For engineers"}; !slices.Equal(got, want) {
		t.Fatalf("sections %q, want %q", got, want)
	}
	has(t, page, merging.Question, `aria-current="page">Merging</a>`)
	for id, want := range map[string]string{"level": "Careful", "who": "Mergepace", "speed": "30 an hour", "broken": "Stop merging", "flaky": "Off", "conflict": "A builder", "cantopen": "Off", "stuck": "Tell me", "folders": "None"} {
		if row := knowledgeRow(page, id); !strings.HasSuffix(row, want) {
			t.Errorf("row %s says %q, want it to end %q", id, row, want)
		}
	}
	for _, sec := range featurelist.Sections(featurelist.Merging) {
		for _, f := range sec.Features {
			if f.ID == "notests" { // only where the server allows it (TestNeedsNoTestsPanel)
				continue
			}
			if knowledgeRow(page, f.ID) == "" {
				t.Errorf("no row for %s", f.ID)
			}
			p.open(f.ID)
		}
	}
	lacks(t, page, "<details class=\"limit-group", "Customize", "id=\"rules-form\"")
}

// The answers of How careful say what rulesLevels says, and a looser one asks
// with the lines the rules themselves give.
func TestFastIsLooserThanCareful(t *testing.T) {
	t.Parallel()
	ask := askOf(string(levels.Merge))
	for _, l := range rulesLevels {
		if !slices.Contains(ask.Choices, featurelist.Choice{Value: l.name, Name: l.title, Line: l.line}) {
			t.Errorf("the panel doesn't offer %q in the words of Rules: %+v", l.title, ask.Choices)
		}
	}
	p := newPanelSite(t)
	base := p.app.Settings.Base
	for _, to := range []string{"small_changes", "tests_pass"} {
		_, cur, next, a := answerRules(to, settings.From("acme/app", base), base, false)
		want, _, err := answerLines(cur, next, mergerule.Changes(cur, a), false)
		if err != nil || len(want) == 0 {
			t.Fatalf("%s isn't looser than Careful: %v %v", to, want, err)
		}
		form := panelForm(p.open("level"))
		form.Set("merge", to)
		_, _, body := p.hx(http.MethodPost, "/r/acme/app/panel/level", form)
		if !strings.Contains(body, `class="ui-looser"`) {
			t.Fatalf("%s didn't ask first:\n%s", to, body)
		}
		for _, l := range want {
			if !strings.Contains(body, l) {
				t.Errorf("%s doesn't say %q: %s", to, l, panelText(looserFormRe.FindString(body)))
			}
		}
		if p.saved(levels.Merge) != nil {
			t.Fatalf("%s was saved without a yes", to)
		}
	}
	// A stricter one saves at once.
	form := panelForm(p.open("level"))
	form.Set("merge", "people_approve")
	if _, _, body := p.hx(http.MethodPost, "/r/acme/app/panel/level", form); strings.Contains(body, `class="ui-looser"`) || p.saved(levels.Merge) == nil {
		t.Errorf("a stricter answer asked, or wasn't saved:\n%s", body)
	}
}

// On a server that keeps its rules in a file, the page says so in one line,
// shows the values in force and saves nothing.
func TestKeptInAFile(t *testing.T) {
	t.Parallel()
	site := newWebTest(t, withConfig(func(c *config.Config) { c.Merge.MaxPerHour = 12 }))
	page := mergingOf(t, site.Srv.Client(), site.Srv.URL, "")
	if strings.Count(page, merging.FileText) != 1 || !strings.Contains(page, `href="/r/acme/app/merging?open=eng"`) {
		t.Errorf("the page doesn't say once that the rules are in a file, with a link to it")
	}
	if row := knowledgeRow(page, "speed"); !strings.HasSuffix(row, "12 an hour") {
		t.Errorf("the value in force doesn't show: %q", row)
	}
	for _, f := range featurelist.All() {
		if f.Page != featurelist.Merging || f.ID == "notests" {
			continue
		}
		_, _, body := panelHX(t, site.Srv.Client(), site.Srv.URL, http.MethodGet, "/r/acme/app/panel/"+f.ID, nil)
		if strings.Contains(body, `<button type="submit"`) {
			t.Errorf("%s can be saved:\n%s", f.ID, body)
		}
	}
	_, _, body := panelHX(t, site.Srv.Client(), site.Srv.URL, http.MethodGet, "/r/acme/app/panel/eng", nil)
	has(t, body, "settings file", "max_per_hour: 12")
}

// For engineers lists every rare value of every page once.
func TestForEngineersListsEveryRareValue(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	var got, want []string
	for _, m := range regexp.MustCompile(`id="feature-([a-z0-9_]+)"`).FindAllStringSubmatch(p.open("eng"), -1) {
		got = append(got, m[1])
	}
	for _, f := range featurelist.All() {
		if f.Of != "" {
			want = append(want, f.ID)
		}
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("For engineers lists\n%q, want\n%q", got, want)
	}
	for _, id := range []string{"z_det", "z_bn", "z_ts"} {
		if !slices.Contains(got, id) {
			t.Errorf("%s isn't in For engineers", id)
		}
	}
}

// followRules is c, following redirects as a browser does.
func followRules(c *http.Client) *http.Client {
	out := *c
	out.CheckRedirect = nil
	return &out
}

// flakyHost gives the site a code host whose issues can hold a task for each
// test that fails at random, and a repository without a settings file.
func (p *panelSite) flakyHost() {
	p.app.RepoFiles, p.app.StatusIssues = fakeRepoFiles{}, newFakeFlakyHost()
}

// mergingSwitches are the choices that only the settings file held.
var mergingSwitches = map[string]string{"ci.rerun_stopped_on_pulls": "flaky", "ci.rerun_reported_flaky_on_pulls": "flaky", "flaky.issues": "flaky", "handoff.open_pull_request": "cantopen"}

func switchOn(p *panelSite, key string) bool {
	ctx := context.Background()
	switch key {
	case "ci.rerun_stopped_on_pulls":
		return p.app.Router.RerunStoppedOnFor(ctx, "acme/app", p.app.RerunStoppedOnPulls)
	case "ci.rerun_reported_flaky_on_pulls":
		return p.app.Router.RerunReportedFlakyOnFor(ctx, "acme/app", p.app.RerunReportedFlakyOnPulls)
	case "flaky.issues":
		return flakyTasksOn(ctx, p.app, "acme/app", statusIssueFresh)
	}
	return p.app.handoffOpenOn("acme/app")
}

// Each of them is off until somebody turns it on, which asks what it writes;
// off again and Undo put it back.
func TestMergingSwitches(t *testing.T) {
	t.Parallel()
	for key, id := range mergingSwitches {
		t.Run(key, func(t *testing.T) {
			t.Parallel()
			p := newPanelSite(t)
			p.flakyHost()
			if switchOn(p, key) {
				t.Fatal("it is on, and nobody turned it on")
			}
			form := panelForm(p.open(id))
			if form.Get(key) != "off" {
				t.Fatalf("the panel shows %q, want off", form.Get(key))
			}
			form.Set(key, "on")
			_, _, body := p.hx(http.MethodPost, "/r/acme/app/panel/"+id, form)
			if !strings.Contains(body, "Looser: Mergepace ") || switchOn(p, key) {
				t.Fatalf("turning it on didn't ask first:\n%s", body)
			}
			_, _, body = p.hx(http.MethodPost, "/r/acme/app/panel/"+id, panelUseIt(body))
			if !switchOn(p, key) {
				t.Fatalf("Use it didn't turn it on:\n%s", body)
			}
			for other := range mergingSwitches {
				if other != key && switchOn(p, other) {
					t.Errorf("%s went on with it", other)
				}
			}
			undo := panelUndoRe.FindStringSubmatch(body)
			if undo == nil {
				t.Fatalf("no Undo:\n%s", body)
			}
			p.hx(http.MethodPost, "/r/acme/app/panel/"+id, url.Values{"undo": {undo[1]}})
			if switchOn(p, key) {
				t.Error("Undo left it on")
			}
		})
	}
}

// Nothing saved changes nothing: the settings in force are the server's.
func TestUnsetSwitchesChangeNothing(t *testing.T) {
	t.Parallel()
	for _, on := range []bool{false, true} {
		base := config.Default()
		base.CI.RerunStoppedOnPulls, base.CI.RerunReportedFlakyOnPulls, base.Handoff.OpenPullRequest, base.Flaky.Issues = on, on, on, on
		got := settings.From("acme/app", base).Apply(base)
		if got.CI.RerunStoppedOnPulls != on || got.CI.RerunReportedFlakyOnPulls != on || got.Handoff.OpenPullRequest != on || got.Flaky.Issues != on || got.Flaky.Saved {
			t.Errorf("server %v: %+v %+v %+v", on, got.CI, got.Handoff, got.Flaky)
		}
	}
}

// What a settings file turns on stays on, shows as kept there, and can't be
// changed in the panel.
func TestSwitchKeptInTheFile(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	p.app.statusIssue.putAlerts("acme/app", repoAlerts{RerunStoppedOnPulls: true, FlakyIssues: true, RerunReportedFlakyOnPulls: true, Router: config.RepoRouterSettings{HandoffOpen: true}, at: p.app.Now()})
	for key, id := range mergingSwitches {
		body := p.open(id)
		if !strings.Contains(body, "The repository's settings file turns it on. Change it there.") || panelForm(body).Has(key) {
			t.Errorf("%s isn't shown as kept in the file", key)
		}
		p.hx(http.MethodPost, "/r/acme/app/panel/"+id, url.Values{key: {"off"}, "was." + key: {"on"}})
		if st, ok := p.app.Settings.Get("acme/app"); ok && (bool(st.RerunStopped) || bool(st.OpenPulls)) {
			t.Errorf("%s was saved", key)
		}
	}
}

// A task for each random failure is an issue: without issues as a source the
// panel says so and offers nothing.
func TestFlakyTasksNeedIssues(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	p.flakyHost()
	off := settings.OnlyTrue(false)
	if _, _, err := p.app.Settings.Update("acme/app", func(st *settings.Settings) {
		src := st.SourcesOn()
		src.GitHub = off
		st.Sources = &src
	}); err != nil {
		t.Fatal(err)
	}
	body := p.open("flaky")
	if !strings.Contains(body, "issues as a place tasks come from") || panelForm(body).Has("flaky.issues") {
		t.Errorf("it is offered without issues:\n%s", body)
	}
}

// Needs no tests: a folder that would let a risky file through is refused, a
// new one asks, and the list shows only where the server allows it.
func TestNeedsNoTestsPanel(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	p.app.Config.Lock.Merge = config.MergeLock{Mode: config.LockOpen}
	if row := knowledgeRow(mergingOf(t, p.c, p.srv.URL, ""), "notests"); !strings.HasSuffix(row, "None") {
		t.Errorf("no row where the server allows it: %q", row)
	}
	body := p.save("notests", url.Values{"merge.needs_no_tests": {"**/*.go"}})
	if !strings.Contains(body, "Nothing was saved") {
		t.Errorf("a pattern that covers risky files wasn't refused:\n%s", body)
	}
	form := panelForm(p.open("notests"))
	form.Set("merge.needs_no_tests", "notes")
	_, _, body = p.hx(http.MethodPost, "/r/acme/app/panel/notests", form)
	if !strings.Contains(body, "Looser:") {
		t.Fatalf("adding a folder didn't ask:\n%s", body)
	}
	p.hx(http.MethodPost, "/r/acme/app/panel/notests", panelUseIt(body))
	rules, _ := p.saved(levels.Merge).(mergerule.Policy)
	if !slices.Equal(rules.NeedsNoTests, []string{"notes/**"}) {
		t.Errorf("saved %q", rules.NeedsNoTests)
	}

	off := newPanelSite(t)
	if noTestsOffered(off.app, panelSpot{repo: "acme/app"}) {
		t.Error("it is offered on a server whose minimum allows no folder")
	}
	if code, _, _ := off.hx(http.MethodGet, "/r/acme/app/panel/notests", nil); code != http.StatusNotFound {
		t.Errorf("its panel opens there: %d", code)
	}
}

// The rule lines open from their row, and old addresses lead there.
func TestRuleEditorOpensFromFolders(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	has(t, p.open("folders"), `href="/r/acme/app/merging/rules"`, "Everything else", "Nothing merges")
	code, page := get(t, p.c, p.srv.URL+"/r/acme/app/merging/rules")
	if code != http.StatusOK || !strings.Contains(page, `id="customize-form"`) {
		t.Fatalf("the editor: %d\n%s", code, page)
	}
	has(t, page, "<h1>Folders with their own rule</h1>", "Back to Merging")
	c := noFollow()
	c.Jar, c.Transport = p.c.Jar, p.c.Transport
	for from, want := range map[string]string{
		"/rules": "/r/acme/app/merging", "/rules/customize": "/r/acme/app/merging?open=folders", "/rules/customize?saved=1": "/r/acme/app/merging/rules?saved=1",
		"/rules/merge": "/r/acme/app/merging?open=level", "/rules/loaded": "/r/acme/app/merging?open=eng", "/rules?open=tasks": "/r/acme/app/tasks",
		"/rules?open=agent-rules": "/r/acme/app/knowledge?open=addrule", "/rules?open=recent": "/settings?repo=acme/app&open=changes", "/rules?open=no-tests": "/r/acme/app/merging?open=notests",
	} {
		resp, err := c.Get(p.srv.URL + "/r/acme/app" + from)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if got := resp.Header.Get("Location"); resp.StatusCode != http.StatusSeeOther || got != want {
			t.Errorf("%s: %d to %s, want %s", from, resp.StatusCode, got, want)
		}
	}
}

// A way back pressed outside a panel (Today, or a page still open) is said, or
// asked first, on Merging.
func TestUndoIsAskedOnMerging(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	p.app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return recentHist{p.hl} })
	p.save("speed", url.Values{"merge.max_per_hour": {"10"}})
	form := url.Values{"setting": {string(levels.MaxPerHour)}, "v": {fmt.Sprint(p.hl.repo.Version(levels.MaxPerHour))}}
	back := func() string {
		t.Helper()
		code, to := undoPost(t, p.c, p.srv.URL, "/r/acme/app/rules/undo", form)
		if code != http.StatusSeeOther {
			t.Fatalf("Restore: %d", code)
		}
		resp, err := followRules(p.c).Get(p.srv.URL + to) // as a visit, so it is led to Merging
		if err != nil {
			t.Fatal(err)
		}
		return html.UnescapeString(readAll(t, resp))
	}
	page := back()
	has(t, page, "<h1>Merging</h1>", `id="saved-line"`, "Looser:")
	if m, _ := p.saved(levels.MaxPerHour).(int); m != 10 {
		t.Errorf("a looser way back was saved without a yes: %v", p.saved(levels.MaxPerHour))
	}
	// With script the question and its answer come in place of the body.
	inPlace := func() string {
		t.Helper()
		resp, b := hxBodyPost(t, p.c, p.srv.URL, "/r/acme/app/rules/undo", mergingBodyID, form)
		if resp.StatusCode != http.StatusOK || resp.Header.Get("Cache-Control") != "no-store" || !strings.HasPrefix(strings.TrimSpace(b), `<div id="merging"`) {
			t.Fatalf("Restore with script: %d\n%s", resp.StatusCode, b)
		}
		return b
	}
	has(t, inPlace(), `id="saved-line"`, "Looser:", `hx-post="/r/acme/app/rules/undo" hx-target="#merging"`)
	form.Set("confirm", undoFields(page).Get("confirm"))
	has(t, inPlace(), "Saved:")
	if m := p.saved(levels.MaxPerHour); m == 10 {
		t.Error("the way back wasn't saved")
	}
}

// Only an admin may ask the code host to refuse a merge the rules don't
// allow, and the answer is in the panel.
func TestEnforcePanelRefusesInPlace(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	p.setPerm("write")
	_, _, body := p.hx(http.MethodPost, "/r/acme/app/settings/merge/require", url.Values{})
	if !strings.Contains(body, `data-panel="enforce"`) || !strings.Contains(body, "Nothing") && !strings.Contains(body, "Only the repository's admins") && !strings.Contains(body, "GitHub App") {
		t.Errorf("the refusal isn't in the panel:\n%s", body)
	}
}
