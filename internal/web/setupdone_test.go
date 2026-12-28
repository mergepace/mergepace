package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/setupcheck"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web/yoursettings"
)

// requiredDone are the checks of the required steps, all done (the other
// required steps come from the first run and the mode).
func requiredDone() []setupcheck.Row {
	return []setupcheck.Row{
		row(setupcheck.KeyInstalled, setupcheck.Done, "Mergepace is installed"),
		row(setupcheck.KeyTaskLabel, setupcheck.Done, "Tasks have a label"),
		row(setupcheck.KeyRequired, setupcheck.Done, "GitHub requires Mergepace's check"),
		row(setupcheck.KeyAgent, setupcheck.Done, "An agent is connected"),
	}
}

// flowDone says whether every needed step is done, from the checks, the
// first run and whether who may merge was saved.
func flowDone(rows []setupcheck.Row, fr *firstRun, mergeSaved bool) bool {
	d := setupRows("https://github.com", "acme/app", "", rows, setupCan{}, nil)
	d.Repo, d.MergeSaved = "acme/app", mergeSaved
	d.setFlow(fr, false)
	return d.AllDone()
}

// doneApp is a signed-in site for acme/app with rows as Setup's checks, the
// first run seen done when firstDone, and agents taking tasks when hand.
func doneApp(t *testing.T, perm string, rows []setupcheck.Row, firstDone, hand bool) (*http.Client, string, *Server) {
	t.Helper()
	site, app := connectorApp(t, perm)
	app.Setup = &fakeSetup{ok: true, checked: setupChecked, rows: rows}
	if firstDone {
		app.firstLabels.noteDone("acme/app")
	}
	mode := settings.ModeWatch
	if hand {
		mode = settings.ModeHandOut
	}
	setModeForTest(t, app, "acme/app", mode)
	browser, _ := signIn(t, site, "good")
	return browser, site.URL, app
}

// Settings' row says Done once every required step is, and not before (or
// while one isn't known). Setup is in neither the tabs nor the account menu.
func TestSetupRowSaysDone(t *testing.T) {
	t.Parallel()

	without := func(key string, st setupcheck.State) []setupcheck.Row {
		rows := requiredDone()
		for i := range rows {
			if rows[i].Key == key {
				rows[i].State = st
			}
		}
		return rows
	}
	cases := []struct {
		name            string
		perm            string
		rows            []setupcheck.Row
		firstDone, hand bool
		gone            bool
	}{
		{"all done", "admin", requiredDone(), true, true, true},
		{"all done, read-only viewer", "read", requiredDone(), true, true, true},
		// An optional step to do doesn't hold the tab.
		{"optional step to do", "admin", append(requiredDone(), row(setupcheck.KeyUsageReport, setupcheck.Optional, "Set up the usage report")), true, true, true},
		{"still watching", "admin", requiredDone(), true, false, false},
		{"still watching, read-only viewer", "read", requiredDone(), true, false, false},
		{"no first task yet", "admin", requiredDone(), false, true, false},
		{"merge step to do", "admin", without(setupcheck.KeyRequired, setupcheck.Problem), true, true, false},
		{"agent not read", "admin", without(setupcheck.KeyAgent, setupcheck.Unknown), true, true, false},
		{"not installed", "admin", without(setupcheck.KeyInstalled, setupcheck.Problem), true, true, false},
		{"no check yet", "admin", nil, true, true, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			browser, site, _ := doneApp(t, c.perm, c.rows, c.firstDone, c.hand)
			_, body := get(t, browser, site+"/settings?repo=acme/app")
			if at := between(body, `id="feature-setup"`, `</a>`); strings.Contains(at, ">Done<") != c.gone {
				t.Errorf("the row says done %v, want %v:\n%s", !c.gone, c.gone, at)
			}
			tabs, menu := setupPlaces(t, body)
			if strings.Contains(tabs, "Setup") || strings.Contains(menu, "Set up") {
				t.Errorf("Setup is still in the tabs or the account menu:\n%s\n%s", tabs, menu)
			}
		})
	}
}

// Settings' row says what is known: that it is still checking after a restart,
// and else what was last read, without waiting for the read that runs.
func TestSetupRowSaysWhatIsKnown(t *testing.T) {
	t.Parallel()

	reading := make(chan struct{}) // a read that never ends
	for want, kept := range map[string]*frameSetup{
		">Checking<": {reading: reading},
		">Done<":     {reading: reading, known: true, st: setupState{Count: yoursettings.SetupLeft{Need: 6, NeedDone: 6}}},
		">3 left<":   {reading: reading, known: true, st: setupState{Count: yoursettings.SetupLeft{Need: 6, NeedDone: 3}}},
	} {
		browser, site, app := doneApp(t, "admin", requiredDone(), true, true)
		get(t, browser, site+"/r/acme/app/agents") // from here on their access is known
		app.frameAfterFn = firedAfter
		app.mu.Lock()
		app.frameSetups = map[string]*frameSetup{"acme/app": kept}
		app.mu.Unlock()
		_, page := get(t, browser, site+"/settings?repo=acme/app")
		if row := between(page, `id="feature-setup"`, `</a>`); !strings.Contains(row, want) {
			t.Errorf("want %s:\n%s", want, row)
		}
	}
}

