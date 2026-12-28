package web

import (
	"context"
	"errors"
	"html"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/setupcheck"
)

// #2389: with the planner on and no launcher serving the planner role,
// Setup shows "Turn on a planner agent" (counted in the tab's badge), with
// one link to the Agents tab. A launcher serving the planner, the planner
// off, or launchers or settings Mergepace can't read show nothing.
func TestSetupPlannerAgentRow(t *testing.T) {
	t.Parallel()

	h := newDispatchHost(t)
	app, ctx := h.app, context.Background()
	db := &fakeLaunchers{saved: map[string]launcher.Launcher{"l-aa01": {ID: "l-aa01", Repo: "acme/app", Roles: []launcher.Role{launcher.RoleBuilder, launcher.RoleReviewer}, RunsAs: "octo"}}}
	app.Launch.Store = db
	if app.plannerAgentNeeded(ctx, "acme/app") {
		t.Fatal("planner off: row shown")
	}
	app.Router.Config.Planner = config.PlannerQuestions
	if !app.plannerAgentNeeded(ctx, "acme/app") {
		t.Fatal("planner on, no launcher plans: no row")
	}
	app.Setup = &fakeSetup{ok: true, checked: setupChecked, rows: []setupcheck.Row{row(setupcheck.KeyInstalled, setupcheck.Done, "Mergepace is installed")}}
	if n, _ := app.setupTab(ctx, "acme/app"); n != 1 {
		t.Fatalf("badge counts %d, want 1", n)
	}
	d := setupRows("https://github.com", "acme/app", "", []setupcheck.Row{plannerAgentRow}, setupCan{}, nil)
	if len(d.Todo) != 1 || len(d.Todo[0].Links) != 1 || d.Todo[0].Links[0].Href != "/r/acme/app/agents?open=addagent#planner-agent" || !d.Todo[0].Links[0].Primary {
		t.Fatalf("card %+v, want one filled link to the Agents tab", d.Todo)
	}

	db.saved["l-aa02"] = launcher.Launcher{ID: "l-aa02", Repo: "acme/app", Role: launcher.RolePlanner}
	if app.plannerAgentNeeded(ctx, "acme/app") {
		t.Fatal("a launcher serves the planner: row shown")
	}
	delete(db.saved, "l-aa02")
	db.down = true
	if app.plannerAgentNeeded(ctx, "acme/app") {
		t.Fatal("launchers unread: row shown")
	}
	db.down = false
	app.Router.ConfigFor = func(string) (config.Config, error) { return config.Config{}, errors.New("down") }
	if app.plannerAgentNeeded(ctx, "acme/app") {
		t.Fatal("settings unread: row shown")
	}
}

// #2389: with the planner off, Setup suggests "Answer questions" only once
// a question from an account with write access has waited more than an
// hour; never while the planner is on, and never for a question from an
// account without write access.
func TestSetupPlannerSuggestion(t *testing.T) {
	t.Parallel()

	for name, c := range map[string]struct {
		perm    string
		ago     time.Duration
		planner string
		want    bool
	}{
		"waited over an hour":  {"write", -61 * time.Minute, config.PlannerOff, true},
		"waited under an hour": {"write", -59 * time.Minute, config.PlannerOff, false},
		"planner on":           {"write", -3 * time.Hour, config.PlannerQuestions, false},
		"no write access":      {"read", -3 * time.Hour, config.PlannerOff, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newDispatchHost(t)
			h.set(func() {
				h.issues = []string{`{"number":11,"title":"Asked","body":"Paths: x/**","labels":[{"name":"needs-answer"}]}`}
				h.notes[11] = "[" + note("boss", "Question: which way?", c.ago, false) + "]"
				h.perms["boss"] = c.perm
			})
			h.app.Router.Config.Planner = c.planner
			if got := h.app.plannerSuggested(context.Background(), "acme/app"); got != c.want {
				t.Fatalf("suggested %v, want %v", got, c.want)
			}
		})
	}

	d := setupRows("https://github.com", "acme/app", "", []setupcheck.Row{plannerSuggestRow}, setupCan{}, nil)
	if len(d.Todo) != 0 || len(d.Optional) != 1 || len(d.Optional[0].Links) != 1 || d.Optional[0].Links[0].Href != "/r/acme/app/agents?open=planner" {
		t.Fatalf("rows %+v, want one optional card linking to the planner setting", d)
	}
}

