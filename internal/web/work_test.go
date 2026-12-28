package web

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/stuck"
	"github.com/mergepace/mergepace/internal/web/ui"
)

// #468: peek says whether the worker key's role has work; a start key's
// tier limits next_task; work/end ends a start key.
func TestWorkPeekTierAndEnd(t *testing.T) {
	t.Parallel()

	h := newDispatchHost(t)
	app := h.app
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	srv := serveApp(t, app)
	now := app.Now()
	mk := func(role string) (string, agenttoken.Claims) {
		tok, c, _ := app.Tokens.MakeWorker([]string{"acme/app"}, role, "", 0, now)
		app.Issued.Add(c, now)
		return tok, c
	}
	builder, _ := mk("builder")
	reviewer, _ := mk("reviewer")
	peek := func(tok, tier string) map[string]any {
		st, out := post(t, srv.URL+"/api/v1/work/peek", tok, `{"repo":"acme/app","tier":"`+tier+`"}`)
		if st != http.StatusOK {
			t.Fatalf("peek: %d %v", st, out)
		}
		return out
	}
	if out := peek(builder, "standard"); out["work"] != false {
		t.Fatalf("quiet repository: %v", out)
	}
	h.set(func() {
		h.issues = []string{`{"number":7,"title":"Change logins","body":"Paths: internal/auth/login.go","html_url":"https://x/7"}`}
	})
	if out := peek(builder, "standard"); out["work"] != false {
		t.Fatalf("a strong task offered to a standard worker: %v", out)
	}
	if out := peek(builder, "strong"); out["work"] != true {
		t.Fatalf("a strong task not offered to a strong worker: %v", out)
	}
	// A standard start key's next_task doesn't hand out the strong task.
	_, out := post(t, srv.URL+"/api/v1/work/start-key", builder, `{"repo":"acme/app","tier":"standard"}`)
	sk := out["token"].(string)
	if st, out := post(t, srv.URL+"/api/v1/next", sk, `{"repo":"acme/app","agent":"w-1"}`); st != http.StatusOK || out["status"] == "assigned" {
		t.Fatalf("standard start key got the strong task: %d %v", st, out)
	}
	// Another worker key can't end it; its own can.
	post(t, srv.URL+"/api/v1/work/end", reviewer, `{"token":"`+sk+`"}`)
	if st, _ := post(t, srv.URL+"/api/v1/next", sk, `{"repo":"acme/app","agent":"w-1"}`); st != http.StatusOK {
		t.Fatalf("another worker ended the start key: %d", st)
	}
	post(t, srv.URL+"/api/v1/work/end", builder, `{"token":"`+sk+`"}`)
	if st, _ := post(t, srv.URL+"/api/v1/next", sk, `{"repo":"acme/app","agent":"w-1"}`); st != http.StatusUnauthorized {
		t.Fatalf("start key after work/end: %d", st)
	}
	// Reviewers: pull requests waiting for review.
	h.set(func() { h.pulls = []string{agentPull(1, "h1", -60*60*1e9)} })
	app.keepAnswer(answer(1, "h1", github.ChecksPassing, mergerule.ReviewerAgent, false))
	if out := peek(reviewer, "standard"); out["work"] != true || len(out["prs"].([]any)) != 1 {
		t.Fatalf("reviewer peek: %v", out)
	}
	// A repository outside the key looks unknown.
	if st, _ := post(t, srv.URL+"/api/v1/work/peek", builder, `{"repo":"acme/other"}`); st != http.StatusNotFound {
		t.Fatalf("peek outside the key: %d", st)
	}
	// An access key can't peek.
	tok, c, _ := app.Tokens.Make("acme/app", "", now)
	app.Issued.Add(c, now)
	if st, _ := post(t, srv.URL+"/api/v1/work/peek", tok, `{"repo":"acme/app"}`); st != http.StatusForbidden {
		t.Fatalf("access key peeking: %d", st)
	}
}

// seedComputed keeps acme/app's cards as a read makes them now.
func seedComputed(t *testing.T, app *Server) {
	t.Helper()
	d, unreadable := app.computeLive(context.Background(), "acme/app")
	if unreadable || d.Err != "" {
		t.Fatalf("cards: %v %q", unreadable, d.Err)
	}
	seedCards(app, d)
}

