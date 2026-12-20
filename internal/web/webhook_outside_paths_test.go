package web

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/route"
)

// A pull request tied to a task with Paths records how many of its files
// fall outside them on open and on merge: counts only, no file names. A
// task with no Paths, or no known task, records nothing; the list is read
// once per head.
func TestWebhookRecordsOutsidePaths(t *testing.T) {
	t.Parallel()

	var reads atomic.Int32
	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/pulls/7/files"):
			reads.Add(1)
			io.WriteString(w, `[{"filename":"web/a.ts"},{"filename":"web/b.ts"},{"filename":"api/c.go"}]`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(gh.Close)
	client := &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
	store, _ := lease.Open("")
	cfg := config.Default()
	app, err := New(client, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	app.Router = &route.Router{Src: client, Leases: store, Config: cfg, Now: time.Now}
	app.WebhookSecret = "s3cret"
	srv := serveApp(t, app)

	fakeSavedPaths(app, map[string]events.PathList{"#5": events.ClaimPaths([]string{"web/**"}), "#6": events.AllPaths}, nil) // #6: no Paths

	closed := stamp(time.Now())
	pr := func(action, body string) string {
		return `{"action":"` + action + `","repository":{"full_name":"acme/app","default_branch":"main"},` +
			`"pull_request":{"number":7,"state":"open","merged":` + fmt.Sprint(action == "closed") + `,"closed_at":"` + closed + `","user":{"login":"octo"},` +
			`"body":"` + body + `","head":{"ref":"claude/x","sha":"ffffffffffffffff"}}}`
	}
	for _, body := range []string{
		pr("opened", "Fixes #5"),
		pr("closed", "Fixes #5"),
		pr("opened", "Fixes #6"), // no Paths: nothing
		pr("opened", "no task"),  // no task: nothing
	} {
		if code := deliver(t, srv.URL, "pull_request", body, sign("s3cret", body)); code != http.StatusNoContent && code != http.StatusOK {
			t.Fatalf("delivery: %d", code)
		}
		app.mainFollowing().Wait() // the file list is read apart from the delivery
	}
	got := statsEvents(app, events.PROutsidePaths)
	// One on open, one on merge; the list is read once for the head.
	if len(got) != 2 {
		t.Fatalf("pr_outside_paths events: %+v", got)
	}
	for _, e := range got {
		if e.PR != 7 || e.Detail != "1 of 3" || e.Task != "#5" {
			t.Errorf("pr_outside_paths event: %+v", e)
		}
	}
	if n := reads.Load(); n != 1 {
		t.Errorf("%d file list reads for one head, want 1", n)
	}
}

// A task claimed again is measured against its first saved claim (the one it
// was handed out with): a later claim, such as one to fix its pull request,
// doesn't replace it, and a first claim on everything records nothing.
func TestWebhookOutsidePathsUsesFirstClaim(t *testing.T) {
	t.Parallel()

	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/files") {
			io.WriteString(w, `[{"filename":"web/a.ts"},{"filename":"web/b.ts"},{"filename":"api/c.go"}]`)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(gh.Close)
	client := &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
	store, _ := lease.Open("")
	cfg := config.Default()
	app, err := New(client, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	app.Router = &route.Router{Src: client, Leases: store, Config: cfg, Now: time.Now}
	app.WebhookSecret = "s3cret"
	srv := serveApp(t, app)

	fakeSavedPaths(app, map[string]events.PathList{"#8": events.ClaimPaths([]string{"web/**"}), "#9": events.AllPaths}, nil)
	// A later claim in memory is ignored.
	app.Events.Add(events.Event{Repo: "acme/app", Kind: events.ClaimGranted, Task: "#8", Paths: events.ClaimPaths([]string{"api/**"})})

	closed := stamp(time.Now())
	for n, task := range map[int]string{8: "#8", 9: "#9"} {
		body := fmt.Sprintf(`{"action":"opened","repository":{"full_name":"acme/app","default_branch":"main"},`+
			`"pull_request":{"number":%d,"state":"open","closed_at":"%s","user":{"login":"octo"},"body":"Fixes %s",`+
			`"head":{"ref":"claude/x","sha":"ffffffffffffffff"}}}`, n, closed, task)
		if code := deliver(t, srv.URL, "pull_request", body, sign("s3cret", body)); code != http.StatusNoContent && code != http.StatusOK {
			t.Fatalf("delivery: %d", code)
		}
		app.mainFollowing().Wait()
	}
	got := statsEvents(app, events.PROutsidePaths)
	if len(got) != 1 || got[0].Task != "#8" || got[0].Detail != "1 of 3" {
		t.Fatalf("pr_outside_paths events: %+v", got)
	}
}

// fakeSavedPaths stands in for the saved events (FirstTaskClaim,
// TaskAddedPaths): what a restarted server reads while its memory is empty.
func fakeSavedPaths(app *Server, first map[string]events.PathList, added map[string][]string) {
	app.FirstTaskClaim = func(_ context.Context, _, task string) (events.Event, bool, error) {
		p, ok := first[task]
		return events.Event{Kind: events.ClaimGranted, Task: task, Paths: p}, ok, nil
	}
	app.TaskAddedPaths = func(_ context.Context, _, task string) ([]string, error) {
		return added[task], nil
	}
}

// After a restart the event memory is empty: the task's Paths come from its
// saved first claim and the files added to its claims, so a pull request
// with a file outside both counts it (1 of 3), and one inside them counts
// none (0 of 2).
func TestWebhookOutsidePathsAfterRestart(t *testing.T) {
	t.Parallel()

	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/pulls/10/files"):
			io.WriteString(w, `[{"filename":"web/a.ts"},{"filename":"notes/b.md"},{"filename":"api/c.go"}]`)
		case strings.HasSuffix(r.URL.Path, "/pulls/11/files"):
			io.WriteString(w, `[{"filename":"web/a.ts"},{"filename":"notes/b.md"}]`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(gh.Close)
	client := &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
	store, _ := lease.Open("")
	cfg := config.Default()
	app, err := New(client, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	app.Router = &route.Router{Src: client, Leases: store, Config: cfg, Now: time.Now}
	app.WebhookSecret = "s3cret"
	fakeSavedPaths(app,
		map[string]events.PathList{"#5": events.ClaimPaths([]string{"web/**"})},
		map[string][]string{"#5": {"notes/b.md"}})
	srv := serveApp(t, app)

	closed := stamp(time.Now())
	for _, n := range []int{10, 11} {
		body := fmt.Sprintf(`{"action":"opened","repository":{"full_name":"acme/app","default_branch":"main"},`+
			`"pull_request":{"number":%d,"state":"open","closed_at":"%s","user":{"login":"octo"},"body":"Fixes #5",`+
			`"head":{"ref":"claude/x","sha":"ffffffffffffffff"}}}`, n, closed)
		if code := deliver(t, srv.URL, "pull_request", body, sign("s3cret", body)); code != http.StatusNoContent && code != http.StatusOK {
			t.Fatalf("delivery: %d", code)
		}
		app.mainFollowing().Wait()
	}
	got := statsEvents(app, events.PROutsidePaths)
	want := map[int]string{10: "1 of 3", 11: "0 of 2"}
	if len(got) != 2 {
		t.Fatalf("pr_outside_paths events: %+v", got)
	}
	for _, e := range got {
		if want[e.PR] != e.Detail || e.Task != "#5" {
			t.Errorf("pr_outside_paths event: %+v, want %q", e, want[e.PR])
		}
	}
}

// Files an agent added to its claim (add_files, #2749) count as inside the
// task's Paths; files added to another task's claim don't.
func TestWebhookOutsidePathsCountsAddedFiles(t *testing.T) {
	t.Parallel()

	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/files") {
			io.WriteString(w, `[{"filename":"web/a.ts"},{"filename":"web/b.ts"},{"filename":"api/c.go"}]`)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(gh.Close)
	client := &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
	store, _ := lease.Open("")
	cfg := config.Default()
	app, err := New(client, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	app.Router = &route.Router{Src: client, Leases: store, Config: cfg, Now: time.Now}
	app.WebhookSecret = "s3cret"
	srv := serveApp(t, app)

	// Saved state, as after a restart: the memory holds none of it.
	fakeSavedPaths(app,
		map[string]events.PathList{"#8": events.ClaimPaths([]string{"web/a.ts"}), "#9": events.ClaimPaths([]string{"web/a.ts"})},
		map[string][]string{"#8": {"web/b.ts", "api/c.go"}, "#10": {"web/b.ts"}})

	closed := stamp(time.Now())
	for n, task := range map[int]string{8: "#8", 9: "#9"} {
		body := fmt.Sprintf(`{"action":"opened","repository":{"full_name":"acme/app","default_branch":"main"},`+
			`"pull_request":{"number":%d,"state":"open","closed_at":"%s","user":{"login":"octo"},"body":"Fixes %s",`+
			`"head":{"ref":"claude/x","sha":"ffffffffffffffff"}}}`, n, closed, task)
		if code := deliver(t, srv.URL, "pull_request", body, sign("s3cret", body)); code != http.StatusNoContent && code != http.StatusOK {
			t.Fatalf("delivery: %d", code)
		}
		app.mainFollowing().Wait()
	}
	want := map[string]string{"#8": "0 of 3", "#9": "2 of 3"}
	got := statsEvents(app, events.PROutsidePaths)
	if len(got) != 2 {
		t.Fatalf("pr_outside_paths events: %+v", got)
	}
	for _, e := range got {
		if want[e.Task] != e.Detail {
			t.Errorf("%s: %q, want %q", e.Task, e.Detail, want[e.Task])
		}
	}
}
