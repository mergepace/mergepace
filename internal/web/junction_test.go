package web

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/web/ui"
)

// Right now's lanes come from Today's saved cards: an agent at work, an
// agent Mergepace started, each open pull request with its chip by state;
// the tasks without a lane are counted for the "Not shown" line.
func TestJunctionFromCards(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	d := liveData{Repo: "acme/app", Merged: 172}
	d.Working = []working{{Lease: lease.Lease{Agent: "builder-1", Task: "#12", Granted: now.Add(-5 * time.Minute)}}}
	d.Started = []startedRow{{Who: "reviewer-2", What: "reviewing #164", Since: now.Add(-2 * time.Minute)}}
	d.Over.Pulls = []overviewPull{
		{Number: 168, Phase: stats.PhaseTests},
		{Number: 103, Phase: stats.PhaseChangesAsked},
		{Number: 170, Phase: stats.PhaseReady},
	}
	d.Queue = []route.Queued{{Task: route.Task{Ref: "#20"}, WaitsFor: "PR #168"}, {Task: route.Task{Ref: "#21"}}, {Task: route.Task{Ref: "#22"}}}
	j := d.Junction()
	want := []ui.JunctionLane{
		{Name: "builder-1", Text: "working on #12", State: ui.StateNow},
		{Name: "reviewer-2", Text: "reviewing #164", State: ui.StateNow},
		{Name: "Pull request #170", Text: "ready to merge", State: ui.StateNow, Pull: true},
		{Name: "Pull request #168", Text: "tests running", State: ui.StateHold, Pull: true},
		{Name: "Pull request #103", Text: "changes asked · needs you", State: ui.StateStop, Pull: true},
	}
	if len(j.Lanes) != len(want) {
		t.Fatalf("lanes = %+v", j.Lanes)
	}
	for i := range want {
		if j.Lanes[i] != want[i] {
			t.Errorf("lane %d = %+v, want %+v", i+1, j.Lanes[i], want[i])
		}
	}
	if j.Merged != 172 || j.Waiting != 1 || j.UpNext != 2 {
		t.Errorf("merged %d, waiting %d, up next %d; want 172, 1, 2", j.Merged, j.Waiting, j.UpNext)
	}
}

// hangingBoard is boardServer with a git host that never answers until the
// test ends, so a page that reads it on its request path would hang.
func hangingBoard(t *testing.T) (*Server, *httptest.Server) {
	t.Helper()
	release := make(chan struct{})
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
		http.Error(w, "gone", http.StatusServiceUnavailable)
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
	srv := httptest.NewServer(app.Handler())
	t.Cleanup(func() {
		close(release)
		if err := app.WaitBackground(context.Background()); err != nil {
			t.Error(err)
		}
		srv.Close()
	})
	return app, srv
}

// The junction answers at once from what is saved: with nothing saved yet
// it says "Reading…" and asks again by itself, never waiting on the host.
func TestJunctionPartNeverWaitsOnTheHost(t *testing.T) {
	t.Parallel()
	_, srv := hangingBoard(t)
	code, body := get(t, noFollow(), srv.URL+"/r/acme/app/junction")
	if code != http.StatusOK {
		t.Fatalf("GET junction = %d\n%s", code, body)
	}
	has(t, body, `id="junction"`, `Reading…`, `hx-trigger="load delay:3s"`)
	code, page := get(t, noFollow(), srv.URL+"/r/acme/app/today")
	if code != http.StatusOK {
		t.Fatalf("GET today = %d", code)
	}
	has(t, page, `id="right-now-title">Right now</h2>`, `id="junction"`, `Reading…`)
}

// Today draws the live junction under Right now; its own part asks again
// on the repository's events and swaps only itself; /live leaves it alone.
// The picture is labelled, the summary for screen readers is spoken from
// one polite region outside the part.
func TestTodayJunctionSwapsOnlyItself(t *testing.T) {
	t.Parallel()
	app, srv := boardServer(t)
	app.Router.Leases.Grant("acme/app", "builder-1", "#5", []string{"web/**"}, time.Hour, time.Now())
	get(t, noFollow(), srv.URL+"/r/acme/app/junction")
	settleBackground(t, app)
	_, part := get(t, noFollow(), srv.URL+"/r/acme/app/junction")
	has(t, part, `<div id="junction"`, `hx-get="/r/acme/app/junction"`, `mp:changed`, `hx-swap="outerHTML"`, `data-changes="/r/acme/app/changes"`,
		`class="mp-junction live"`, `role="img" aria-label="Live view: builder-1, working on #5; Pull request #2, `, `data-say="Right now: 1 agent working, 1 pull request open."`,
		`class="junction-legend"`, "moving", "waiting on tests or review", "stopped, needs you")
	if strings.Contains(part, "hx-swap-oob") || strings.Contains(part, `aria-live`) {
		t.Errorf("the junction part swaps something else or speaks itself:\n%s", part)
	}
	_, page := get(t, noFollow(), srv.URL+"/r/acme/app/today")
	inOrder(t, page, `id="right-now-title"`, `<div id="junction"`, `<p id="junction-news" class="sr-only" aria-live="polite"></p>`, `id="right-now"`, `id="live"`)
	_, live := get(t, noFollow(), srv.URL+"/r/acme/app/live")
	if strings.Contains(live, "mp-junction") || strings.Contains(live, `id="junction"`) {
		t.Errorf("/live redraws the junction:\n%s", live)
	}
}

// Nothing moves under reduced motion; the polite summary is said at most
// once a minute.
func TestJunctionMotionAndSpeech(t *testing.T) {
	t.Parallel()
	css, err := os.ReadFile("static/app.css")
	if err != nil {
		t.Fatal(err)
	}
	i := strings.Index(string(css), "/* Junction */")
	if i < 0 {
		t.Fatal("no Junction block in app.css")
	}
	block := string(css[i:])
	has(t, block, "@keyframes junction-drift", "@keyframes junction-merge",
		"@media (prefers-reduced-motion: reduce) { .mp-junction.live *, .mp-junction.live { animation: none; transition: none; } }")
	js, err := os.ReadFile("static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	has(t, string(js), "var junctionSayEvery = 60000;", `getElementById("junction-news")`, `"data-merged"`)
}