// setupPlaces are the repository's tabs and the account menu of page.
func setupPlaces(t *testing.T, page string) (tabs, menu string) {
	t.Helper()
	tabs, menu = between(page, `<nav aria-label="Repository">`, `</nav>`), between(page, `id="account-menu"`, `</ul>`)
	if tabs == "" || menu == "" {
		t.Fatalf("no tabs or no account menu:\n%s", page)
	}
	return tabs, menu
}

// A page's frame is drawn before the person's access is known, so it tells
// nothing about the repository's setup.
func TestPageFrameTellsNothingAboutSetup(t *testing.T) {
	t.Parallel()

	browser, site, app := doneApp(t, "admin", requiredDone(), true, true)
	app.mu.Lock()
	app.frameSetups = map[string]*frameSetup{"acme/app": {known: true, st: setupState{Todo: 3}}}
	app.mu.Unlock()
	r := httptest.NewRequest(http.MethodGet, site+"/r/acme/app/merging", nil)
	for _, k := range browser.Jar.Cookies(r.URL) {
		r.AddCookie(k)
	}
	r.Pattern = "GET /r/{owner}/{name}/merging"
	r.SetPathValue("owner", "acme")
	r.SetPathValue("name", "app")
	for name, draw := range map[string]func(http.ResponseWriter){
		"slow page":       func(w http.ResponseWriter) { app.renderSoon(w, r) },
		"checking access": func(w http.ResponseWriter) { app.renderChecking(w, r, "acme/app", tabRules) },
	} {
		w := httptest.NewRecorder()
		draw(w)
		tabs, menu := setupPlaces(t, w.Body.String())
		if strings.Contains(tabs+menu, "Setup") {
			t.Errorf("%s: the frame says Setup:\n%s", name, tabs)
		}
	}
}

// A check that breaks once setup is done is one Needs-you item on the
// Overview, saying what and with one action that opens its card on Setup;
// All repositories and the bell count it as one item.
func TestSetupBreaksLaterIsNeedsYou(t *testing.T) {
	t.Parallel()

	tests := row(setupcheck.KeyTests, setupcheck.Problem, "Run your tests on pull requests")
	tests.Problem = "no_tests"
	browser, site, app := doneApp(t, "admin", append(requiredDone(), tests), true, true)

	st := app.setupStateFor(context.Background(), "acme/app")
	if !st.Done || st.Todo != 1 || st.Need == nil {
		t.Fatalf("state %+v, want done with one need", st)
	}
	want := setupNeed{Text: "Run your tests on pull requests", Action: "Fix it", Href: "/settings?repo=acme/app&open=setup#setup-tests"}
	if *st.Need != want {
		t.Errorf("need %+v, want %+v", *st.Need, want)
	}

	code, body := get(t, browser, site+"/r/acme/app/live")
	if code != http.StatusOK {
		t.Fatalf("%d\n%s", code, body)
	}
	needs := between(body, `id="waiting"`, `</section>`)
	has(t, needs, `Run your tests on pull requests</h3>`, `href="/settings?repo=acme/app&amp;open=setup#setup-tests">Fix it</a>`)
	if strings.Contains(needs, "Finish setup") {
		t.Errorf("setup is done, but Needs you says to finish it:\n%s", needs)
	}
	if strings.Count(needs, `<li class="today-need"`) != 1 {
		t.Errorf("Needs you doesn't count one item:\n%s", needs)
	}

	// What the bell counts (bellFor) and All repositories list: one item.
	if n := needsList(context.Background(), app, httptest.NewRequest(http.MethodGet, "/", nil), []string{"acme/app"}, nil).Count(); n != 1 {
		t.Errorf("the bell counts %d items, want 1", n)
	}
	o := app.orgPage(context.Background(), []string{"acme/app"})
	lines := append(o.NeedsYou, o.NeedsMore...)
	if len(lines) != 1 || !strings.Contains(lines[0].Text, "Run your tests on pull requests") || lines[0].Link != want.Href {
		t.Errorf("All repositories lists %+v", lines)
	}
}

