package web

import (
	"context"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/featurelist"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/newdefaults"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/web/merging"
	"github.com/mergepace/mergepace/internal/web/ui"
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
	// The rules in use come on the panel's own second look: it never waits for
	// the code host.
	_, _, body := panelHX(t, site.Srv.Client(), site.Srv.URL, http.MethodGet, "/r/acme/app/panel/eng?live=1", nil)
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
				t.Fatalf("the yes button didn't turn it on:\n%s", body)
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

// landsOn says whether acme/app's settings in force name a landing label, and
// which.
func landsOn(t *testing.T, p *panelSite) string {
	t.Helper()
	cfg, err := p.app.repoConfigSaved(t.Context(), "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	return cfg.Merging.LandLabel
}

// Landing pull requests that have no task is one switch under Who merges, off
// by default: turning it on says what gets looser first, then the one yes
// makes the label where it is missing and saves; Undo and Turn off end it.
func TestLandSwitch(t *testing.T) {
	t.Parallel()
	const at, line = "/r/acme/app/panel/z_land", "When your pull request is ready, add the label `land`."
	labels := func(p *panelSite) []string { p.h.mu.Lock(); defer p.h.mu.Unlock(); return slices.Clone(p.h.made) }
	turnOn := func(p *panelSite) string {
		had := len(labels(p))
		_, _, body := p.hx(http.MethodPost, at, panelForm(p.open("z_land")))
		has(t, body, "Looser: Mergepace will merge a pull request with the label land although no agent claimed a task")
		if landsOn(t, p) != "" || len(labels(p)) != had {
			t.Fatal("saved, or the label made, before the yes")
		}
		_, _, body = p.hx(http.MethodPost, at, panelUseIt(body))
		return body
	}

	p := newPanelSite(t)
	if has(t, p.open("who"), "Land pull requests that have no task", "/panel/z_land"); len(labels(p)) > 0 {
		t.Fatal("the label is there already")
	}
	body := p.open("z_land")
	has(t, body, ">Turn on</button>", line, `data-copy="land-line"`, "someone with write access")
	lacks(t, body, "nothing lands")
	body = turnOn(p)
	if has(t, body, "Saved", ">Turn off</button>", line); landsOn(t, p) != "land" || !slices.Equal(labels(p), []string{"land"}) {
		t.Fatalf("lands by %q, labels %q", landsOn(t, p), labels(p))
	}
	undo := panelUndoRe.FindStringSubmatch(body)
	if undo == nil {
		t.Fatalf("no Undo:\n%s", body)
	}
	if p.hx(http.MethodPost, at, url.Values{"undo": {undo[1]}}); landsOn(t, p) != "" {
		t.Error("Undo left it on")
	}
	// The label is there now, so it isn't made again.
	turnOn(p)
	if landsOn(t, p) != "land" || len(labels(p)) != 1 {
		t.Fatalf("lands by %q, labels %q", landsOn(t, p), labels(p))
	}

	// A code host that won't let Mergepace make it: nothing is saved, and it
	// says what to do.
	p = newPanelSite(t)
	p.h.noLabels = true
	has(t, turnOn(p), "Nothing was saved: Mergepace may not make the label land on "+hostName, "Labels, then New label")
	if landsOn(t, p) != "" {
		t.Error("saved without its label")
	}

	// Only admins may.
	p = newPanelSite(t)
	p.setPerm("write")
	lacks(t, p.open("z_land"), ">Turn on</button>")
	p.hx(http.MethodPost, at, url.Values{"merging.land": {"on"}, "was.merging.land": {"off"}})
	if landsOn(t, p) != "" || len(labels(p)) > 0 {
		t.Error("somebody who isn't an admin turned it on")
	}
}

// While Mergepace doesn't merge here, the switch says that nothing lands, with
// the button that leads to the choice.
func TestLandSwitchSaysNothingMerges(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	for mode, says := range map[string]string{settings.ModeWatch: "Mergepace only watches here, so nothing lands until you pick Mergepace.", settings.ModeHandOut: "People merge here, so nothing lands until you pick Mergepace."} {
		p.hl.set(&p.hl.repo, levelsRepo, levels.Mode, levels.Entry{Value: mode})
		p.app.LevelsChanged()
		has(t, p.open("z_land"), says, `aria-label="Change Who merges"`, "/r/acme/app/merging?open=who")
	}
	p = newPanelSite(t)
	p.save("z_merges", url.Values{"mergepace_merges": {"off"}})
	has(t, p.open("z_land"), "Agents press the button here, so nothing lands", "/r/acme/app/merging?open=z_merges")
}

// Under a lock from above the switch can't change, and a label the server's
// file names is the one that shows, and the one used.
func TestLandSwitchFollowsTheServer(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	p.app.Settings.Base.Merging.LandLabel = "ship-it"
	has(t, p.open("z_land"), "add the label `ship-it`", ">Turn off</button>")
	p.save("z_land", url.Values{"merging.land": {"off"}})
	if landsOn(t, p) != "" {
		t.Fatal("a repository can't turn the server's off")
	}
	if p.save("z_land", url.Values{"merging.land": {"on"}}); landsOn(t, p) != "ship-it" {
		t.Fatalf("on again lands by %q", landsOn(t, p))
	}
	fast, _ := mergerule.Preset("tests_pass")
	p.hl.set(&p.hl.org, levelsOrg, levels.Merge, levels.Entry{Value: fast, Lock: levels.Locked})
	p.app.LevelsChanged()
	body := p.open("z_land")
	has(t, body, "locked above this repository")
	lacks(t, body, ">Turn off</button>", ">Save</button>", ">Turn on</button>")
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
	if noTestsOffered(t.Context(), off.app, panelSpot{repo: "acme/app"}) {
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
		"/rules?open=agent-rules": "/r/acme/app/knowledge?open=addrule", "/rules?open=recent": "/r/acme/app/setup?open=changes", "/rules?open=no-tests": "/r/acme/app/merging?open=notests",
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
	if !strings.Contains(body, `data-panel="enforce"`) || !strings.Contains(body, "Only the repository's admins can do this.") {
		t.Errorf("the refusal isn't in the panel:\n%s", body)
	}
}

// ownFolderRules are Careful's rules with a line for one folder, and a check
// an agent ran asked for.
func ownFolderRules(t *testing.T) mergerule.Policy {
	t.Helper()
	own, ok := mergerule.Preset("only_docs")
	if !ok {
		t.Fatal("no Careful")
	}
	own.Rules = append(slices.Clone(own.Rules), mergerule.Rule{Name: "Billing", When: mergerule.Cond{Touches: []string{"billing/**"}}, Then: mergerule.Outcome{Kind: mergerule.People, People: 2}})
	own.Preset, own.AgentChecks = "", true
	return own
}

// A panel that shows one part of the merge rules can't give all of them up:
// the folders' own lines would go without a word.
func TestSmallPanelKeepsTheOtherRules(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	above, _ := mergerule.Preset("only_docs")
	p.hl.setWorkspace(levels.Merge, levels.Entry{Value: above})
	p.hl.set(&p.hl.repo, levelsRepo, levels.Merge, levels.Entry{Value: ownFolderRules(t)})
	p.app.LevelsChanged()
	for _, id := range []string{"z_reported", "approval", "risky"} {
		body := p.open(id)
		lacks(t, body, "Use the workspace's value")
		form := panelForm(body)
		form.Set("turn", "follow")
		p.hx(http.MethodPost, "/r/acme/app/panel/"+id, form)
		if got, _ := p.saved(levels.Merge).(mergerule.Policy); !slices.ContainsFunc(got.Rules, func(r mergerule.Rule) bool { return r.Name == "Billing" }) {
			t.Fatalf("%s dropped the folder's line: %+v", id, got)
		}
	}
	// How careful holds all of them: it may, and says first what goes.
	body := p.open("level")
	has(t, body, "Use the workspace's value")
	form := panelForm(body)
	form.Set("turn", "follow")
	_, _, body = p.hx(http.MethodPost, "/r/acme/app/panel/level", form)
	has(t, body, `class="ui-looser"`, "Billing")
	if p.saved(levels.Merge) == nil {
		t.Fatal("given up without a yes")
	}
}

// Who merges says agents do while Mergepace doesn't press the button, here or
// on the whole server.
func TestWhoMergesWithoutMergepace(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	if _, _, err := p.app.Settings.Update("acme/app", func(st *settings.Settings) { off := false; st.MergepaceMerges = &off }); err != nil {
		t.Fatal(err)
	}
	if row := knowledgeRow(mergingOf(t, p.c, p.srv.URL, ""), "who"); !strings.HasSuffix(row, "Agents") || !strings.Contains(row, "Agents merge what the rules allow.") {
		t.Errorf("off here: %q", row)
	}
	off := newPanelSite(t)
	off.app.Config.Merging.Enabled, off.app.Settings.Base.Merging.Enabled = false, false
	if row := knowledgeRow(mergingOf(t, off.c, off.srv.URL, ""), "who"); !strings.HasSuffix(row, "Agents") {
		t.Errorf("off on the server: %q", row)
	}
}

// A folder of Needs no tests that does nothing says why, and isn't counted.
func TestNeedsNoTestsUnused(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	p.app.Config.Lock.Merge = config.MergeLock{Mode: config.LockOpen}
	rules, _ := mergerule.Preset("only_docs")
	rules.NeedsNoTests = []string{"notes/**", "**/*.go"}
	p.hl.set(&p.hl.repo, levelsRepo, levels.Merge, levels.Entry{Value: rules})
	p.app.LevelsChanged()
	if row := knowledgeRow(mergingOf(t, p.c, p.srv.URL, ""), "notests"); !strings.HasSuffix(row, "1 folder") || !strings.Contains(row, "1 folder isn't used") {
		t.Errorf("row: %q", row)
	}
	has(t, p.open("notests"), "Not used: ", "within 15 minutes of the last push")
}

// A panel never waits for the code host: what only it knows comes after.
func TestPanelsDontWaitForTheHost(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	p.open("level") // who may change this is known
	held := blockReads(t, p.app)
	for _, id := range []string{"level", "speed", "folders", "enforce", "risky", "conflict", "helper"} {
		done := make(chan string, 1)
		go func() {
			_, _, body := p.hx(http.MethodGet, "/r/acme/app/panel/"+id, nil)
			done <- body
		}()
		select {
		case body := <-done:
			if late := strings.Contains(body, "live=1"); late != (id == "enforce" && p.app.checksOn() || id == "risky" || id == "helper") { // helper: who runs the organization
				t.Errorf("%s asks again: %v", id, late)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("panel %s waited for the code host (%d reads held)", id, held.Load())
		}
	}
}

// Turn on without script asks on Merging, in the panel of who merges, and so
// does a mode that isn't one: the old Rules page is never the answer.
func TestModeAnswersOnMerging(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	p.hl.set(&p.hl.repo, levelsRepo, levels.Mode, levels.Entry{Value: settings.ModeWatch})
	p.app.LevelsChanged()
	noScript := func(form url.Values) string {
		req, _ := http.NewRequest(http.MethodPost, p.srv.URL+"/r/acme/app/mode", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", p.srv.URL)
		resp, err := p.c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return html.UnescapeString(string(b))
	}
	body := noScript(url.Values{"mode": {settings.ModeFull}})
	has(t, body, "<h1>Merging</h1>", `data-panel="who"`, `class="ui-looser"`, "Looser: ")
	lacks(t, body, `id="rules-body"`)
	form := panelUseIt(body)
	_, _, body = p.hx(http.MethodPost, "/r/acme/app/mode", form)
	has(t, body, `data-panel="who"`, "Saved")
	if got := p.saved(levels.Mode); got == settings.ModeWatch { // full is the default, so nothing is kept
		t.Errorf("mode %v after the yes button", got)
	}
	body = noScript(url.Values{"mode": {"turbo"}})
	has(t, body, `data-panel="who"`, `role="alert"`)
	lacks(t, body, `id="rules-body"`)
}

// Somebody who may only read sees the rules and changes nothing.
func TestReaderOnMerging(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	p.setPerm("read")
	page := mergingOf(t, p.c, p.srv.URL, "")
	if !strings.HasSuffix(knowledgeRow(page, "level"), "Careful") {
		t.Error("a reader doesn't see how careful it is")
	}
	for _, id := range []string{"level", "speed", "folders"} {
		body := p.open(id)
		has(t, body, "Only the repository's admins")
		lacks(t, body, `>Save</button>`, "Change the rules")
	}
	p.hx(http.MethodPost, "/r/acme/app/panel/level", url.Values{"merge": {"people_approve"}})
	if p.saved(levels.Merge) != nil {
		t.Fatal("a reader changed the rules")
	}
}

// Under a lock from above, the panels show what is in force and take nothing.
func TestMergingLockedAbove(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	if _, _, err := p.app.Settings.Update("acme/app", func(st *settings.Settings) { st.LinkedFolders = &[]string{"own/a + own/b"} }); err != nil {
		t.Fatal(err)
	}
	has(t, p.open("z_linked"), "own/a + own/b")
	fast, _ := mergerule.Preset("tests_pass")
	p.hl.set(&p.hl.org, levelsOrg, levels.Merge, levels.Entry{Value: fast, Lock: levels.Locked})
	p.app.LevelsChanged()
	if row := knowledgeRow(mergingOf(t, p.c, p.srv.URL, ""), "level"); !strings.HasSuffix(row, "Fast") {
		t.Errorf("the page doesn't show the rules in force: %q", row)
	}
	lacks(t, p.open("level"), `>Save</button>`)
	body := p.open("z_linked")
	has(t, body, "locked above this repository")
	lacks(t, body, `>Save</button>`)
}

// The rule editor says what its rules mean for open pull requests, and checks
// one; the old link to Try it leads there.
func TestRuleEditorTriesPullRequests(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	_, page := get(t, p.c, p.srv.URL+"/r/acme/app/merging/rules?refreshed=1")
	has(t, page, `id="open-prs"`, "What this means for your open pull requests", `id="try-it"`)
	_, page = get(t, p.c, p.srv.URL+"/r/acme/app/merging/rules?pr=42")
	has(t, page, "Pull request #42: ")
	_, page = get(t, followRules(p.c), p.srv.URL+"/r/acme/app/rules?open=try-it")
	has(t, page, `id="try-it"`)
}

// A workspace's list refuses a folder that reaches risky files too.
func TestNoTestsRefusedForAWorkspace(t *testing.T) {
	t.Parallel()
	next, _ := mergerule.Preset("only_docs")
	next.NeedsNoTests = []string{"**/*.go"}
	if noTestsRefused(t.Context(), &Server{}, "", mergerule.Policy{}, next) == "" {
		t.Error("a pattern that covers risky files was accepted")
	}
}

// Once the code host enforces the rules, the panel says how to undo that.
func TestEnforcePanelSaysHowToUndo(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	panel := &ui.Panel{}
	r, _ := http.NewRequest(http.MethodGet, "/r/acme/app/panel/enforce", nil)
	enforcePanel(p.app, r, "acme/app", merging.Enforce{Value: "On"}, "", panel)
	has(t, panel.Cost, "To undo it, delete the ruleset", CheckName)
}

// #1917: with nothing set and agents taking tasks, "An agent can't open its
// pull request" shows Mergepace's default, on; once the notice was answered
// off, after a person's own off, or in Watch only, it shows off.
func TestMergingShowsHandoffOpenByDefault(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		mode, answer string
		off          bool
		want         string
	}{
		"default":      {mode: settings.ModeFull, want: "On"},
		"notice off":   {mode: settings.ModeFull, answer: newdefaults.AnswerOff, want: "Off"},
		"person's off": {mode: settings.ModeFull, off: true, want: "Off"},
		"watch only":   {mode: settings.ModeWatch, want: "Off"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := newPanelSite(t)
			mem := keepTold(p.app)
			if c.answer != "" {
				mem.told["acme/app|"+newdefaults.HandoffOpen] = newdefaults.Told{Setting: newdefaults.HandoffOpen, At: time.Now(), Answer: c.answer}
			}
			if _, _, err := p.app.Settings.Update("acme/app", func(st *settings.Settings) { st.OpenPullsOff = settings.OnlyTrue(c.off) }); err != nil {
				t.Fatal(err)
			}
			if code, _, body := postHX(t, p.c, p.srv.URL, "/r/acme/app/mode", url.Values{"mode": {c.mode}}); code != http.StatusOK {
				t.Fatalf("mode: %d %s", code, body)
			}
			if row := knowledgeRow(mergingOf(t, p.c, p.srv.URL, ""), "cantopen"); !strings.HasSuffix(row, c.want) {
				t.Fatalf("row says %q, want it to end %q", row, c.want)
			}
		})
	}
}
