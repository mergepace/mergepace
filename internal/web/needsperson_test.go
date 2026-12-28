package web

import (
	"context"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agents"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/stuck"
	"github.com/mergepace/mergepace/internal/web/needslist"
)

func TestBannerCountsViewerNeeds(t *testing.T) {
	t.Parallel()

	_, app, _, _ := signedInMergeSite(t)
	ctx := context.Background()
	app.SeenAgents.Note(ctx, "acme/app", agents.Sighting{Name: "b1"}, time.Now())
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.OnlyKnownAgents = true }); err != nil {
		t.Fatal(err)
	}
	held := []heldRow{{Ref: "#9"}, {Ref: "#10"}}
	// Two held tasks wait: the cached card says 2; the agent makes 3.
	top := needsYouCard(2, "")
	d := liveData{Repo: "acme/app", Waiting: 2, Held: held, Top: &top}
	app.liveForViewer(ctx, httptest.NewRequest("GET", "/r/acme/app/live", nil), &d)
	if d.Waiting != 3 || d.Top.Title != "3 things need you" || top.Title != "2 things need you" {
		t.Fatalf("waiting %d, title %q (cached %q), want 3 and %q", d.Waiting, d.Top.Title, top.Title, "3 things need you")
	}
	if n := d.FirstNeed(); n == nil || n.Text != "An agent isn't accepted yet" || d.NeedsMore() != 2 {
		t.Fatalf("first %+v, more %d, want the agent and 2 more", n, d.NeedsMore())
	}
	// This viewer can't change the repository: the state card counts too.
	if d.State == nil || d.State.Title != "3 things need an admin" {
		t.Errorf("state card %+v, want 3 things need an admin", d.State)
	}
	d.State = nil
	var out strings.Builder
	if err := app.pageTemplates("repo").ExecuteTemplate(&out, "statuscard", d); err != nil {
		t.Fatal(err)
	}
	// The answer is one sentence, counted from Needs you's own items (the
	// agent, and the held tasks as one item); the list below names them.
	if !strings.Contains(out.String(), `<h1 id="status-title">2 things need you</h1>`) || strings.Contains(out.String(), "and 2 more") {
		t.Errorf("banner:\n%s", out.String())
	}
}

func TestBannerTextShowsLocalTimes(t *testing.T) {
	t.Parallel()

	app, _ := tokenServer(t)
	at := time.Now().Add(time.Hour).UTC().Format("15:04") + " UTC"
	d := liveData{Repo: "acme/app", Waiting: 1, Top: &overviewCard{Facts: factsNeeds, Title: "1 thing needs you"},
		Stuck: []stuckLine{{Item: stuck.Item{Kind: stuck.Held, Why: "Waits until " + at + "."}}}}
	var out strings.Builder
	if err := app.pageTemplates("repo").ExecuteTemplate(&out, "livebody", d); err != nil {
		t.Fatal(err)
	}
	// The answer names no item (one sentence); Needs you does, in local time.
	if !strings.Contains(out.String(), `Waits until <time datetime=`) {
		t.Errorf("the banner shows UTC:\n%s", out.String())
	}
}

// #4498: Watching only counts in "N things need you" and in "and N more".
func TestNeedsMoreCountsWatchingOnly(t *testing.T) {
	t.Parallel()

	top := needsYouCard(1, "")
	d := liveData{Repo: "acme/app", Waiting: 1, Held: []heldRow{{Ref: "#9"}}, Top: &top}
	d.needsMore(1)
	if d.Top.Title != "2 things need you" || d.NeedsMore() != 1 || top.Title != "1 thing needs you" {
		t.Fatalf("title %q (cached %q), more %d", d.Top.Title, top.Title, d.NeedsMore())
	}
	ok := &overviewCard{Tone: "ok", Title: "Nothing needs you", Facts: factsYes}
	d = liveData{Repo: "acme/app", Top: ok, TurnOn: &turnOnNeed{}}
	d.needsMore(1)
	if d.Top.Title != "1 thing needs you" || d.FirstNeed().Text != "Watching only: agents get no tasks" || d.NeedsMore() != 0 {
		t.Fatalf("title %q, first %+v", d.Top.Title, d.FirstNeed())
	}
}

// repo_status says in held when too many pull requests are open for new
// work to start, from the status it is given (any server copy says it).
func TestRepoStatusHeldSaysLandingIsTheLimit(t *testing.T) {
	t.Parallel()
	_, app, _, _, _ := levelsSite(t)
	ctx := context.Background()
	want := "Landing is the limit: 30 pull requests open, about 4 can merge in 2 hours. New work waits until fewer are open."
	st := route.Status{AgentPulls: 30, OpenLimit: 4, OpenLimitPerHour: 2}
	if held := app.statusFor(ctx, "acme/app", st).Held; !slices.Contains(held, want) {
		t.Fatalf("held %q, want %q", held, want)
	}
	st.AgentPulls = 3
	for _, l := range app.statusFor(ctx, "acme/app", st).Held {
		if strings.HasPrefix(l, "Landing is the limit") {
			t.Fatalf("held %q under the limit", l)
		}
	}
}