// #609: Setup isn't done where it is known that no tests run, so its tab
// stays and the page never says "Setup is done".
func TestSetupNotDoneWithNoTests(t *testing.T) {
	t.Parallel()

	tests := row(setupcheck.KeyTests, setupcheck.Problem, "Run your tests on pull requests")
	tests.Problem = "no_tests"
	files := row(setupcheck.KeyRepoFiles, setupcheck.Optional, "Repository files")
	files.Files = &setupcheck.RepoFilesFound{Kinds: []setupcheck.RepoFile{{Kind: "ci_tests", Status: setupcheck.FileMissing}}}
	browser, site, app := doneApp(t, "admin", append(requiredDone(), tests, files), true, true)
	if st := app.setupStateFor(context.Background(), "acme/app"); st.Done || st.Todo == 0 {
		t.Fatalf("state %+v, want not done", st)
	}
	code, body := get(t, browser, site+"/settings?repo=acme/app&open=setup")
	if code != http.StatusOK {
		t.Fatalf("%d", code)
	}
	if strings.Contains(body, "Setup is done") {
		t.Error("the page says Setup is done")
	}
	inOrder(t, body, `id="setup-step-4"`, "Run your tests on pull requests", ">To do<", `id="setup-tests"`, `id="setup-other"`)
	if n := strings.Count(body, `id="setup-tests"`); n != 1 {
		t.Errorf("the tests' card is on the page %d times", n)
	}
}

// Before the steps are done, a check to do stays "Finish setup" (the tab
// shows it); several checks after setup is done are one item that opens
// Setup.
func TestSetupNeedOf(t *testing.T) {
	t.Parallel()

	tests := row(setupcheck.KeyTests, setupcheck.Problem, "Run your tests on pull requests")
	alerts := row(setupcheck.KeyAlerts, setupcheck.Problem, "Security alerts are off")
	cases := []struct {
		name     string
		problems []setupcheck.Row
		todo     int
		want     *setupNeed
	}{
		{"nothing", nil, 0, nil},
		{"one", []setupcheck.Row{tests}, 1, &setupNeed{Text: "Run your tests on pull requests", Action: "Fix it", Href: "/settings?repo=acme/app&open=setup#setup-tests"}},
		{"two", []setupcheck.Row{tests, alerts}, 2, &setupNeed{Text: "2 Setup checks need you", Action: "Open Setup", Href: "/settings?repo=acme/app&open=setup"}},
		// Counted without a card of its own (the status issue, say).
		{"one without a card", nil, 1, &setupNeed{Text: "1 Setup check needs you", Action: "Open Setup", Href: "/settings?repo=acme/app&open=setup"}},
	}
	for _, c := range cases {
		got := setupNeedOf("acme/app", c.problems, c.todo)
		if (got == nil) != (c.want == nil) || got != nil && *got != *c.want {
			t.Errorf("%s: got %+v, want %+v", c.name, got, c.want)
		}
	}

	// Not done yet: no need, the "Finish setup" line stays.
	_, _, app := doneApp(t, "admin", append(requiredDone()[:3], tests), true, true)
	if st := app.setupStateFor(context.Background(), "acme/app"); st.Done || st.Need != nil || st.Todo == 0 {
		t.Errorf("state %+v, want not done, a count and no need", st)
	}
}

// The tab's "done" is the Setup page's: every step the page marks to do
// that isn't optional keeps the tab.
func TestFlowStepsDoneAgreesWithPage(t *testing.T) {
	t.Parallel()

	all := append(requiredDone(), setupcheck.Row{Key: keyAgentsTakeTasks, State: setupcheck.Done, Title: "Agents take tasks"})
	if !flowDone(all, firstRunSeenDone, false) {
		t.Error("every step done isn't done")
	}
	if flowDone(all, nil, false) {
		t.Error("done without the first run")
	}
	for i := range all {
		if all[i].Key == setupcheck.KeyTaskLabel {
			continue // Turn tasks on is done by the first run too, as on the page
		}
		less := append(append([]setupcheck.Row{}, all[:i]...), all[i+1:]...)
		d := flowOf(less, false)
		if flowDone(less, firstRunSeenDone, false) {
			t.Errorf("done without %s (page: %s)", all[i].Key, d.Progress)
		}
	}
}

// An optional Setup step that is to do isn't a thing that needs you (#3746):
// no warning banner, nothing counted, only a quiet suggestion.
func TestOptionalSetupStepDoesNotNeedYou(t *testing.T) {
	t.Parallel()

	usage := row(setupcheck.KeyUsageReport, setupcheck.Problem, "Set up the usage report")
	usage.Problem = "usage_none"
	browser, site, app := doneApp(t, "admin", append(requiredDone(), usage), true, true)

	st := app.setupStateFor(context.Background(), "acme/app")
	if !st.Done || st.Todo != 1 || st.Req != 0 || st.Need != nil {
		t.Fatalf("state %+v, want one to do that doesn't need you", st)
	}
	code, body := get(t, browser, site+"/r/acme/app/live")
	if code != http.StatusOK {
		t.Fatalf("%d\n%s", code, body)
	}
	needs := between(body, `id="waiting"`, `</section>`)
	has(t, needs, "1 suggestion, no rush", ">Usage reports</a>", "What needs you next shows up here.")
	if strings.Contains(body, "1 thing needs you") || strings.Contains(body, "things need you") {
		t.Errorf("the banner says something needs you:\n%s", body)
	}
}

