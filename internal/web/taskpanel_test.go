package web

import (
	"context"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/notify"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/stuck"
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
	app.Notify = notify.NewMemory() // Needs you lists the person's repositories
	app.mu.Lock()
	app.listReposFn = func(context.Context, *http.Request) ([]string, error) { return []string{"acme/app"}, nil }
	app.mu.Unlock()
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
	for _, path := range []string{"/r/acme/app/today", "/r/acme/app/tasks", "/r/acme/app/report", "/needs"} {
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
	settleBackground(t, app) // the page's own reads end before the server changes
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
		_, needs := get(t, c, srv.URL+"/needs")
		noFindingText(t, "Today", today)
		noFindingText(t, "Needs you", needs)
		const title = "Read what a security reviewer found"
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

// Every page's app bar counts what needs the person: with findings in several
// repositories, no cards kept and every access answer out of date, it asks the
// code host nothing, and an old admin answer shows no finding.
func TestSecurityFindingsAskNoHost(t *testing.T) {
	t.Parallel()
	srv, app, c, _ := heldSite(t, "admin")
	mem := withFindings(t, app)
	repos := []string{"acme/app", "acme/other", "acme/third"}
	third := mem.rows[1]
	third.ID, third.Repo = "F10", "acme/third"
	mem.rows = append(mem.rows, third)
	put := func(age time.Duration) {
		app.permMu.Lock()
		defer app.permMu.Unlock()
		for _, repo := range repos {
			app.permsCache().Put(permKey("octo", 1, repo, false), permEntry{perm: "admin", at: app.Now().Add(-age), repo: repo})
		}
	}
	r := asSignedIn(t, srv, c)
	base := app.App.HTTP.Transport
	for _, tc := range []struct {
		age  time.Duration
		want int
	}{{2 * permTTL, 0}, {permTTL / 2, len(repos)}} {
		settleBackground(t, app)
		put(tc.age)
		var calls atomic.Int64
		app.App.HTTP.Transport, app.GitHub.HTTP.Transport = countingTransport{base, &calls}, countingTransport{base, &calls}
		found := 0
		for _, it := range needsList(r.Context(), app, r, repos, nil).Items {
			if strings.HasPrefix(it.Title, "Read ") && strings.HasSuffix(it.Title, "a security reviewer found") {
				found++
			}
		}
		n := calls.Load()
		settleBackground(t, app)
		app.App.HTTP.Transport, app.GitHub.HTTP.Transport = base, base
		if n != 0 || found != tc.want {
			t.Errorf("answers %s old: %d calls to the code host, %d findings shown, want 0 and %d", tc.age, n, found, tc.want)
		}
	}
}

// Needs you opens a task's panel only for a repository in the list it has just
// read, and asks the code host nothing more for it.
func TestNeedsYouPanelUsesTheListItRead(t *testing.T) {
	t.Parallel()
	site, app, c := taskPanelSite(t)
	var mine atomic.Value
	mine.Store([]string{"acme/app"})
	app.mu.Lock()
	app.listReposFn = func(context.Context, *http.Request) ([]string, error) { return mine.Load().([]string), nil }
	app.mu.Unlock()
	opens := func() bool {
		_, page := get(t, c, site+"/needs?open=acme/app/pr/7")
		return strings.Contains(page, `data-panel="acme/app/task/#41"`)
	}
	if !opens() {
		t.Error("a task of a repository in the list doesn't open")
	}
	mine.Store([]string{"acme/other"})
	if opens() {
		t.Error("a task of a repository that isn't in the list any more opens")
	}
}

// Someone without write access who posts what the panel would is refused by
// the handler, in the panel, and nothing happens.
func TestTaskPanelRefusals(t *testing.T) {
	t.Parallel()
	srv, app, h, c := signedInMergeSite(t)
	h.mu.Lock()
	h.octo = "read"
	h.mu.Unlock()
	db := &stopLaunchers{startsDB: newStartsDB(launcher.Start{ID: "s-00000000d1", Repo: "acme/app", LauncherID: "l-x", Role: launcher.RoleBuilder, Rule: "new_work",
		At: app.Now().Add(-time.Minute), Result: launcher.ResultSent})}
	app.Launch.Store = db
	seedCards(app, liveData{Repo: "acme/app", Working: []working{{Lease: lease.Lease{Agent: "octo/b-s-00000000d1", Task: "#41", Granted: app.Now(), LastSeen: app.Now()}, Title: "Explain stuck work"}}})
	code, _, body := panelHX(t, c, srv.URL, http.MethodPost, "/r/acme/app/agents/stop-run", url.Values{"start": {"s-00000000d1"}, "back": {"/r/acme/app/task/%2341"}})
	wantIn(t, "stop", body, `<div id="panel" class="mp-panel"`, `role="alert"`, "Only people with write access", "Explain stuck work")
	if code != http.StatusOK || len(db.stopped) != 0 {
		t.Errorf("a reader stopped a run: %d %v", code, db.stopped)
	}

	undo, uapp, g, uc := undoMergeSite(t, "read", events.MergedByMergepace())
	uapp.Why = fakeWhy{evs: uapp.Events.KeptLonger("acme/app")}
	_, _, body = panelHX(t, uc, undo.URL, http.MethodPost, "/r/acme/app/undo/7", url.Values{"back": {"/r/acme/app/pr/7"}})
	wantIn(t, "undo", body, `<div id="panel" class="mp-panel"`, `role="alert"`, "can undo a merge")
	if _, reverts := g.snapshot(); len(reverts) != 0 {
		t.Error("a reader undid a merge")
	}
}

// Hand out again releases a task set aside, and the panel says so.
func TestTaskPanelHandsOutAgain(t *testing.T) {
	t.Parallel()
	srv, app, c, _ := roundsSite(t, "write")
	if _, err := app.Router.Next(t.Context(), "acme/app", "octo/b1"); err != nil {
		t.Fatal(err)
	}
	d, _ := app.computeLive(t.Context(), "acme/app")
	d.Stuck = stuckLines(changeLinks{}, "acme/app", []stuck.Item{{Kind: stuck.Held, Ref: "acme/app", Why: "#50 had 3 review rounds (the last on #812), so it is set aside."}})
	seedCards(app, d)
	_, _, panel := panelHX(t, c, srv.URL, http.MethodGet, "/r/acme/app/task/%2350", nil)
	wantIn(t, "set aside", panel, `hx-post="/r/acme/app/tasks/hand-out-again" hx-target="#panel"`)
	_, _, body := panelHX(t, c, srv.URL, http.MethodPost, "/r/acme/app/tasks/hand-out-again", url.Values{"task": {"#50"}, "back": {"/r/acme/app/task/%2350"}})
	wantIn(t, "handed out", body, `<div id="panel" class="mp-panel"`, "Handed out again.")
	wantNotIn(t, "handed out", body, "tasks/hand-out-again")
	if w := waitsFor(t, app, "#50"); w == route.ReviewRoundsWaits {
		t.Error("still set aside")
	}
}

// What a handler answers besides words and its own page: a way on elsewhere is
// followed by the browser, a whole page takes the place of the page,
// and a back that names another repository opens nothing of it.
func TestTaskPanelOtherAnswers(t *testing.T) {
	t.Parallel()
	site, app, c := taskPanelSite(t)
	r := func(back string) *http.Request {
		req := httptest.NewRequest(http.MethodPost, "/r/acme/app/tasks/allow", strings.NewReader(url.Values{"task": {"#41"}, "back": {back}}.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("HX-Request", "true")
		req.Header.Set("HX-Target", "panel")
		return req
	}
	const self = "/r/acme/app/task/%2341"
	var asked []string
	answer := func(post http.HandlerFunc, back string) *httptest.ResponseRecorder {
		asked = nil
		rec := httptest.NewRecorder()
		taskPanelAnswers(app, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			asked = append(asked, r.Method+" "+r.URL.EscapedPath())
			if r.Method == http.MethodPost {
				post(w, r)
				return
			}
			press, _ := r.Context().Value(taskPressKey{}).(taskPress)
			_, _ = io.WriteString(w, "panel: "+press.problem)
		})).ServeHTTP(rec, r(back))
		return rec
	}
	for _, to := range []string{"/login?next=/x", "https://code.example/r/acme/app/x"} {
		rec := answer(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, to, http.StatusSeeOther) }, self)
		if rec.Code != http.StatusOK || rec.Header().Get("HX-Redirect") != to || rec.Body.Len() != 0 {
			t.Errorf("a way on to %s: %d %v %q", to, rec.Code, rec.Header(), rec.Body)
		}
	}
	rec := answer(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, "<html><h1>No access</h1></html>")
	}, self)
	if h := rec.Header(); rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "<h1>No access</h1>") || h.Get("HX-Retarget") != "body" || h.Get("Cache-Control") != "no-store" || len(asked) != 1 {
		t.Errorf("a whole page: %d %v %q after %v", rec.Code, h, rec.Body, asked)
	}
	rec = answer(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "its own answer") }, "/r/other/secret/pr/7")
	if rec.Body.String() != "its own answer" || !slices.Equal(asked, []string{"POST /r/acme/app/tasks/allow"}) {
		t.Errorf("a back in another repository: %q after %v", rec.Body, asked)
	}
	// The same through the app: nothing of the other repository is shown.
	_, header, body := panelHX(t, c, site, http.MethodPost, "/r/acme/app/follow", url.Values{"pr": {"7"}, "back": {"/r/other/secret/pr/7"}})
	if strings.Contains(body, "other/secret") || strings.Contains(header.Get("HX-Redirect")+header.Get("Location"), "other/secret") {
		t.Errorf("it leads to the other repository: %v\n%s", header, body)
	}
}
