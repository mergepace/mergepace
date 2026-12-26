package web

import (
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/web/ui"
)

// Work, and a task in a side panel (docs/design/lean/README.md).

// taskPanelSite has one task at work (#41), and its pull request 7 open.
func taskPanelSite(t *testing.T) (site string, app *Server, c *http.Client) {
	t.Helper()
	srv, app, h, c := signedInMergeSite(t)
	h.mu.Lock()
	h.octo = "write"
	h.mu.Unlock()
	at := app.Now().Add(-2 * time.Hour)
	taken := events.Event{At: at, Repo: "acme/app", Kind: events.ClaimGranted, Agent: "octo/builder-a", Task: "#41"}
	opened := taken
	opened.At, opened.Kind, opened.Agent, opened.PR = at.Add(time.Minute), events.PROpened, "", 7
	app.Why = fakeWhy{evs: []events.Event{taken, opened}}
	seedCards(app, liveData{Repo: "acme/app", Over: overview{Pulls: []overviewPull{
		{Number: 7, Title: "Handle organizations that have no owner", Link: "https://github.com/acme/app/pull/7", Phase: stats.PhaseTests, State: "Tests running", Tasks: []int{41}},
	}}})
	return srv.URL, app, c
}

// Where tasks come from, and their order, are four buttons on one line above
// the board; each says what is in force and opens its panel. Add a task is in
// the page's head.
func TestSourcesSitAboveTheBoard(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	seedCards(p.app, liveData{Repo: "acme/app", Queue: []route.Queued{{Task: route.Task{Ref: "#5", Title: "Faster sign-in page"}}}})
	_, page := get(t, p.c, p.srv.URL+"/r/acme/app/tasks")
	page = html.UnescapeString(page)
	inOrder(t, page, "<h1>Work</h1>", "What is being done, and where do tasks come from?", "</header>",
		`<nav class="mp-chips" aria-label="Tasks come from">`, "Tasks come from",
		`id="feature-issues"`, `hx-get="/r/acme/app/panel/issues"`, "GitHub issues", ">On<",
		`id="feature-trackers"`, `hx-get="/r/acme/app/panel/trackers"`,
		`id="feature-errors"`, "Errors from your app", ">Off<",
		`id="feature-order"`, "Order", "The oldest first", "</nav>", `id="work-board"`, "Faster sign-in page")
	if n := strings.Count(page, `<a class="mp-feature"`); n != 4 {
		t.Errorf("%d buttons on the line, want 4", n)
	}
	p.save("order", url.Values{"focus": {"security\nnow"}})
	if body := p.open("order"); !strings.Contains(body, "security") {
		t.Fatalf("the order wasn't saved:\n%s", body)
	}
	_, page = get(t, p.c, p.srv.URL+"/r/acme/app/tasks")
	wantIn(t, "after a save", page, "security, now")
}

// A task and a pull request open in a panel from Today, Work, the Report and
// Needs you, and stay full pages at their own addresses, for links.
func TestTaskOpensInAPanel(t *testing.T) {
	t.Parallel()
	site, _, c := taskPanelSite(t)
	for _, path := range []string{"/r/acme/app/today", "/r/acme/app/tasks", "/r/acme/app/report", "/notifications"} {
		code, page := get(t, c, site+path)
		if code != http.StatusOK || !strings.Contains(page, `<main id="main" data-task-panels>`) {
			t.Errorf("%s: %d, links to tasks don't open a panel", path, code)
		}
		_, page = get(t, c, site+path+"?open=acme/app/pr/7")
		page = html.UnescapeString(page)
		inOrder(t, page, `<div id="panel" class="mp-panel" data-panel="acme/app/task/#41" data-self="/r/acme/app/task/%2341">`, "Handle organizations that have no owner</h2>",
			`href="`+path+`" data-panel-close`, `class="mp-steps"`, "Open on GitHub", "What happened", "For engineers")
		if _, page := get(t, c, site+path+"?open=other/secret/pr/7"); !strings.Contains(page, `<div id="panel" hidden></div>`) {
			t.Errorf("%s draws a panel of a repository the person can't see", path)
		}
	}
	for _, path := range []string{"/r/acme/app/pr/7", "/r/acme/app/task/%2341"} {
		code, header, panel := panelHX(t, c, site, http.MethodGet, path, nil)
		if code != http.StatusOK || header.Get("Cache-Control") != "no-store" || strings.Contains(panel, "<main") {
			t.Fatalf("%s as a panel: %d %q", path, code, header.Get("Cache-Control"))
		}
		inOrder(t, panel, `<div id="panel" class="mp-panel"`, `data-panel="acme/app/task/#41"`, "Handle organizations that have no owner</h2>", "Task #41 · Pull request #7",
			"Up next", "Working", "Pull request", "Review", "Merging", "Merged", `href="https://github.com/acme/app/pull/7"`, "Open on GitHub", "What happened", "For engineers")
		code, page := get(t, c, site+path)
		if code != http.StatusOK || !strings.Contains(page, "<h1>Handle organizations that have no owner</h1>") || strings.Contains(page, `class="mp-panel"`) || strings.Contains(page, "data-task-panels") {
			t.Errorf("%s isn't a full page any more: %d", path, code)
		}
		// Both say the same: one view, drawn twice.
		for _, part := range []string{`(?s)<ol class="mp-steps".*?</ol>`, `(?s)<ol class="mp-timeline".*?</ol>`} {
			re := regexp.MustCompile(part)
			if a, b := re.FindString(panel), re.FindString(html.UnescapeString(page)); a == "" || a != b {
				t.Errorf("%s: the panel and the page differ:\n%s\n%s", path, a, b)
			}
		}
	}
	if code, _, body := panelHX(t, c, site, http.MethodGet, "/r/other/secret/pr/7", nil); code != http.StatusNotFound || strings.Contains(body, "mp-panel") {
		t.Errorf("a repository the person can't see: %d", code)
	}
}

