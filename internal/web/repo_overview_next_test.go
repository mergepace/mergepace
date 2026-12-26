package web

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/route"
)

// Up next lists every source's tasks with the source name and the files
// each asks for, links only http(s) URLs, and says so when no source is on
// (tasks design, "Screens").
func TestUpNextShowsEverySource(t *testing.T) {
	t.Parallel()

	app, _ := boardServer(t)
	render := func(d liveData) string {
		rec := httptest.NewRecorder()
		app.render(rec, "repo", "live", d)
		return rec.Body.String()
	}
	mixed := render(liveData{Repo: "acme/app", Label: "agent-ready", BuiltinOn: true, Ready: 3, Queue: []route.Queued{
		{Task: route.Task{Ref: "#12", Title: "Fix <b>login</b>", URL: "https://github.com/acme/app/issues/12", SourceName: "github", Paths: []string{"web/login.go"}}},
		{Task: route.Task{Ref: "LIN-1", Title: "From the list", URL: "https://tracker.example/LIN-1", SourceName: "builtin", Paths: []string{"docs/**", "a.go"}}},
		{Task: route.Task{Ref: "mp-aaaaaa", Title: "Pushed", URL: "javascript:alert(1)", SourceName: "hook"}},
	}})
	for _, w := range []string{`href="/r/acme/app/task/%2312">Fix &lt;b&gt;login&lt;/b&gt;</a>`, "#12 · Ready", ">GitHub<", ">Mergepace&#39;s list<", ">Webhook<",
		"Files: web/login.go", "Files: docs/**, a.go", `href="/r/acme/app/task/LIN-1">From the list</a>`, "mp-aaaaaa"} {
		if !strings.Contains(mixed, w) {
			t.Errorf("Up next lacks %q:\n%s", w, mixed)
		}
	}
	if strings.Contains(mixed, "javascript:") || strings.Contains(mixed, "<b>login") {
		t.Errorf("Up next links a javascript: URL or shows unescaped text:\n%s", mixed)
	}
	// No source on.
	none := render(liveData{Repo: "acme/app", Label: "agent-ready", NoSource: true})
	for _, w := range []string{"No task sources are on for this repository; turn one on over the board on", `href="/r/acme/app/tasks"`} {
		if !strings.Contains(none, w) {
			t.Errorf("no-source Up next lacks %q:\n%s", w, none)
		}
	}
	// Sources on, nothing to do: today's text.
	empty := render(liveData{Repo: "acme/app", Label: "agent-ready"})
	if !strings.Contains(empty, "No open issues are labelled") || strings.Contains(empty, "No task sources are on") {
		t.Errorf("empty Up next with a source on:\n%s", empty)
	}
}

// When the live read of the pull requests fails, Today lists the ones
// Mergepace saw last, with when, instead of "No pull requests are on their
// way" (#3926).
func TestTodayShowsSavedPullsWhenReadFails(t *testing.T) {
	t.Parallel()

	app, _ := boardServer(t)
	app.Router = nil // the read fails
	app.APIToken = "agent"
	seen := time.Date(2026, 11, 23, 10, 5, 0, 0, time.UTC)
	app.Now = func() time.Time { return seen.Add(time.Hour) } // the same day, whenever this runs
	st := route.Status{At: seen, InFlight: []route.InFlight{{Source: "PR #9", PR: 9, Branch: "fix/9-a"}, {Source: "claim", PR: 0}, {Source: "PR #4", PR: 4, Branch: "fix/4-b"}}}
	render := func(d liveData) string {
		rec := httptest.NewRecorder()
		app.render(rec, "repo", "live", d)
		return rec.Body.String()
	}

	d := liveData{Repo: "acme/app", Err: "Couldn't read this repository from GitHub just now."}
	app.lastSeenPulls(&d, st, nil)
	body := render(d)
	for _, w := range []string{"#4</a>", "#9</a>", "fix/9-a", "as of 10:05 UTC", "this is what Mergepace saw last"} {
		if !strings.Contains(body, w) {
			t.Errorf("saved pull requests lack %q:\n%s", w, body)
		}
	}
	if strings.Contains(body, "No pull requests are on their way") || strings.Index(body, "#4</a>") > strings.Index(body, "#9</a>") {
		t.Errorf("saved pull requests wrong:\n%s", body)
	}

	// Low limit: the words say so, with the reset time.
	d = liveData{Repo: "acme/app", Limited: true}
	app.lastSeenPulls(&d, st, lowLimit{until: time.Date(2026, 11, 23, 11, 0, 0, 0, time.UTC)})
	body = render(d)
	for _, w := range []string{"limit for this hour is nearly used up (resets at 11:00 UTC). Showing what Mergepace saw last.", "#9</a>"} {
		if !strings.Contains(body, w) {
			t.Errorf("limit text lacks %q:\n%s", w, body)
		}
	}

	// Nothing saved: not "none on their way" either.
	d = liveData{Repo: "acme/app", Err: "x"}
	if body = render(d); strings.Contains(body, "No pull requests are on their way") || !strings.Contains(body, "Couldn't read pull requests right now") {
		t.Errorf("failed read with nothing saved:\n%s", body)
	}
}

