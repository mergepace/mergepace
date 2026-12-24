package web

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/stuck"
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
		{Number: 170, Phase: stats.PhaseReady, State: "Ready to merge"},
	}
	d.Stuck = []stuckLine{{Item: stuck.Item{Kind: stuck.ChangesNotFixed, Ref: "PR #103"}}}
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

// The junction answers at once from what is saved, the git host never
// answering: with nothing saved yet it says "Reading…" and asks again by itself, never waiting on the host.
func TestJunctionPartNeverWaitsOnTheHost(t *testing.T) {
	t.Parallel()
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	t.Cleanup(func() { gh.CloseClientConnections(); gh.Close() })
	_, srv := boardServerOn(t, gh)
	c := noFollow()
	code, body := get(t, c, srv.URL+"/r/acme/app/junction")
	if code != http.StatusOK {
		t.Fatalf("GET junction = %d\n%s", code, body)
	}
	has(t, body, `id="junction"`, `Reading…`, `hx-trigger="load delay:3s"`)
	code, page := get(t, c, srv.URL+"/r/acme/app/today")
	if code != http.StatusOK {
		t.Fatalf("GET today = %d", code)
	}
	// The page frame answers too; by now the read behind it may have given
	// up, so the junction shows "Reading…" or what that read saved.
	has(t, page, `id="right-now-title">Right now</h2>`, `<div id="junction"`)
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
	// Motion runs only when the person allows it: the animations sit inside
	// a no-preference query, so a reduce rule's lower specificity can't let
	// them through (review of #300).
	has(t, block, "@keyframes junction-drift", "@keyframes junction-merge",
		"@media (prefers-reduced-motion: no-preference) { .mp-junction.live .chip.now { animation: junction-drift 8s ease-in-out infinite alternate; } .mp-junction.live .merged.arrive { animation: junction-merge 1.2s ease-in both; } }",
		".junction-head a { margin-left: auto; display: inline-flex; align-items: center; min-height: 44px;")
	for _, outside := range []string{"\n.mp-junction.live .chip.now { animation", "\n.mp-junction.live .merged.arrive { animation"} {
		if strings.Contains(block, outside) {
			t.Errorf("an animation sits outside the no-preference query: %q", outside)
		}
	}
	js, err := os.ReadFile("static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	has(t, string(js), "var junctionSayEvery = 60000;", `getElementById("junction-news")`, `"data-merged"`)
}