// While in Watch only, Setup's last card asks one question: "Let agents
// take tasks now" (filled, with its "Looser:" line) or "Just watch first".
func TestSetupAgentsTakeTasksCard(t *testing.T) {
	t.Parallel()

	srv, _, _, c, f := takeTasksSite(t)
	looser := settings.ModeLooser(settings.ModeWatch, settings.ModeHandOut)
	if len(looser) != 1 {
		t.Fatalf("looser lines %q", looser)
	}
	_, body := get(t, c, srv.URL+"/settings?repo=acme/app&open=setup")
	inOrder(t, body, "Still checking: three needed steps left", `<div class="card" id="agents-take-tasks"`, "<h4>Agents take tasks</h4>",
		"Mergepace is only watching: your tasks wait", html.EscapeString(looser[0]),
		`action="/r/acme/app/setup/agents-take-tasks"`, `name="confirm" value="`+html.EscapeString(looserKey(looser))+`"`, `class="primary">Let agents take tasks now</button>`,
		`action="/r/acme/app/setup/watch-first"`, `class="secondary">Just watch first</button>`)
	if !strings.Contains(body, ">3 left<") {
		t.Fatalf("the step isn't counted on the tab\n%s", body)
	}

	// It is the last card: after the steps to do and those still being read.
	tests := row(setupcheck.KeyTests, setupcheck.Problem, "Run your tests on pull requests")
	tests.Problem = "no_tests"
	f.mu.Lock()
	f.rows = append(f.rows, tests, setupcheck.Row{Key: setupcheck.KeyEvents, State: setupcheck.Unknown, Title: "GitHub reaches Mergepace", Detail: "Couldn't be read."})
	f.mu.Unlock()
	_, body = get(t, c, srv.URL+"/settings?repo=acme/app&open=setup")
	inOrder(t, body, `id="agents-take-tasks"`, "Let agents take tasks now", "Run your tests on pull requests", "GitHub reaches Mergepace")
}

// Someone who isn't an admin sees the card without its buttons, told who
// can turn it on, and can't press them.
func TestSetupAgentsTakeTasksNotAdmin(t *testing.T) {
	t.Parallel()

	srv, app, h, c, _ := takeTasksSite(t)
	h.prHost.mu.Lock()
	h.octo = "write"
	h.prHost.mu.Unlock()
	_, body := get(t, c, srv.URL+"/settings?repo=acme/app&open=setup")
	inOrder(t, body, `id="agents-take-tasks"`, "Agents take tasks", "Only the repository&#39;s admins can turn it on.")
	if strings.Contains(body, "/setup/agents-take-tasks") || strings.Contains(body, "/setup/watch-first") {
		t.Fatalf("a writer sees the buttons\n%s", body)
	}
	confirm := url.Values{"confirm": {looserKey(settings.ModeLooser(settings.ModeWatch, settings.ModeHandOut))}}
	for _, action := range []string{"agents-take-tasks", "watch-first"} {
		if code, _, body := pressForm(t, c, srv.URL, action, confirm, ""); code != http.StatusForbidden || !strings.Contains(body, "Only the repository&#39;s admins can do this.") {
			t.Fatalf("%s: %d\n%s", action, code, body)
		}
	}
	if st := app.Settings.For("acme/app"); st.ModeNow() != settings.ModeWatch || len(st.PutOff) != 0 {
		t.Fatalf("a writer changed it: %s %q", st.ModeNow(), st.PutOff)
	}
}