// With one thing that needs you, the banner names it with its action; with
// several, the first and "and N more".
func TestBannerNamesFirstNeed(t *testing.T) {
	t.Parallel()

	d := liveData{Repo: "acme/app", Waiting: 1, Top: &overviewCard{Facts: factsNeeds},
		SetupTodo: 1, Over: overview{SetupReq: 1, SetupNeed: &setupNeed{Text: "Run your tests on pull requests", Action: "Fix it", Href: "/settings?repo=acme/app&open=setup#setup-tests"}}}
	n := d.FirstNeed()
	if n == nil || n.Text != "Run your tests on pull requests" || n.Action != "Fix it" || n.Href != "/settings?repo=acme/app&open=setup#setup-tests" {
		t.Fatalf("first need %+v", n)
	}
	if d.NeedsMore() != 0 {
		t.Errorf("more %d, want 0", d.NeedsMore())
	}
	d.Waiting = 3
	d.Held = []heldRow{{Ref: "#9"}}
	if n := d.FirstNeed(); n == nil || !strings.HasPrefix(n.Text, "#9") {
		t.Errorf("first need %+v, want the held task before setup", n)
	}
	if d.NeedsMore() != 2 {
		t.Errorf("more %d, want 2", d.NeedsMore())
	}
}

// #3762: with the usage hook already on the default branch, the runs from
// before the first report aren't counted, "Add the usage report" isn't
// offered, and the row says "Installed: ... since <date>".
func TestSetupUsageHookInstalled(t *testing.T) {
	t.Parallel()
	hookFiles := func() *mapFiles {
		f := &mapFiles{}
		f.set("c1", map[string]string{
			usageHookPath:     "#!/bin/sh\n",
			usageSettingsPath: `{"hooks":{"Stop":[{"hooks":[{"command":"sh \"$CLAUDE_PROJECT_DIR/.claude/hooks/mergepace-usage.sh\""}]}]}}`,
		})
		return f
	}
	// 20 runs; the newest 3 reported (the hook came after the rest).
	site, app, browser := usageSetupApp(t, "admin", nil, "", 20, 3, 0)
	app.ChangeHost = newFakeChanges(map[string]string{usageSettingsPath: `{}`})
	app.RepoFiles = hookFiles()
	_, body := get(t, browser, site.URL+"/settings?repo=acme/app&open=setup")
	if !strings.Contains(body, "Installed: 3 of 3 runs since ") || !strings.Contains(body, "reported how much they used. Last run reported: yes") {
		t.Errorf("the row isn't done since the first report:\n%s", body)
	}
	if strings.Contains(body, "Add the usage report") || strings.Contains(body, "Set up the usage report") {
		t.Error("the page still asks to add the usage report")
	}

	// The same runs without the hook on the default branch: the old runs
	// count, and the button is offered.
	site, app, browser = usageSetupApp(t, "admin", nil, "", 20, 3, 0)
	app.ChangeHost = newFakeChanges(map[string]string{usageSettingsPath: `{}`})
	app.RepoFiles = &mapFiles{head: "c1", files: map[string]string{}}
	_, body = get(t, browser, site.URL+"/settings?repo=acme/app&open=setup")
	if !strings.Contains(body, "how much 17 of 20 runs in the last 7 days used") || !strings.Contains(body, ">Add the usage report</button>") {
		t.Errorf("without the hook the row isn't a problem with the button:\n%s", body)
	}

	// Runs since the first report that didn't report still count: 3 of 4.
	site, app, browser = usageSetupApp(t, "admin", nil, "", 20, 3, 0)
	app.ChangeHost = newFakeChanges(map[string]string{usageSettingsPath: `{}`})
	app.RepoFiles = hookFiles()
	db := app.Usage.(*usageSetupDB)
	db.reports = []store.UsageReport{db.reports[0], db.reports[2]} // the middle run didn't report
	_, body = get(t, browser, site.URL+"/settings?repo=acme/app&open=setup")
	if !strings.Contains(body, "how much 1 of 3 runs since ") || strings.Contains(body, ">Add the usage report</button>") {
		t.Errorf("a run since the first report that didn't report isn't counted, or the button shows:\n%s", body)
	}
}
