package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/stuck"
	"github.com/mergepace/mergepace/internal/web/ui"
)

var lineNow = time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)

// lineCards is a busy day's cards: an agent at work, an open pull request in
// each place, one stuck, a reviewer on one of them, and tasks that wait.
func lineCards() liveData {
	d := liveData{Repo: "acme/app", LastAgent: "builder-1", LastAgo: "1 hour ago", MergesKnown: true}
	d.Working = []working{
		{Lease: lease.Lease{Agent: "octo/builder-1", Task: "#12", Granted: lineNow.Add(-5 * time.Minute)}, Title: "Roles"},
		{Lease: lease.Lease{Agent: "octo/builder-2", Task: "#30", Granted: lineNow.Add(-5 * time.Minute)}}, // back on #168, which closes #30
	}
	d.Status.Running = []route.RunningAgent{{Name: "s-1", StartID: "s-1", Role: route.RoleReviewer, PR: 164}, {Name: "octo/builder-1", Role: route.RoleBuilder, Task: "#12"},
		{Name: "octo/builder-2", Role: route.RoleBuilder, Task: "#30"}}
	d.Over.Pulls = []overviewPull{
		{Number: 168, Title: "Export", Phase: stats.PhaseTests, ByAgent: true, Tasks: []int{30}},
		{Number: 103, Title: "Import", Phase: stats.PhaseChangesAsked, Opener: "octo"},
		{Number: 170, Title: "Search", Phase: stats.PhaseReady, State: "Ready to merge", ByAgent: true},
		{Number: 164, Title: "Sign-in", Phase: stats.PhaseReviewAgent, ByAgent: true},
	}
	d.Stuck = []stuckLine{{Item: stuck.Item{Kind: stuck.ChangesNotFixed, Ref: "PR #103"}}}
	d.Waits = route.WaitCounts{AfterTask: 2, Folder: 1}
	d.Folders = []route.FolderLoad{{Folder: "web", Waiting: 1}, {Folder: "docs"}}
	d.Merges = []mergeSeen{{PR: 172, At: lineNow.Add(-time.Minute)}, {PR: 171, At: lineNow.Add(-13 * time.Hour)}}
	return d
}

