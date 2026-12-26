package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/setupcheck"
	"github.com/mergepace/mergepace/internal/store"
)

// setupTabLink is the Setup tab in the repository's tabs; setupMenuItem is
// "Set up" in the account menu (#3357).
const (
	setupTabLink  = `<a href="/r/acme/app/setup" `
	setupMenuItem = `<a role="menuitem" href="/r/acme/app/setup"`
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

// With every required step done the Setup tab leaves the tabs and the
// account menu has "Set up"; with any one of them not done (or not known)
// the tab stays and the menu has no "Set up". Read-only viewers see the
// same tabs.
func TestSetupLeavesTabsWhenDone(t *testing.T) {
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
			for _, path := range []string{"/r/acme/app/rules", "/r/acme/app/setup"} {
				code, body := get(t, browser, site+path)
				if code != http.StatusOK {
					t.Fatalf("%s: %d\n%s", path, code, body)
				}
				tabs := between(body, `<nav aria-label="Repository">`, `</nav>`)
				if tabs == "" {
					t.Fatalf("%s: no tabs\n%s", path, body)
				}
				menu := between(body, `id="account-menu"`, `</ul>`)
				if c.gone {
					if strings.Contains(tabs, setupTabLink) {
						t.Errorf("%s: the Setup tab shows once setup is done:\n%s", path, tabs)
					}
					if !strings.Contains(menu, setupMenuItem) || !strings.Contains(menu, ">Set up</a>") {
						t.Errorf(`%s: the account menu has no "Set up":`+"\n%s", path, menu)
					}
				} else {
					if !strings.Contains(tabs, setupTabLink) {
						t.Errorf("%s: the Setup tab is gone while a step is to do:\n%s", path, tabs)
					}
					if strings.Contains(menu, setupMenuItem) {
						t.Errorf(`%s: the account menu has "Set up" while the tab shows:`+"\n%s", path, menu)
					}
				}
			}
		})
	}
}

// The Setup tab shows only when a step is known to be left. While a page
// can't tell yet (its first read after a restart runs on), only the account
// menu has Setup, so the tab never comes and goes once setup is done.
func TestSetupTabOnlyWhenAStepIsKnownLeft(t *testing.T) {
	t.Parallel()

	reading := make(chan struct{}) // a read that never ends
	for name, c := range map[string]struct {
		kept frameSetup
		tab  string // "" for none
	}{
		"not known yet":         {frameSetup{reading: reading}, ""},
		"done when last read":   {frameSetup{reading: reading, known: true, st: setupState{Done: true}}, ""},
		"3 left when last read": {frameSetup{reading: reading, known: true, st: setupState{Todo: 3}}, "Setup (3)"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			browser, site, app := doneApp(t, "admin", requiredDone(), true, true)
			var late atomic.Bool
			app.frameAfterFn = func(d time.Duration) <-chan time.Time {
				if late.Load() {
					return firedAfter(d)
				}
				return nil
			}
			get(t, browser, site+"/r/acme/app/team") // from here on their access is known
			late.Store(true)
			app.mu.Lock()
			app.frameSetups = map[string]*frameSetup{"acme/app": &c.kept}
			app.mu.Unlock()

			_, page := get(t, browser, site+"/r/acme/app/rules")
			tabs, menu := setupPlaces(t, page)
			if c.tab == "" && (strings.Contains(tabs, setupTabLink) || !strings.Contains(menu, setupMenuItem)) {
				t.Errorf("the Setup tab shows, or no Set up in the menu:\n%s", tabs)
			}
			if c.tab != "" && (!strings.Contains(tabs, c.tab) || strings.Contains(menu, setupMenuItem)) {
				t.Errorf("no tab %q:\n%s", c.tab, tabs)
			}
		})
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
// nothing about the repository's setup: no tab and no number, only the
// menu's "Set up".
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
		if strings.Contains(tabs, "Setup") || !strings.Contains(menu, setupMenuItem) {
			t.Errorf("%s: the Setup tab shows, or no Set up in the menu:\n%s", name, tabs)
		}
	}
}