// "Let agents take tasks now" sets Hand out work as the Rules page does:
// only with its "Looser:" line confirmed, never with a key, recorded as a
// change of mode by the admin. The card is then done.
func TestSetupAgentsTakeTasksNow(t *testing.T) {
	t.Parallel()

	srv, app, _, c, f := takeTasksSite(t)
	mode := func() string { return app.Settings.For("acme/app").ModeNow() }
	confirm := url.Values{"confirm": {looserKey(settings.ModeLooser(settings.ModeWatch, settings.ModeHandOut))}}

	if code, _, _ := pressForm(t, c, srv.URL, "agents-take-tasks", confirm, "tok"); code != http.StatusForbidden || mode() != settings.ModeWatch {
		t.Fatalf("a key: %d %s", code, mode())
	}
	if code, _, body := pressForm(t, c, srv.URL, "agents-take-tasks", url.Values{"confirm": {"Looser: something else"}}, ""); code != http.StatusConflict || mode() != settings.ModeWatch ||
		!strings.Contains(body, "Nothing was changed: what Mergepace does changed meanwhile.") {
		t.Fatalf("not confirmed: %d %s\n%s", code, mode(), body)
	}
	code, loc, body := pressForm(t, c, srv.URL, "agents-take-tasks", confirm, "")
	if code != http.StatusSeeOther || loc != "/settings?repo=acme/app&open=setup&saved=mode#agents-take-tasks" || mode() != settings.ModeHandOut {
		t.Fatalf("take tasks: %d %q %s\n%s", code, loc, mode(), body)
	}
	if f.count() != 0 {
		t.Fatalf("checked GitHub again %d times for a Mergepace setting", f.count())
	}
	evs := kindEvents(app, events.ModeChanged)
	if len(evs) != 1 || evs[0].Detail != "watch_only hand_out_work" || evs[0].Agent != "octo" {
		t.Fatalf("events %+v", evs)
	}
	_, body = get(t, c, srv.URL+"/settings?repo=acme/app&open=setup")
	inOrder(t, body, "Still checking: two needed steps left", `<li class="ui-row" id="agents-take-tasks"`, "Agents take tasks; people merge.", `href="/r/acme/app/merging?open=who"`)
	if strings.Contains(body, "Let agents take tasks now") || strings.Contains(body, "Setup (") {
		t.Fatalf("the step still offers its buttons or counts\n%s", body)
	}
	setModeForTest(t, app, "acme/app", settings.ModeFull)
	if _, body = get(t, c, srv.URL+"/settings?repo=acme/app&open=setup"); !strings.Contains(body, "Agents take tasks and merge what the merge rules allow.") {
		t.Fatalf("Full isn't named\n%s", body)
	}
}

// "Just watch first" keeps Watch only and marks the card done; it still
// offers "Let agents take tasks now" there.
func TestSetupAgentsTakeTasksWatchFirst(t *testing.T) {
	t.Parallel()

	srv, app, _, c, _ := takeTasksSite(t)
	code, loc, body := pressForm(t, c, srv.URL, "watch-first", nil, "")
	if code != http.StatusSeeOther || loc != "/settings?repo=acme/app&open=setup&saved=mode#agents-take-tasks" {
		t.Fatalf("watch first: %d %q\n%s", code, loc, body)
	}
	if st := app.Settings.For("acme/app"); st.ModeNow() != settings.ModeWatch || !slices.Equal(st.PutOff, []string{keyAgentsTakeTasks}) || st.UpdatedBy != "octo" {
		t.Fatalf("watch first saved %s %q by %q", st.ModeNow(), st.PutOff, st.UpdatedBy)
	}
	_, body = get(t, c, srv.URL+"/settings?repo=acme/app&open=setup")
	inOrder(t, body, "Still checking: two needed steps left", `<li class="ui-row" id="agents-take-tasks"`, "You chose to watch first",
		`action="/r/acme/app/setup/agents-take-tasks"`, `name="confirm"`, "Let agents take tasks now")
	if strings.Contains(body, "Just watch first") || strings.Contains(body, "Setup (") {
		t.Fatalf("the step is still to do\n%s", body)
	}
	confirm := url.Values{"confirm": {looserKey(settings.ModeLooser(settings.ModeWatch, settings.ModeHandOut))}}
	if code, _, _ := pressForm(t, c, srv.URL, "agents-take-tasks", confirm, ""); code != http.StatusSeeOther || app.Settings.For("acme/app").ModeNow() != settings.ModeHandOut {
		t.Fatalf("take tasks after watching first: %d", code)
	}
	// Agents take tasks now: there is nothing to watch first.
	if code, _, body := pressForm(t, c, srv.URL, "watch-first", nil, ""); code != http.StatusConflict || !strings.Contains(body, "agents already take tasks here") {
		t.Fatalf("watch first while handing out: %d\n%s", code, body)
	}
}