// The line comes from Today's saved cards: one row per change, by its title,
// at its place; the tasks that wait; and main with today's merges.
func TestLineFromCards(t *testing.T) {
	t.Parallel()
	l := lineCards().line(lineNow, time.UTC)
	want := []string{
		"Import | octo, #103 | Needs you | stop | 2 | /r/acme/app/pr/103",
		"Search | Agent, #170 | Next to merge | now | 3 | /r/acme/app/pr/170",
		"Sign-in | Agent, #164 | In review | now | 2 | /r/acme/app/pr/164",
		"Export | Agent, #168 | Testing | now | 1 | /r/acme/app/pr/168",
		"Roles | builder-1, #12 | Writing, 5 min | now | 0 | /r/acme/app/task/%2312",
	}
	var got []string
	for _, r := range l.Rows {
		got = append(got, fmt.Sprintf("%s | %s | %s | %s | %d | %s", r.Title, r.Who, r.Words, r.State, r.Place, r.Href))
	}
	if !slices.Equal(got, want) || l.More != 0 {
		t.Fatalf("rows, %d more:\n%s\nwant:\n%s", l.More, strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if l.Title != "5 changes on the way to main" || l.Action != nil {
		t.Errorf("title %q, action %+v", l.Title, l.Action)
	}
	if len(l.Waits) != 2 || l.Waits[1].Text != "waits for a busy folder, web" {
		t.Errorf("waits = %+v", l.Waits)
	}
	if m := l.Main; m.Red || m.State != "Tests pass" || !m.Known || m.Merged != 1 || len(m.Last) != 2 || m.Last[0].When != agoMark(lineNow.Add(-time.Minute), lineNow) || m.Last[1].When != agoMark(lineNow.Add(-13*time.Hour), lineNow) || m.Last[0].Full != "Thu Dec 24, 11:59 UTC" {
		t.Errorf("main = %+v", m)
	}
}

// A builder that still holds its claim after opening its pull request isn't
// fixing it: only a fixer is, or whoever works on one that failed.
func TestLineBuilderHoldingItsClaimIsNotFixing(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		role, phase string
		red         bool
		words       string
	}{
		{route.RoleBuilder, stats.PhaseReviewAgent, false, "Waits for review"},
		{route.RoleBuilder, stats.PhaseReady, true, "Held"},
		{route.RoleBuilder, stats.PhaseTestsFailed, false, "Fixing"},
		{route.RoleBuilder, stats.PhaseChangesAsked, false, "Fixing"},
		{route.RoleBuilder, stateConflict, false, "Fixing"},
		{route.RoleFixer, stats.PhaseHeld, false, "Fixing"},
	} {
		d := liveData{Repo: "acme/app"}
		d.Status.MainRed = c.red
		d.Over.Pulls = []overviewPull{{Number: 7, Title: "x", Phase: c.phase, Tasks: []int{30}}}
		d.Status.Running = []route.RunningAgent{{Name: "octo/a", Role: c.role, Task: "#30"}}
		if got := d.line(lineNow, time.UTC).Rows[0].Words; got != c.words {
			t.Errorf("%s on %s (main red %v): %q, want %q", c.role, c.phase, c.red, got, c.words)
		}
	}
}

// A change that waits for a person is never "nothing is moving, add a
// task"; and cards saved before an update offer nothing to press.
func TestLineOnlyWhatNeedsYou(t *testing.T) {
	t.Parallel()
	d := liveData{Repo: "acme/app"}
	d.Over.Pulls = []overviewPull{{Number: 7, Title: "x", Phase: stats.PhaseReviewPeople}}
	if l := d.line(lineNow, time.UTC); l.Title != "1 change waits for you" || l.Text != "" || l.Action != nil {
		t.Errorf("%q, %q, %+v", l.Title, l.Text, l.Action)
	}
	d.Over.Pulls = append(d.Over.Pulls, overviewPull{Number: 8, Title: "y", Phase: stats.PhaseNoTests})
	if l := d.line(lineNow, time.UTC); l.Title != "2 changes wait for you" {
		t.Errorf("two: %q", l.Title)
	}
	old := liveData{Repo: "acme/app", Older: true}
	old.Over.Pulls = []overviewPull{{Number: 45, Title: "Wording", Phase: stats.PhaseDraft}}
	if l := old.line(lineNow, time.UTC); l.Action != nil || strings.Contains(l.Text, "Add a task") {
		t.Errorf("older cards: %q, %+v", l.Text, l.Action)
	}
}

// Add a task shows only to someone Work would show the form to.
func TestLineAddTaskNeedsWriteAccess(t *testing.T) {
	t.Parallel()
	tp := newTaskPageTest(t, "write")
	for _, perm := range []string{"write", "read"} {
		tp.perm(perm)
		seedLive(tp.app, "acme/app", true, time.Now(), liveData{Repo: "acme/app"}, false)
		_, part := get(t, tp.c, tp.srv.URL+"/r/acme/app/junction")
		if !strings.Contains(part, "Nothing is moving right now") || strings.Contains(part, "tasks?add=1") != (perm == "write") {
			t.Errorf("with %s access:\n%s", perm, part)
		}
	}
}

// Merged today is the viewer's own day.
func TestLineMergedTodayIsTheViewersDay(t *testing.T) {
	t.Parallel()
	d := lineCards()
	if n := d.line(lineNow, time.FixedZone("ahead", 9*3600)).Main.Merged; n != 2 { // the day began at 15:00 UTC the day before
		t.Errorf("at UTC+9: %d, want 2", n)
	}
	d.Merges = append(d.Merges, mergeSeen{PR: 170, At: lineNow.Add(-8 * time.Hour)}) // 04:00 UTC
	if n := d.line(lineNow, time.FixedZone("behind", -5*3600)).Main.Merged; n != 1 {
		t.Errorf("at UTC-5: %d, want 1", n)
	}
	d.MergesKnown = false
	if d.line(lineNow, time.UTC).Main.Known {
		t.Error("a count that may be too low is shown")
	}
}

// The line and the Work board put every pull request in the same place with
// the same state, whatever its phase.
func TestLineAndBoardAgree(t *testing.T) {
	t.Parallel()
	phases := []string{stats.PhaseDraft, stats.PhaseTests, stats.PhaseTestsFailed, stats.PhaseNoTests, stateConflict, stateUnknown, stats.PhaseReviewAgent,
		stats.PhaseReviewPeople, stats.PhaseChangesAsked, stats.PhaseHeld, stats.PhaseReady}
	for _, red := range []bool{false, true} {
		for _, phase := range phases {
			d := liveData{Repo: "acme/app"}
			d.Status.MainRed = red
			d.Over.Pulls = []overviewPull{{Number: 7, Title: "x", Phase: phase, State: overviewLabel[phase]}}
			row := d.line(lineNow, time.UTC).Rows[0]
			b := buildWorkBoard(workIn{d: d, now: lineNow})
			wantCol := map[ui.Place]int{ui.PlaceBuilding: colPull, ui.PlaceTests: colPull, ui.PlaceReview: colReview, ui.PlaceMerging: colMerging}[row.Place]
			cards := b.Columns[boardColumn[wantCol]].Cards
			if len(cards) != 1 || cards[0].State != row.State {
				t.Errorf("%s (main red %v): the line says %s at %d, the board %+v", phase, red, row.State, row.Place, cards)
			}
		}
	}
}

// The newest merges say what they are, not only their numbers.
func TestNewestMergesShowTitles(t *testing.T) {
	t.Parallel()
	d := liveData{Repo: "acme/app", MergesKnown: true, Merges: []mergeSeen{{PR: 7, At: lineNow.Add(-time.Hour), Title: "Add search"}}}
	if last := d.line(lineNow, time.UTC).Main.Last; len(last) != 1 || last[0].Ref != "#7" || last[0].Title != "Add search" {
		t.Fatalf("newest merges %+v", last)
	}
	inOrder(t, renderPart(t, "mp-main", d.line(lineNow, time.UTC).Main), "#7 Add search</a>")
}

// A quiet day says why and offers the next step; a broken one names what
// waits; a paused one never says things are on their way.
func TestLineDays(t *testing.T) {
	t.Parallel()
	quiet := liveData{Repo: "acme/app", LastAgent: "builder-1", LastAgo: "1 hour ago"}
	quiet.Over.Pulls = []overviewPull{{Number: 45, Title: "Wording", Phase: stats.PhaseDraft}}
	l := quiet.line(lineNow, time.UTC)
	if l.Title != "Nothing is moving right now" || !strings.Contains(l.Text, "last asked for work 1 hour ago") || l.Action == nil || l.Action.Primary || l.Action.Href != "/r/acme/app/tasks?add=1" {
		t.Errorf("quiet: %q, %q, %+v", l.Title, l.Text, l.Action)
	}
	waits := liveData{Repo: "acme/app", Waits: route.WaitCounts{Ready: 1}, Next: &nextLine{Lead: "Next:", Text: "a reviewer starts when tests pass on", LinkText: "#2", After: "."}}
	if l := waits.line(lineNow, time.UTC); l.Text != "A reviewer starts when tests pass on #2." || l.Action != nil {
		t.Errorf("tasks wait: %q, %+v", l.Text, l.Action)
	}
	broken := lineCards()
	broken.Status.MainRed = true
	broken.Over.MainRed = &overviewMainRed{Since: lineNow.Add(-20 * time.Minute)}
	if l := broken.line(lineNow, time.UTC); l.Title != "1 change waits for the fix" || !l.Main.Red || l.Main.State != "Tests fail since 11:40 UTC" {
		t.Errorf("broken: %q, main %+v", l.Title, l.Main)
	}
	paused := lineCards()
	paused.Paused = true
	if l := paused.line(lineNow, time.UTC); l.Title != "Paused" {
		t.Errorf("paused: %q", l.Title)
	}
	failed := liveData{Repo: "acme/app", Err: "x"}
	if l := failed.line(lineNow, time.UTC); strings.Contains(l.Title, "Nothing") || l.Main.State == "Tests pass" {
		t.Errorf("unread: %q, main %q", l.Title, l.Main.State)
	}
	older := liveData{Repo: "acme/app", Older: true, Waits: route.WaitCounts{Ready: 1}}
	if l := older.line(lineNow, time.UTC); strings.Contains(l.Title, "Nothing") || len(l.Waits) != 0 || l.Main.Known {
		t.Errorf("cards from before an update: %q, waits %+v, merges known %v", l.Title, l.Waits, l.Main.Known)
	}
}

// The line answers at once from what is saved, the git host never
// answering: with nothing saved yet it says "Reading…" and asks again by
// itself, never waiting on the host.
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
	has(t, body, `id="junction"`, `id="right-now-title"`, `Reading…`, `hx-trigger="load delay:3s"`)
	code, page := get(t, c, srv.URL+"/r/acme/app/today")
	if code != http.StatusOK {
		t.Fatalf("GET today = %d", code)
	}
	// The page frame answers too; by now the read behind it may have given
	// up, so the line shows "Reading…" or what that read saved.
	has(t, page, `id="right-now-title"`, `<div id="junction"`)
}