// The panel's first byte is from saved data: it opens while the code host
// doesn't answer.
func TestTaskPanelAnswersFromSavedData(t *testing.T) {
	t.Parallel()
	site, app, c := taskPanelSite(t)
	get(t, c, site+"/r/acme/app/pr/7")
	settleBackground(t, app)
	blockReads(t, app)
	c.Timeout = 30 * time.Second
	if code, _, body := panelHX(t, c, site, http.MethodGet, "/r/acme/app/pr/7", nil); code != http.StatusOK || !strings.Contains(body, "Handle organizations that have no owner") {
		t.Fatalf("%d\n%s", code, body)
	}
}

// A task's or a pull request's own title comes first and its number after; one
// with no title known says so in words, never only its number.
func TestTaskTitleComesFirst(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	d := liveData{Repo: "acme/app",
		Queue: []route.Queued{{Task: route.Task{Ref: "#5", Title: "Faster sign-in page"}}, {Task: route.Task{Ref: "#6"}}},
		Working: []working{{Lease: lease.Lease{Agent: "builder-1", Task: "#1405", Granted: now, LastSeen: now}},
			{Lease: lease.Lease{Agent: "builder-2", Task: "#8", Granted: now, LastSeen: now}, Title: "#8"}},
		Over: overview{Pulls: []overviewPull{{Number: 12, Title: "Pull request #12", Phase: stats.PhaseTests}, {Number: 13, Title: "Roles", Phase: stats.PhaseReady}}},
	}
	merged := []events.Event{{Kind: events.PRMerged, PR: 16, At: now.Add(-time.Hour)}}
	only := regexp.MustCompile(`(?i)^(task |pull request |pr )?#?\d+$`)
	check := func(where, title string) {
		t.Helper()
		if title == "" || only.MatchString(strings.TrimSpace(title)) {
			t.Errorf("%s is only called %q", where, title)
		}
	}
	for _, col := range buildWorkBoard(workIn{d: d, merged: merged, now: now}).Columns {
		for _, k := range col.Cards {
			check("a card in "+col.Name, k.Title)
			if k.Title == "Faster sign-in page" && !strings.HasPrefix(k.Note, "#5 · ") {
				t.Errorf("its number doesn't follow its title: %q", k.Note)
			}
		}
	}
	for _, r := range d.changes(now).Rows {
		check("a row of Today's line", r.Title)
	}

	site, app, c := taskPanelSite(t)
	seedCards(app, liveData{Repo: "acme/app"})
	for path, number := range map[string]string{"/r/acme/app/task/%2341": "#41", "/r/acme/app/pr/7": "#41"} { // both are task #41
		_, _, body := panelHX(t, c, site, http.MethodGet, path, nil)
		title := regexp.MustCompile(`<h2 id="[^"]*" tabindex="-1">([^<]*)</h2>`).FindStringSubmatch(body)
		if title == nil {
			t.Fatalf("%s has no title:\n%s", path, body)
		}
		check(path, title[1])
		if !strings.Contains(title[1], number) {
			t.Errorf("%s: %q doesn't say which one", path, title[1])
		}
	}
	// A merged one is named by the title saved with its merge.
	app.Why = fakeWhy{evs: []events.Event{{At: app.Now().Add(-time.Hour), Repo: "acme/app", Kind: events.PRMerged, PR: 7, Title: "Roles for everyone"}}}
	_, _, body := panelHX(t, c, site, http.MethodGet, "/r/acme/app/pr/7", nil)
	wantIn(t, "merged", body, "Roles for everyone</h2>")
}