// A mode Mergepace can't read counts as Watch only: the step is to do,
// without buttons, and pressing one changes nothing.
func TestSetupAgentsTakeTasksUnreadableMode(t *testing.T) {
	t.Parallel()

	srv, app, _, c, _ := takeTasksSite(t)
	setModeForTest(t, app, "acme/app", settings.ModeFull)
	app.SettingsReady = func() bool { return false }
	_, body := get(t, c, srv.URL+"/settings?repo=acme/app&open=setup")
	inOrder(t, body, `id="agents-take-tasks"`, "Mergepace can&#39;t read what it may do here just now")
	if strings.Contains(body, "/setup/agents-take-tasks") || strings.Contains(body, "Agents take tasks and merge") || !strings.Contains(body, ">3 left<") {
		t.Fatalf("an unreadable mode isn't counted as Watch only\n%s", body)
	}
	confirm := url.Values{"confirm": {looserKey(settings.ModeLooser(settings.ModeWatch, settings.ModeHandOut))}}
	if code, _, _ := pressForm(t, c, srv.URL, "agents-take-tasks", confirm, ""); code != http.StatusServiceUnavailable {
		t.Fatalf("take tasks while unreadable: %d", code)
	}
	if code, _, _ := pressForm(t, c, srv.URL, "watch-first", nil, ""); code != http.StatusServiceUnavailable {
		t.Fatalf("watch first while unreadable: %d", code)
	}
	if st := app.Settings.For("acme/app"); st.Mode != settings.ModeFull || len(st.PutOff) != 0 {
		t.Fatalf("changed while unreadable: %q %q", st.Mode, st.PutOff)
	}
}

// A server that keeps every repository in Watch only: nothing to press,
// so the step is an info line under Done, not a step left.
func TestSetupAgentsTakeTasksLockedByServer(t *testing.T) {
	t.Parallel()

	app := fileModeSite(t, settings.ModeWatch, "locked")
	r, ok := app.agentsTakeTasksRow(context.Background(), "acme/app", nil)
	if !ok || r.State != setupcheck.Done || r.Problem != takeTasksLocked || !strings.Contains(r.Detail, "Locked by this server's settings") {
		t.Fatalf("locked: %v %+v", ok, r)
	}
	d := setupRows("https://github.com", "acme/app", "", []setupcheck.Row{r}, setupCan{Edit: true}, nil)
	if len(d.Todo) != 0 || len(d.Done) != 1 || len(d.Done[0].Links) != 0 || d.Headline != "All set" {
		t.Fatalf("locked row: %q %+v", d.Headline, d.Done)
	}
}

// Setup's merge step offers Security basics + Tests with code ticked:
// pressing "Require it" with it ticked adds both packs in one choice;
// unticked adds nothing.
func TestSetupOffersStarterPacks(t *testing.T) {
	t.Parallel()
	rows := []setupcheck.Row{requireRow("ready"), row(setupcheck.KeyInstalled, setupcheck.Done, "Mergepace is installed")}
	f := &refreshingSetup{fakeSetup: fakeSetup{ok: true, checked: setupChecked, rows: rows}}
	srv, app, _, c := setupSite(t, f)
	_, body := get(t, c, srv.URL+"/settings?repo=acme/app&open=setup")
	inOrder(t, body, "Require it", `name="starter" value="yes" checked`, "Security basics + Tests with code")
	// The design's check pages don't reach this row, so check its words
	// here (#290).
	offer := body[strings.Index(body, `name="starter"`):]
	if w := shownWords(offer[:strings.Index(offer, "</form>")]); len(w) != 0 {
		t.Errorf("the Require it row shows %q, words the design keeps off screen", w)
	}

	post := func(form url.Values) int {
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/r/acme/app/setup/require", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", srv.URL)
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	blocks := func() int {
		n := 0
		app.Settings.Update("acme/app", func(st *settings.Settings) { n = len(st.AgentRules) })
		return n
	}
	if post(url.Values{}); blocks() != 0 {
		t.Fatalf("unticked added %d blocks", blocks())
	}
	post(url.Values{"starter": {"yes"}})
	var st settings.Settings
	app.Settings.Update("acme/app", func(s *settings.Settings) { st = *s })
	if len(st.AgentRules) != 4 {
		t.Fatalf("blocks: %d, want Security basics (3) and Tests with code (1)", len(st.AgentRules))
	}
	_, body = get(t, c, srv.URL+"/settings?repo=acme/app&open=setup")
	if strings.Contains(body, `name="starter"`) {
		t.Error("the offer shows again once both packs are on")
	}
}