// postNoFollow posts form v to path on site as a page form would, and
// answers the code, where it redirects and the body.
func postNoFollow(t *testing.T, c *http.Client, site, path string, v url.Values) (int, string, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, site+path, strings.NewReader(v.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", site)
	cc := *c
	cc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := cc.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header.Get("Location"), string(b)
}

// #191: Allow on a held task is on the Work board, through the Allow
// handler, and comes back to the board; pressed on Today it still goes
// back to Today.
func TestWorkAllowFromTheBoard(t *testing.T) {
	t.Parallel()
	srv, app, c, book := heldSite(t, "write")
	app.AllowTask = book.allow
	seedComputed(t, app)
	_, b := get(t, c, srv.URL+"/r/acme/app/tasks")
	at := strings.Index(b, `<form method="post" action="/r/acme/app/tasks/allow" class="ui-act"><input type="hidden" name="task" value="#50">`)
	if at < 0 || !strings.Contains(b[at:], `<input type="hidden" name="back" value="work">`) || !strings.Contains(b, "Waits for you to allow it") {
		t.Fatalf("no Allow on #50's card:\n%s", b)
	}
	code, loc, body := postNoFollow(t, c, srv.URL, "/r/acme/app/tasks/allow", url.Values{"task": {"#50"}, "back": {"work"}})
	if code != http.StatusSeeOther || loc != "/r/acme/app/tasks" {
		t.Fatalf("allow from the board: %d %q\n%s", code, loc, body)
	}
	if w := waitsFor(t, app, "#50"); w == route.NeedsPersonWaits {
		t.Fatalf("#50 still held: %q", w)
	}
	if code, loc, _ := postNoFollow(t, c, srv.URL, "/r/acme/app/tasks/allow", url.Values{"task": {"#51"}}); code != http.StatusSeeOther || loc != "/r/acme/app" {
		t.Fatalf("allow from Today: %d %q", code, loc)
	}
	// Someone who may not allow sees no Allow on the board.
	srv2, app2, c2, _ := heldSite(t, "read")
	seedComputed(t, app2)
	if _, b := get(t, c2, srv2.URL+"/r/acme/app/tasks"); strings.Contains(b, "tasks/allow") {
		t.Fatalf("Allow shown to a reader:\n%s", b)
	}
}

// #191: Hand out again on a task set aside is on the board, through its
// handler, and comes back to the board.
func TestWorkHandOutAgainFromTheBoard(t *testing.T) {
	t.Parallel()
	srv, app, c, _ := roundsSite(t, "write")
	// An agent asks for work: #50 is passed over, set aside (as on Today).
	if res, err := app.Router.Next(context.Background(), "acme/app", "octo/b1"); err != nil || res.Task == nil || res.Task.Ref != "#51" {
		t.Fatalf("next_task: %+v %v", res, err)
	}
	d, _ := app.computeLive(context.Background(), "acme/app")
	// Today's Stuck now names it, as a read with its last round does.
	why := "#50 had 3 review rounds (the last on #812), so it is set aside."
	d.Stuck = stuckLines(changeLinks{}, "acme/app", []stuck.Item{{Kind: stuck.Held, Ref: "acme/app", Since: time.Now().Add(-time.Hour), Why: why}})
	seedCards(app, d)
	_, b := get(t, c, srv.URL+"/r/acme/app/tasks")
	at := strings.Index(b, `<form method="post" action="/r/acme/app/tasks/hand-out-again" class="ui-act"><input type="hidden" name="task" value="#50">`)
	if at < 0 || !strings.Contains(b[at:], `name="back" value="work"`) || !strings.Contains(b, "Too many review rounds") {
		t.Fatalf("no Hand out again on #50's card:\n%s", b)
	}
	code, loc, body := postNoFollow(t, c, srv.URL, "/r/acme/app/tasks/hand-out-again", url.Values{"task": {"#50"}, "back": {"work"}})
	if code != http.StatusSeeOther || loc != "/r/acme/app/tasks" {
		t.Fatalf("hand out again from the board: %d %q\n%s", code, loc, body)
	}
	if w := waitsFor(t, app, "#50"); w == route.ReviewRoundsWaits {
		t.Fatal("#50 still set aside")
	}
}

// workCardsOf is the board's cards as "column: title · note · state".
func workCardsOf(b workBoard) []string {
	var out []string
	for _, c := range b.Columns {
		for _, k := range c.Cards {
			out = append(out, c.Name+": "+k.Title+" · "+k.Note+" · "+k.State)
		}
	}
	return out
}

// #191: every task and pull request lands in its column with one plain
// note (why it waits, who works on it, how long) and its state; the
// columns are the design's, in order.
func TestWorkBoardPlacesEveryCard(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 15, 0, 0, 0, time.UTC)
	d := liveData{Repo: "acme/app", CanAllow: true, CanHandOut: true,
		Queue: []route.Queued{
			{Task: route.Task{Ref: "#5", Title: "Faster sign-in page"}},
			{Task: route.Task{Ref: "#6", Title: "Pricing"}, WaitsFor: "PR #12"},
			{Task: route.Task{Ref: "#7", Title: "CI tweak"}, WaitsFor: route.NeedsPersonWaits},
			{Task: route.Task{Ref: "#8", Title: "Big one"}, WaitsFor: route.ReviewRoundsWaits},
			{Task: route.Task{Ref: "#9", Title: "Odd"}, WaitsFor: route.NeedsFixWaits},
		},
		Working: []working{{Lease: lease.Lease{Agent: "builder-1", Task: "#3", Paths: []string{"web/**"}, Granted: now.Add(-12 * time.Minute), LastSeen: now}, Title: "Explain stuck work"}},
		Over: overview{Pulls: []overviewPull{
			{Number: 168, Title: "Weekly report email", Phase: stats.PhaseTests},
			{Number: 10, Title: "Owner-less organizations", Phase: stats.PhaseReviewPeople, Needs: "needs 1 person", AllowTask: "#4"},
			{Number: 103, Title: "Billing copy", Phase: stats.PhaseChangesAsked},
			{Number: 164, Title: "Dark mode", Phase: stats.PhaseReady},
			{Number: 170, Title: "In a group", Phase: stats.PhaseTests},
		}},
		Trains: []trainView{{Number: 1, PRs: []int{170}}},
	}
	merged := []events.Event{
		{Kind: events.PRMerged, PR: 15, At: now.Add(-2 * time.Hour), Title: "Add dark mode"},
		{Kind: events.PRMerged, PR: 16, At: now.Add(-3 * time.Hour)},  // no title saved
		{Kind: events.PRMerged, PR: 14, At: now.Add(-20 * time.Hour)}, // yesterday
	}
	b := buildWorkBoard(workIn{d: d, merged: merged, now: now})
	var names []string
	for _, c := range b.Columns {
		names = append(names, c.Name)
	}
	if got := strings.Join(names, " → "); got != "Up next → Working → Tests and review → Merging → Merged today" {
		t.Fatalf("columns %s", got)
	}
	want := []string{
		"Up next: Faster sign-in page · #5 · Next in line · next",
		"Up next: Pricing · #6 · After #12 merges · hold",
		"Up next: CI tweak · #7 · Waits for you to allow it · stop",
		"Up next: Big one · #8 · Too many review rounds: hand it out again or split it · stop",
		"Up next: Odd · #9 · Its list of files can't be read: correct it on the task · stop",
		"Working: Explain stuck work · #3 · builder-1 · 12 min · now",
		"Tests and review: Weekly report email · #168 · tests running · now",
		"Tests and review: Owner-less organizations · #10 · allow its task or close it · stop",
		"Tests and review: Billing copy · #103 · changes asked · hold",
		"Merging: Dark mode · #164 · next to merge · now",
		"Merging: In a group · #170 · merging · now",
		"Merged today: Add dark mode · #15 · merged 2 hours ago · done",
		"Merged today: A pull request with no title yet, #16 · #16 · merged 3 hours ago · done",
	}
	if got := workCardsOf(b); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("cards:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	// Each card opens its task page; Allow and Hand out again are on the
	// cards that need them, posting back to the board.
	up := b.Columns[boardColumn[colUpNext]].Cards
	if up[0].Href != "/r/acme/app/task/%235" || b.Columns[boardColumn[colReview]].Cards[1].Href != "/r/acme/app/pr/10" {
		t.Errorf("links %q %q", up[0].Href, b.Columns[boardColumn[colReview]].Cards[1].Href)
	}
	labels := func(k ui.TaskCard) string {
		var out []string
		for _, a := range k.Menu {
			out = append(out, a.Label)
		}
		return strings.Join(out, ",")
	}
	if labels(up[0]) != "" || labels(up[2]) != "Allow" || labels(up[3]) != "Hand out again" || labels(b.Columns[boardColumn[colReview]].Cards[1]) != "Allow" {
		t.Errorf("menus: %q %q %q %q", labels(up[0]), labels(up[2]), labels(up[3]), labels(b.Columns[boardColumn[colReview]].Cards[1]))
	}
	// Without the right, no buttons: nothing gets looser on the board.
	d.CanAllow, d.CanHandOut = false, false
	for _, c := range buildWorkBoard(workIn{d: d, now: now}).Columns {
		for _, k := range c.Cards {
			if len(k.Menu) > 0 {
				t.Errorf("%s has a menu for someone who may not act", k.Title)
			}
		}
	}
	// No word the design keeps off screen in any note.
	if w := shownWords(strings.Join(workCardsOf(b), "\n")); len(w) > 0 {
		t.Errorf("notes show %v", w)
	}
}

// #191: Mergepace's list's tasks get Edit, Move up (above the card over it,
// through the list's own Save) and Remove for someone who may change them;
// a task added after the cards were read shows at once; All / Needs you /
// Mine filter the cards, and Up next folds past 5.
func TestWorkBoardListTasksAndFilters(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 15, 0, 0, 0, time.UTC)
	readAt, added := now.Add(-time.Minute), now.Add(-2*time.Hour)
	d := liveData{Repo: "acme/app", Queue: []route.Queued{
		{Task: route.Task{Ref: "LIN-1", Title: "Mine", Priority: 1, SourceName: config.SourceBuiltin, Order: added}},
		{Task: route.Task{Ref: "#7", Title: "Held"}, WaitsFor: route.NeedsPersonWaits},
	}, Over: overview{Pulls: []overviewPull{{Number: 9, Title: "My pull request", Phase: stats.PhaseTests, Opener: "octo"}}}}
	own := []ownTaskRow{
		{Ref: "LIN-1", Title: "Mine", Paths: []string{"web/**"}, Priority: 1, By: "octo", Added: added, Changed: readAt.Add(-time.Hour)},
		{Ref: "LIN-2", Title: "Just added", Priority: 3, By: "octo", Added: now, Changed: now},
		{Ref: "LIN-3", Title: "Old, not in the cards", By: "someone", Changed: readAt.Add(-time.Hour)},
	}
	in := workIn{d: d, own: own, canWrite: true, login: "octo", now: now, readAt: readAt}
	b := buildWorkBoard(in)
	up := b.Columns[boardColumn[colUpNext]].Cards
	if len(up) != 3 || up[0].Title != "Just added" || up[0].State != ui.StateNext {
		t.Fatalf("Up next: %+v", up)
	}
	menu := up[1].Menu
	if len(menu) != 3 || menu[0].Href != "/r/acme/app/tasks?edit=LIN-1" || menu[2].Href != "/r/acme/app/tasks?remove=LIN-1#remove-task" || menu[1].Post != "/r/acme/app/tasks/edit" {
		t.Fatalf("menu: %+v", menu)
	}
	fields := map[string]string{}
	for _, f := range menu[1].Fields {
		fields[f.Name] = f.Value
	}
	if fields["ref"] != "LIN-1" || fields["move"] != "up" || fields["back"] != "work" {
		t.Fatalf("Move up posts %v", fields)
	}
	// The first card can't move up; a reader gets no menu.
	if l := up[0].Menu; len(l) != 2 || l[1].Label != "Remove" {
		t.Errorf("the first card's menu: %+v", l)
	}
	in.canWrite = false
	if m := buildWorkBoard(in).Columns[boardColumn[colUpNext]].Cards[0].Menu; m != nil {
		t.Errorf("a reader's menu: %+v", m)
	}
	in.canWrite = true

	count := func(b workBoard) string {
		var out []string
		for _, c := range b.Columns {
			out = append(out, strconv.Itoa(c.Count))
		}
		return strings.Join(out, " ")
	}
	in.show = workShowNeeds
	if got := count(buildWorkBoard(in)); got != "1 0 0 0 0" {
		t.Errorf("Needs you: %s", got)
	}
	in.show = workShowMine
	nb := buildWorkBoard(in)
	if got := count(nb); got != "2 0 1 0 0" {
		t.Errorf("Mine: %s", got)
	}
	if !nb.Filters[2].On || nb.Filters[2].Href != "/r/acme/app/tasks?show=mine" || nb.Filters[0].Href != "/r/acme/app/tasks" {
		t.Errorf("filters: %+v", nb.Filters)
	}
	// Nobody signed in: no Mine.
	in.show, in.login = "", ""
	if f := buildWorkBoard(in).Filters; len(f) != 2 {
		t.Errorf("filters without sign-in: %+v", f)
	}
	// Up next shows 5, then "N more" opens them all.
	for i := range 6 {
		in.d.Queue = append(in.d.Queue, route.Queued{Task: route.Task{Ref: "#" + strconv.Itoa(20+i), Title: "More"}})
	}
	col := buildWorkBoard(in).Columns[boardColumn[colUpNext]]
	if len(col.Cards) != 5 || col.Count != 9 || col.More == nil || col.More.Label != "4 more" || col.More.Href != "/r/acme/app/tasks?all=1#col-up-next" {
		t.Fatalf("Up next folded: %d cards of %d, %+v", len(col.Cards), col.Count, col.More)
	}
	in.all = true
	if col := buildWorkBoard(in).Columns[boardColumn[colUpNext]]; len(col.Cards) != 9 || col.More != nil {
		t.Fatalf("Up next all: %d cards, %+v", len(col.Cards), col.More)
	}
}