// A card sits where Today's line puts the change: an open pull request is
// never counted as Working, also while its builder still holds the task, and
// a draft isn't either.
func TestCardSitsAtItsRealStep(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	work := func(task, title string) working {
		return working{Lease: lease.Lease{Agent: "builder-1", Task: task, Granted: now.Add(-time.Hour), LastSeen: now}, Title: title}
	}
	d := liveData{Repo: "acme/app", Working: []working{work("#41", "Still held"), work("#42", "Being written"), work("mp-9", "From the list")},
		Status: route.Status{Running: []route.RunningAgent{{Name: "octo/b", Role: route.RoleFixer, Task: "mp-9", PR: 9}},
			Taken: []route.TakenTask{{Task: "#43", Title: "Taken by hand", HeldBy: "octo"}}},
		Over: overview{Pulls: []overviewPull{
			{Number: 7, Title: "Its pull request", Phase: stats.PhaseTests, Tasks: []int{41}},
			{Number: 8, Title: "A draft", Phase: stats.PhaseDraft, Tasks: []int{43}},
			{Number: 9, Title: "The list's", Phase: stats.PhaseReviewAgent},
			{Number: 10, Title: "Next", Phase: stats.PhaseReady}}}}
	at := map[string]string{}
	board := buildWorkBoard(workIn{d: d, now: now})
	for _, col := range board.Columns {
		for _, k := range col.Cards {
			at[k.Title] = col.Name
		}
	}
	want := map[string]string{"Being written": "Working", "Its pull request": "Tests and review", "A draft": "Tests and review", "The list's": "Tests and review", "Next": "Merging"}
	for title, col := range want {
		if at[title] != col {
			t.Errorf("%s is under %q, want %q", title, at[title], col)
		}
	}
	if len(at) != len(want) {
		t.Errorf("cards %v, want %v", at, want)
	}
	if n := d.changes(now).Count(); n != len(at) {
		t.Errorf("Today's line has %d changes and Work %d cards", n, len(at))
	}
	// The panel of the held task is at its pull request's step too.
	if p := placeTask(d, "#41", 0, now); p.Step != colPull || p.Pull == nil || p.Pull.Number != 7 || p.State != ui.StateNow {
		t.Errorf("task #41 is at step %d (%+v)", p.Step, p.Pull)
	}
}

// A finding of the security reviewer is in Needs you for the repository's
// admins, on every page and in every count, and for nobody else. It never
// says what was found.
func TestSecurityFindingIsNeedsYou(t *testing.T) {
	t.Parallel()
	for _, perm := range []string{"admin", "write"} {
		srv, app, c, _ := heldSite(t, perm)
		mem := withFindings(t, app)
		seedCards(app, liveData{Repo: "acme/app"})
		_, today := get(t, c, srv.URL+"/r/acme/app/today")
		_, needs := get(t, c, srv.URL+"/notifications")
		noFindingText(t, "Today", today)
		noFindingText(t, "Needs you", needs)
		const title = "A security reviewer found something"
		if perm == "write" {
			wantNotIn(t, "a writer's Today", today, title, "/r/acme/app/security")
			wantNotIn(t, "a writer's Needs you", needs, title, "/r/acme/app/security")
			continue
		}
		wantIn(t, "an admin's Today", today, title, `href="/r/acme/app/security"`)
		r := requestAs(t, srv, c)
		list := needsList(r.Context(), app, r, []string{"acme/app"}, nil)
		found := 0
		for _, it := range list.In("acme/app") {
			if strings.HasPrefix(it.Title, title) {
				found++
				if it.Shared || it.Repo != "acme/app" || it.Href != "/r/acme/app/security" {
					t.Errorf("item %+v", it)
				}
			}
		}
		if found != 1 {
			t.Errorf("%d items in the list, want 1", found)
		}
		mem.rows = nil
		app.needLinesStale("acme/app")
		if _, today := get(t, c, srv.URL+"/r/acme/app/today"); strings.Contains(today, title) {
			t.Error("dismissed, and still in Needs you")
		}
	}
}