// A pull request that waits for a person and that the checklist finds
// something missing on lists each line once under its Needs you row, with
// the next step; with nothing missing it adds nothing (#6112).
func TestChecklistNeedLines(t *testing.T) {
	t.Parallel()
	if got := checklistNeedLines(overviewPull{Number: 7}); got != nil {
		t.Fatalf("lines for a pull request with nothing missing: %v", got)
	}
	p := overviewPull{Number: 7, Title: "Fix it", Link: "https://example.test/7", Phase: stats.PhaseReviewPeople, Needs: "needs 1 person",
		Checklist: []string{"This changes code but no test file. Add a test."}}
	d := liveData{Repo: "acme/app", Over: overview{Pulls: []overviewPull{p}, ForYou: []overviewPull{p}}}
	n := 0
	for _, r := range d.NeedRows() {
		if r.Title == "Approve #7 “Fix it”" {
			n++
			if got := strings.Join(r.Details, "\n"); strings.Count(got, "Add a test.") != 1 {
				t.Fatalf("details %q", got)
			}
		}
	}
	if n != 1 {
		t.Fatalf("Needs you has %d rows for #7, want 1", n)
	}
}

// A strong task no connection of its size can take waits under Needs you
// as "Connect a strong agent" with one button, "Add a strong connection"
// (#21); a hold for the code host's limit, or for standard work, keeps
// its own row.
func TestNeedRowsStrongTaskWaits(t *testing.T) {
	t.Parallel()
	since := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	strong := stuckLine{Item: stuck.Item{Kind: stuck.StartBlocked, Ref: "acme/app", Since: since,
		Why: "No builder can be started for acme/app: the work needs a strong agent and no builder connection of that tier or stronger is working. Give a connection that tier on the Agents page."}}
	limited := stuckLine{Item: stuck.Item{Kind: stuck.StartBlocked, Ref: "acme/app", Since: since,
		Why: "No builder can be started for acme/app: the work needs a strong agent and the builder connections of that tier or stronger wait, because their runs hit or came close to the code host's API limit."}}
	d := liveData{Repo: "acme/app", Stuck: []stuckLine{strong, limited}}
	rows := d.NeedRows()
	if len(rows) != 2 {
		t.Fatalf("rows %+v", rows)
	}
	r := rows[0]
	if r.Title != "Connect a strong agent: 1 task waits" || r.Action == nil || r.Action.Label != "Add a strong connection" ||
		!strings.Contains(r.Action.Href, "tier=strong") || len(r.Also) != 0 {
		t.Fatalf("row %+v action %+v", r, r.Action)
	}
	if rows[1].Title == r.Title {
		t.Errorf("the code host limit's hold read as a missing strong connection: %+v", rows[1])
	}
	d.Stuck = []stuckLine{strong, strong}
	if rows := d.NeedRows(); len(rows) != 1 || rows[0].Title != "Connect a strong agent: 2 tasks wait" {
		t.Errorf("two: %+v", rows)
	}
}

// Today lists what holds up the most first, one row for a pull request that is
// stuck and waits for a person, and what holds nothing up under its heading.
func TestNeedsYouListsWhatBlocksMostFirst(t *testing.T) {
	t.Parallel()
	pr := func(n int) overviewPull {
		return overviewPull{Number: n, Title: "Change " + strconv.Itoa(n), Needs: "needs 1 person"}
	}
	d := liveData{Repo: "acme/app", PullBlocks: map[int]int{8: 2}, Over: overview{ForYou: []overviewPull{pr(7), pr(8)}},
		TestFiles: &testFilesNeed{Patterns: []string{"spec/**"}},
		Stuck:     []stuckLine{{Item: stuck.Item{Kind: stuck.ReviewWaiting, Ref: "PR #8", Why: "It waits for a review."}}}}
	var b strings.Builder
	if err := newWebTest(t).App.pageTemplates("repo").ExecuteTemplate(&b, "livebody", d); err != nil {
		t.Fatal(err)
	}
	body := b.String()
	inOrder(t, body, "Approve #8 “Change 8”", "It waits for a review.", "Approve #7 “Change 7”", needslist.LaterTitle, "Accept or ignore new test files")
	if n := strings.Count(body, `<li class="today-need"`); n != 3 {
		t.Errorf("%d rows, want 3:\n%s", n, body)
	}
}