// "Last one: , ." never shows with an empty name or time (#3926).
func TestTodayLastAgentNeverEmpty(t *testing.T) {
	t.Parallel()

	app, _ := boardServer(t)
	rec := httptest.NewRecorder()
	app.render(rec, "repo", "live", liveData{Repo: "acme/app", Label: "x"})
	if body := rec.Body.String(); strings.Contains(body, "Last one") || !strings.Contains(body, "No agent is working right now.") {
		t.Errorf("empty last agent:\n%s", body)
	}
	rec = httptest.NewRecorder()
	app.render(rec, "repo", "live", liveData{Repo: "acme/app", Label: "x", LastAgent: "builder-1", LastAgo: "5 minutes ago"})
	if body := rec.Body.String(); !strings.Contains(body, "Last one: builder-1, 5 minutes ago.") {
		t.Errorf("last agent:\n%s", body)
	}
}

// "Nothing needs you" never shows while merging waits: the status card is the stop,
// with its line in the same card (#3926).
func TestTodayStopIsNotAllClear(t *testing.T) {
	t.Parallel()

	app, _ := boardServer(t)
	app.APIToken = "agent"
	d := liveData{Repo: "acme/app", Label: "agent-ready", Queue: []route.Queued{{}}, Brake: &brakeLine{Before: "Mergepace stopped merging here: tests started failing on main", Rules: true}}
	app.fillOverview(context.Background(), &d, route.Status{}, route.Queue{Tasks: []route.Queued{{}}, Ready: 1}, nil)
	if d.Top == nil || d.Top.Title == "Nothing needs you" || !d.Top.Brake || d.Top.Title != "Merging is stopped" {
		t.Fatalf("card = %+v, want the stop", d.Top)
	}
	rec := httptest.NewRecorder()
	app.render(rec, "repo", "live", d)
	body := rec.Body.String()
	if strings.Contains(body, "Nothing needs you") || strings.Count(body, `id="merge-brake"`) != 1 || !strings.Contains(body, "Mergepace stopped merging here") {
		t.Errorf("stop page:\n%s", body)
	}
	if i, j := strings.Index(body, `id="status-title"`), strings.Index(body, `id="merge-brake"`); i < 0 || j < i || strings.Index(body[i:], "</section>") < j-i {
		t.Errorf("the stop line is not inside the status card:\n%s", body)
	}
}

// With no task source on, Today's Next line says what Up next says (#3926).
func TestNextForNoSource(t *testing.T) {
	t.Parallel()

	app, _ := boardServer(t)
	cfg := config.Default()
	cfg.Tasks.Sources = []string{}
	app.Router.Config = cfg
	n := app.nextFor(context.Background(), "acme/app", route.Status{}, route.Queue{}, "agent-ready", false, time.Now())
	if n == nil || strings.Contains(n.Text, "Label an issue") || !strings.Contains(n.Text, "task source") || n.LinkText != "Work" || n.Link != "/r/acme/app/tasks" {
		t.Fatalf("next = %+v", n)
	}
}