// What a task's panel does goes through today's handlers, with their checks,
// and is answered in the panel.
func TestTaskPanelPresses(t *testing.T) {
	t.Parallel()
	srv, app, c, book := heldSite(t, "write")
	app.AllowTask = book.allow
	app.Why = fakeWhy{evs: []events.Event{{At: app.Now().Add(-time.Hour), Repo: "acme/app", Kind: events.TaskAdded, Task: "#50"}}}
	seedComputed(t, app)
	_, _, panel := panelHX(t, c, srv.URL, http.MethodGet, "/r/acme/app/task/%2350", nil)
	inOrder(t, panel, "Waits for you to allow it", `action="/r/acme/app/tasks/allow" hx-post="/r/acme/app/tasks/allow" hx-target="#panel"`, `name="back" value="/r/acme/app/task/%2350"`)
	form := url.Values{"task": {"#50"}, "back": {"/r/acme/app/task/%2350"}}
	code, _, body := panelHX(t, c, srv.URL, http.MethodPost, "/r/acme/app/tasks/allow", form)
	if code != http.StatusOK || waitsFor(t, app, "#50") == route.NeedsPersonWaits {
		t.Fatalf("allow: %d\n%s", code, body)
	}
	wantIn(t, "allowed", body, `<div id="panel" class="mp-panel"`, "Allowed", `role="status"`)
	wantNotIn(t, "allowed", body, "tasks/allow")
	// Pressed again: what the handler refuses, in its words, in the panel.
	code, _, body = panelHX(t, c, srv.URL, http.MethodPost, "/r/acme/app/tasks/allow", form)
	if code != http.StatusOK {
		t.Fatalf("again: %d", code)
	}
	wantIn(t, "again", body, `<div id="panel" class="mp-panel"`, "isn't waiting to be allowed any more", `role="alert"`)
}

// Stop this run is in the panel of a task a run Mergepace started works on,
// for people with write access, and asks first.
func TestTaskPanelStopsItsRun(t *testing.T) {
	t.Parallel()
	for _, perm := range []string{"write", "read"} {
		srv, app, h, c := signedInMergeSite(t)
		h.mu.Lock()
		h.octo = perm
		h.mu.Unlock()
		db := &stopLaunchers{startsDB: newStartsDB(launcher.Start{ID: "s-00000000d1", Repo: "acme/app", LauncherID: "l-x", Role: launcher.RoleBuilder, Rule: "new_work",
			At: app.Now().Add(-time.Minute), Result: launcher.ResultSent})}
		app.Launch.Store = db
		app.Why = fakeWhy{evs: []events.Event{{At: app.Now().Add(-time.Minute), Repo: "acme/app", Kind: events.ClaimGranted, Agent: "octo/b-s-00000000d1", Task: "#41"}}}
		seedCards(app, liveData{Repo: "acme/app", Working: []working{{Lease: lease.Lease{Agent: "octo/b-s-00000000d1", Task: "#41", Granted: app.Now(), LastSeen: app.Now()}, Title: "Explain stuck work"}}})
		_, _, panel := panelHX(t, c, srv.URL, http.MethodGet, "/r/acme/app/task/%2341", nil)
		_, page := get(t, c, srv.URL+"/r/acme/app/task/%2341")
		if perm == "read" {
			wantNotIn(t, "a reader's panel", panel, "Stop this run")
			wantNotIn(t, "a reader's page", page, "Stop this run")
			continue
		}
		wantIn(t, "the page", page, "Stop this run")
		inOrder(t, panel, "Stop this run", "This can't be undone.", `name="start" value="s-00000000d1"`)
		_, _, body := panelHX(t, c, srv.URL, http.MethodPost, "/r/acme/app/agents/stop-run", url.Values{"start": {"s-00000000d1"}, "back": {"/r/acme/app/task/%2341"}})
		wantIn(t, "stopped", body, `<div id="panel" class="mp-panel"`, "The run was stopped")
		if db.stopped[callInKey("acme/app", "s-00000000d1")] != "octo" {
			t.Errorf("stopped by %v", db.stopped)
		}
	}
}

// Undo this merge asks first in the panel, and shows the revert there.
func TestTaskPanelUndoesAMerge(t *testing.T) {
	t.Parallel()
	srv, app, g, c := undoMergeSite(t, "write", events.MergedByMergepace())
	app.Why = fakeWhy{evs: app.Events.KeptLonger("acme/app")}
	_, _, panel := panelHX(t, c, srv.URL, http.MethodGet, "/r/acme/app/pr/7", nil)
	wantIn(t, "merged", panel, "Undo this merge", `hx-get="/r/acme/app/pr/7?undo=1"`)
	wantNotIn(t, "merged", panel, `action="/r/acme/app/undo/7"`)
	_, _, ask := panelHX(t, c, srv.URL, http.MethodGet, "/r/acme/app/pr/7?undo=1", nil)
	wantIn(t, "asked", ask, "Undo #7?", `action="/r/acme/app/undo/7"`, `name="back" value="/r/acme/app/pr/7"`, "Cancel")
	if _, reverts := g.snapshot(); len(reverts) != 0 {
		t.Fatal("undone before the answer")
	}
	_, _, done := panelHX(t, c, srv.URL, http.MethodPost, "/r/acme/app/undo/7", url.Values{"back": {"/r/acme/app/pr/7"}})
	wantIn(t, "undone", done, `<div id="panel" class="mp-panel"`, "Undone", "reverts it")
	if _, reverts := g.snapshot(); len(reverts) != 1 {
		t.Fatalf("%d reverts, want 1", len(reverts))
	}
}