// Today draws the line under Needs you; its own part asks again on the
// repository's events and swaps only itself; /live leaves it alone. Each
// track is labelled, and the summary for screen readers is spoken from one
// polite region outside the part.
func TestTodayLineSwapsOnlyItself(t *testing.T) {
	t.Parallel()
	app, srv := boardServer(t)
	app.Router.Leases.Grant("acme/app", "builder-1", "#5", []string{"web/**"}, time.Hour, time.Now())
	get(t, noFollow(), srv.URL+"/r/acme/app/junction")
	settleBackground(t, app)
	_, part := get(t, noFollow(), srv.URL+"/r/acme/app/junction")
	has(t, part, `<div id="junction"`, `hx-get="/r/acme/app/junction"`, `mp:changed`, `hx-swap="outerHTML"`, `data-changes="/r/acme/app/changes"`,
		`2 changes on the way to main</h2>`, `role="img" aria-label="Building: writing"`, `data-say="Right now: 2 changes on the way`, `<h3>Main</h3>`)
	if strings.Contains(part, "hx-swap-oob") || strings.Contains(part, `aria-live`) {
		t.Errorf("the part swaps something else or speaks itself:\n%s", part)
	}
	_, page := get(t, noFollow(), srv.URL+"/r/acme/app/today")
	inOrder(t, page, `<div id="junction"`, `id="right-now-title"`, `<p id="junction-news" class="sr-only" aria-live="polite"></p>`, `id="right-now"`)
	_, live := get(t, noFollow(), srv.URL+"/r/acme/app/live")
	if strings.Contains(live, "mp-line") || strings.Contains(live, `id="junction"`) {
		t.Errorf("/live redraws the line:\n%s", live)
	}
}