// #191: the board answers from the cards kept, while every read of
// GitHub hangs: "Reading…" in the page's frame before any card is kept,
// then the cards, with no read on the way.
func TestWorkBoardFirstByteFromSavedCards(t *testing.T) {
	t.Parallel()
	srv, app, h, c := signedInMergeSite(t)
	h.mu.Lock()
	h.octo = "write"
	h.mu.Unlock()
	blockReads(t, app)
	c.Timeout = 30 * time.Second
	code, b := get(t, c, srv.URL+"/r/acme/app/tasks")
	if code != http.StatusOK || !strings.Contains(b, "<h1>Work</h1>") || !strings.Contains(b, "Reading…") || !strings.Contains(b, `hx-get="/r/acme/app/tasks/board"`) {
		t.Fatalf("no frame with Reading…: %d\n%s", code, b)
	}
	seedCards(app, liveData{Repo: "acme/app", Queue: []route.Queued{{Task: route.Task{Ref: "#5", Title: "Faster sign-in page"}}}})
	for _, path := range []string{"/r/acme/app/tasks", "/r/acme/app/tasks/board?show=needs"} {
		code, b := get(t, c, srv.URL+path)
		if code != http.StatusOK || strings.Contains(b, "Reading…") {
			t.Fatalf("%s: %d\n%s", path, code, b)
		}
		if path == "/r/acme/app/tasks" && !strings.Contains(b, "<strong>Faster sign-in page</strong>") {
			t.Fatalf("no card:\n%s", b)
		}
		if path != "/r/acme/app/tasks" && (strings.Contains(b, "Faster sign-in page") || !strings.Contains(b, `href="/r/acme/app/tasks?show=needs" aria-current="true"`)) {
			t.Fatalf("Needs you shows a card that doesn't need anyone:\n%s", b)
		}
	}
}