// Without an account menu (no sign-in), the Setup tab stays even when
// setup is done: it is the only way to Setup then.
func TestSetupTabStaysWithoutAccountMenu(t *testing.T) {
	t.Parallel()

	_, app := connectorApp(t, "admin")
	app.Setup = &fakeSetup{ok: true, checked: setupChecked, rows: requiredDone()}
	app.firstLabels.noteDone("acme/app")
	setModeForTest(t, app, "acme/app", settings.ModeHandOut)
	if st := app.setupStateFor(context.Background(), "acme/app"); !st.Done {
		t.Fatalf("setup isn't done: %+v", st)
	}
	d := app.page(httptest.NewRequest(http.MethodGet, "/r/acme/app/rules", nil), pageData{Repo: "acme/app", Tab: tabRules})
	if d.Head.Who != "" {
		t.Fatalf("signed in without a session: %q", d.Head.Who)
	}
	if d.SetupInMenu {
		t.Error("the tab leaves although there is no account menu to reach Setup from")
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
	want := setupNeed{Text: "Run your tests on pull requests", Action: "Fix it", Href: "/r/acme/app/setup#setup-tests"}
	if *st.Need != want {
		t.Errorf("need %+v, want %+v", *st.Need, want)
	}

	code, body := get(t, browser, site+"/r/acme/app/live")
	if code != http.StatusOK {
		t.Fatalf("%d\n%s", code, body)
	}
	needs := between(body, `id="waiting"`, `</section>`)
	has(t, needs, `Run your tests on pull requests</h3>`, `href="/r/acme/app/setup#setup-tests">Fix it</a>`)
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
	code, body := get(t, browser, site+"/r/acme/app/setup")
	if code != http.StatusOK {
		t.Fatalf("%d", code)
	}
	if strings.Contains(body, "Setup is done") {
		t.Error("the page says Setup is done")
	}
	inOrder(t, body, `id="setup-step-4"`, "4. Run your tests on pull requests", ">To do<", `id="setup-tests"`, `id="setup-step-5"`, `id="setup-other"`)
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
		{"one", []setupcheck.Row{tests}, 1, &setupNeed{Text: "Run your tests on pull requests", Action: "Fix it", Href: "/r/acme/app/setup#setup-tests"}},
		{"two", []setupcheck.Row{tests, alerts}, 2, &setupNeed{Text: "2 Setup checks need you", Action: "Open Set up", Href: "/r/acme/app/setup"}},
		// Counted without a card of its own (the status issue, say).
		{"one without a card", nil, 1, &setupNeed{Text: "1 Setup check needs you", Action: "Open Set up", Href: "/r/acme/app/setup"}},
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
	if !flowStepsDone("acme/app", "https://github.com", all, nil, firstRunSeenDone) {
		t.Error("every step done isn't done")
	}
	if flowStepsDone("acme/app", "https://github.com", all, nil, nil) {
		t.Error("done without the first run")
	}
	for i := range all {
		if all[i].Key == setupcheck.KeyTaskLabel {
			continue // Turn tasks on is done by the first run too, as on the page
		}
		less := append(append([]setupcheck.Row{}, all[:i]...), all[i+1:]...)
		d := flowOf(less, false)
		if flowStepsDone("acme/app", "https://github.com", less, nil, firstRunSeenDone) {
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
	has(t, needs, "1 suggestion, no rush", "Optional:", "What needs you next shows up here.")
	if strings.Contains(body, "1 thing needs you") || strings.Contains(body, "things need you") {
		t.Errorf("the banner says something needs you:\n%s", body)
	}
}

// With one thing that needs you, the banner names it with its action; with
// several, the first and "and N more".
func TestBannerNamesFirstNeed(t *testing.T) {
	t.Parallel()

	d := liveData{Repo: "acme/app", Waiting: 1, Top: &overviewCard{Facts: factsNeeds},
		SetupTodo: 1, Over: overview{SetupReq: 1, SetupNeed: &setupNeed{Text: "Run your tests on pull requests", Action: "Fix it", Href: "/r/acme/app/setup#setup-tests"}}}
	n := d.FirstNeed()
	if n == nil || n.Text != "Run your tests on pull requests" || n.Action != "Fix it" || n.Href != "/r/acme/app/setup#setup-tests" {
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
	_, body := get(t, browser, site.URL+"/r/acme/app/setup")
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
	_, body = get(t, browser, site.URL+"/r/acme/app/setup")
	if !strings.Contains(body, "how much 17 of 20 runs in the last 7 days used") || !strings.Contains(body, ">Add the usage report</button>") {
		t.Errorf("without the hook the row isn't a problem with the button:\n%s", body)
	}

	// Runs since the first report that didn't report still count: 3 of 4.
	site, app, browser = usageSetupApp(t, "admin", nil, "", 20, 3, 0)
	app.ChangeHost = newFakeChanges(map[string]string{usageSettingsPath: `{}`})
	app.RepoFiles = hookFiles()
	db := app.Usage.(*usageSetupDB)
	db.reports = []store.UsageReport{db.reports[0], db.reports[2]} // the middle run didn't report
	_, body = get(t, browser, site.URL+"/r/acme/app/setup")
	if !strings.Contains(body, "how much 1 of 3 runs since ") || strings.Contains(body, ">Add the usage report</button>") {
		t.Errorf("a run since the first report that didn't report isn't counted, or the button shows:\n%s", body)
	}
}