// Nothing moves under reduced motion; the polite summary is said at most
// once a minute.
func TestLineMotionAndSpeech(t *testing.T) {
	t.Parallel()
	css, err := os.ReadFile("static/app.css")
	if err != nil {
		t.Fatal(err)
	}
	_, block, ok := strings.Cut(string(css), "/* Line */")
	if !ok {
		t.Fatal("no Line block in app.css")
	}
	// Motion runs only when the person allows it: the animation sits inside
	// a no-preference query, so a reduce rule's lower specificity can't let
	// it through (review of #300).
	has(t, block, "@media (prefers-reduced-motion: no-preference) { .mp-line-row.now .mp-line-pill i { animation: line-beat 2s ease-in-out infinite; } }")
	if strings.Contains(block, "\n.mp-line-row.now .mp-line-pill i { animation") {
		t.Error("the animation sits outside the no-preference query")
	}
	js, err := os.ReadFile("static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	has(t, string(js), "var junctionSayEvery = 60000;", `getElementById("junction-news")`)
}

// "Everything else carries on without you" only while something is worked
// on: a pull request that only waits doesn't carry on.
func TestAnswerIsNeverTooHopeful(t *testing.T) {
	t.Parallel()
	const hopeful = "Everything else carries on without you."
	d := liveData{Repo: "acme/app", Top: &overviewCard{Facts: factsNeeds}}
	for phase, want := range map[string]bool{stateUnknown: false, stateConflict: false, stats.PhaseHeld: false, stats.PhaseTests: true} {
		d.Over.Pulls = []overviewPull{{Number: 7, Title: "x", Phase: phase}}
		if got := d.AnswerText() == hopeful; got != want {
			t.Errorf("%s: hopeful %v, want %v (%q)", phase, got, want, d.AnswerText())
		}
	}
}

// Merges come from the saved events and the ones in memory, each once and
// newest first. However busy the repository, people's merges are counted;
// when they can't all be read, their number isn't known.
func TestMergesSeen(t *testing.T) {
	t.Parallel()
	merge := func(pr, ago int) events.Event {
		return events.Event{At: lineNow.Add(-time.Duration(ago) * time.Minute), Repo: "acme/app", Kind: events.PRMerged, PR: pr}
	}
	log := &events.Log{}
	log.Add(merge(5, 600))
	for range events.KeepPerRepo { // pushes 5 out of memory
		log.Add(events.Event{At: lineNow.Add(-time.Hour), Repo: "acme/app", Kind: events.ClaimGranted, Task: "#1"})
	}
	log.Add(merge(6, 30))
	saved := savedMain{fakeStats: newFakeStats(), main: []events.Event{merge(4, 700), merge(5, 600), merge(6, 30), {At: lineNow, Kind: events.MainRed}}}
	for name, c := range map[string]struct {
		log   *events.Log
		usage any
		want  []int
		known bool
	}{
		"saved and in memory":   {log, saved, []int{6, 5, 4}, true},
		"no database":           {log, newFakeStats(), []int{6}, false},
		"the read fails":        {log, savedMain{fakeStats: newFakeStats(), err: errors.New("down")}, []int{6}, false},
		"nothing to read":       {nil, nil, nil, false},
		"a quiet one in memory": {&events.Log{}, nil, nil, true},
	} {
		got, known := mergesSeen(context.Background(), c.log, c.usage, "acme/app", lineNow)
		var prs []int
		for _, m := range got {
			prs = append(prs, m.PR)
		}
		if known != c.known || !slices.Equal(prs, c.want) {
			t.Errorf("%s: merges %v, known %v; want %v, %v", name, prs, known, c.want, c.known)
		}
	}
}

// A fixer on a pull request not in the list is called by its task's title,
// else by what it does, never "no title yet".
func TestLineFixerTitle(t *testing.T) {
	t.Parallel()
	d := liveData{Repo: "acme/app"}
	d.Working = []working{{Lease: lease.Lease{Agent: "octo/b", Task: "#12"}, Title: "Roles"}}
	d.Status.Running = []route.RunningAgent{
		{Name: "s-1", StartID: "s-1", Role: route.RoleFixer, PR: 55, Task: "#12"},
		{Name: "s-2", StartID: "s-2", Role: route.RoleFixer, PR: 56},
	}
	var titles []string
	for _, r := range d.line(lineNow, time.UTC).Rows {
		titles = append(titles, r.Title)
	}
	for _, want := range []string{"Roles", "Fixing pull request #56"} {
		if !slices.Contains(titles, want) || strings.Contains(strings.Join(titles, "|"), "no title yet") {
			t.Errorf("titles %q, want %q", titles, want)
		}
	}
}