// What Today lists as stuck is red on the board and under Needs you: a
// quiet agent's task, a waiting one, an approved pull request that doesn't
// merge, and each one of a group (#527).
func TestWorkNeedsYouHoldsWhatTodayListsAsStuck(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 23, 15, 0, 0, 0, time.UTC)
	d := liveData{Repo: "acme/app",
		Queue: []route.Queued{{Task: route.Task{Ref: "#5", Title: "Next"}}, {Task: route.Task{Ref: "#6", Title: "Waits"}, WaitsFor: "PR #12"}},
		Working: []working{
			{Lease: lease.Lease{Agent: "builder-1", Task: "#3", Granted: now.Add(-3 * time.Hour), LastSeen: now.Add(-2 * time.Hour)}, Title: "Quiet"},
			{Lease: lease.Lease{Agent: "builder-2", Task: "#4", Granted: now.Add(-time.Minute), LastSeen: now}, Title: "Fine"}},
		Over: overview{Pulls: []overviewPull{
			{Number: 10, Title: "Approved", Phase: stats.PhaseReady},
			{Number: 11, Title: "Approved too", Phase: stats.PhaseReady},
			{Number: 3, Title: "Shares a number with a task", Phase: stats.PhaseReady}}},
		Stuck: []stuckLine{
			{Item: stuck.Item{Kind: stuck.MainRed, Ref: "main"}},
			{Item: stuck.Item{Ref: "#3"}}, {Item: stuck.Item{Ref: "#6"}},
			{Item: stuck.Item{Kind: stuck.ApprovedNotMerged, Ref: "PR #10", Refs: []string{"PR #10", "PR #11"}}}}}
	got := workCardsOf(buildWorkBoard(workIn{d: d, now: now, show: workShowNeeds}))
	want := []string{"Up next: Waits · #6 · After #12 merges · stop", "Working: Quiet · #3 · builder-1 · quiet for 2 h · stop",
		"Merging: Approved · #10 · next to merge · stop", "Merging: Approved too · #11 · next to merge · stop"}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("Needs you:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// A filter that leaves no card says so and leads on, in place of the empty
// columns (#527); All says nothing is on the way, unless GitHub couldn't be
// read, when the columns stay.
func TestWorkFilterWithNoCards(t *testing.T) {
	t.Parallel()
	app, _ := tokenServer(t)
	for show, want := range map[string]string{workShowNeeds: `href="/r/acme/app/today"`, workShowMine: `href="/r/acme/app/tasks"`, "": "Nothing is on the way."} {
		b := buildWorkBoard(workIn{d: liveData{Repo: "acme/app"}, login: "octo", now: app.Now(), show: show})
		rec := httptest.NewRecorder()
		app.render(rec, "work", "workboard", &b)
		body := rec.Body.String()
		if hasBoard := strings.Contains(body, `class="mp-board"`); hasBoard || !strings.Contains(body, `class="ui-empty"`) || !strings.Contains(body, want) {
			t.Errorf("show %q:\n%s", show, body)
		}
	}
	if b := buildWorkBoard(workIn{d: liveData{Repo: "acme/app", PullsUnread: true}, now: app.Now()}); b.Empty != nil || b.Err == "" {
		t.Errorf("not read, and it says nothing is on the way: %+v", b.Empty)
	}
}

// #723: with every read of GitHub held, Work names a claimed task by the
// title the router found and a pull request merged today by the title
// saved with its merge, as text, and opening Work makes no call to GitHub.
func TestWorkTitlesWithoutReadingGitHub(t *testing.T) {
	t.Parallel()
	srv, app, h, c := signedInMergeSite(t)
	h.mu.Lock()
	h.octo = "write"
	h.mu.Unlock()
	now := app.Now()
	app.Events.Add(events.Event{At: now.Add(-time.Minute), Repo: "acme/app", Kind: events.PRMerged, PR: 677, Title: "<b>Fix the login</b>"})
	seedCards(app, liveData{Repo: "acme/app", Working: []working{{Lease: lease.Lease{Agent: "person", Task: "#46", Granted: now.Add(-time.Minute), LastSeen: now}, Title: "Speed up the board"}}})
	// Every page checks GitHub's state behind it once (hostNotice): let
	// that check finish first, so what is counted is Work's own.
	get(t, c, srv.URL+"/r/acme/app/tasks")
	settleBackground(t, app)
	held := blockReads(t, app)
	c.Timeout = 30 * time.Second
	code, b := get(t, c, srv.URL+"/r/acme/app/tasks")
	if code != http.StatusOK {
		t.Fatalf("Work: %d\n%s", code, b)
	}
	if !strings.Contains(b, "<strong>Speed up the board</strong>") || strings.Contains(b, "<strong>#46</strong>") {
		t.Errorf("the claimed task isn't named by its title:\n%s", b)
	}
	if !strings.Contains(b, "&lt;b&gt;Fix the login&lt;/b&gt;") || strings.Contains(b, "<b>Fix the login</b>") || strings.Contains(b, "no title yet, #677") {
		t.Errorf("the merge isn't named by its saved title, as text:\n%s", b)
	}
	if n := held.Load(); n != 0 {
		t.Errorf("opening Work made %d calls to GitHub; want none", n)
	}
}

// #723: a claimed task the router has no title for takes the list's own,
// and one nobody has a title for says so, with its number.
func TestWorkWorkingTitleFromTheList(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	d := liveData{Repo: "acme/app", Working: []working{
		{Lease: lease.Lease{Agent: "person", Task: "mp-1", Granted: now, LastSeen: now}},
		{Lease: lease.Lease{Agent: "person", Task: "#46", Granted: now, LastSeen: now}},
	}}
	b := buildWorkBoard(workIn{d: d, own: []ownTaskRow{{Ref: "mp-1", Title: "Tidy the docs"}}, now: now})
	var got []string
	for _, k := range b.Columns[boardColumn[colWorking]].Cards {
		got = append(got, k.Title)
	}
	if strings.Join(got, ", ") != "Tidy the docs, A task with no title yet, #46" {
		t.Fatalf("Working cards %v; want the list's title, then words with its number", got)
	}
}

// Merged today is the viewer's own day (#850), and counts the same merges
// as main on Today: a merge with no event left in memory has its saved title,
// or its number.
func TestWorkMergedTodayIsTheViewersDay(t *testing.T) {
	t.Parallel()
	d := liveData{Repo: "acme/app", Merges: []mergeSeen{{PR: 15, At: lineNow.Add(-time.Hour)}, {PR: 9, At: lineNow.Add(-8 * time.Hour), Title: "Roles"}, {PR: 8, At: lineNow.Add(-14 * time.Hour)}}} // 11:00, 04:00 and 22:00 UTC
	merged := []events.Event{{Kind: events.PRMerged, PR: 15, At: lineNow.Add(-time.Hour), Title: "Add dark mode"}}
	for name, c := range map[string]struct {
		zone *time.Location
		want []string
	}{
		"none":       {nil, []string{"Add dark mode", "Roles"}},
		"behind UTC": {time.FixedZone("", -5*3600), []string{"Add dark mode"}},
		"ahead":      {time.FixedZone("", 9*3600), []string{"Add dark mode", "Roles", "A pull request with no title yet, #8"}},
	} {
		var got []string
		for _, card := range buildWorkBoard(workIn{d: d, merged: merged, now: lineNow, zone: c.zone}).Columns[boardColumn[colMerged]].Cards {
			got = append(got, card.Title)
		}
		if n := d.line(lineNow, c.zone).Main.Merged; !slices.Equal(got, c.want) || n != len(c.want) {
			t.Errorf("%s: %v, and Today counts %d; want %v", name, got, n, c.want)
		}
	}
}

// On the Work board a task set aside for its runs that stopped says so,
// not that agents gave it back (#1467); one given back still says that.
func TestWorkQueueNoteStoppedTask(t *testing.T) {
	t.Parallel()
	_, app, _ := stoppedSite(t)
	q, err := app.Router.Queue(context.Background(), "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(q.Tasks, func(x route.Queued) bool { return x.Ref == "#55" })
	if i < 0 {
		t.Fatalf("#55 not queued: %+v", q.Tasks)
	}
	note, state := workQueueNote(liveData{}, q.Tasks[i], 1)
	if note != "Its runs stopped 3 times in a row with nothing new pushed: hand it out again or close it" || state != ui.StateStop {
		t.Fatalf("stopped: %q %q", note, state)
	}
	if note, _ := workQueueNote(liveData{}, route.Queued{WaitsFor: route.GivenBackWaits}, 1); note != "Agents gave it back twice: hand it out again or close it" {
		t.Fatalf("given back: %q", note)
	}
}
