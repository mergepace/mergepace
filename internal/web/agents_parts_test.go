package web

import (
	"context"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agentplan"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/route"
)

// #3173: with no plan kept yet (as after a restart) and the router's read
// stalling, the page still shows, with a placeholder the part fills in.
func TestAgentsPageFirstPlanWhileReadsStall(t *testing.T) {
	t.Parallel()

	srv, app, _, c := signedInMergeSite(t)
	sh := stallRouter(t, app)
	// Read once, so the page's check that GitHub answers (hostNotice) is
	// answered by that read; then forget the plan and stall the next read.
	if code, _ := getTeam(t, c, srv.URL+"/r/acme/app/agents"); code != http.StatusOK {
		t.Fatalf("first load: %d", code)
	}
	app.WaitTeamReads() // the background read the visit started ends before the plan is forgotten
	*app.agentsPlanCache() = agentsPlans{}
	forgetTeamFacts(app) // the Team's saved facts too: none kept, as after a restart
	sh.on()
	app.Router.Invalidate("acme/app")
	code, page := getTeam(t, c, srv.URL+"/r/acme/app/agents")
	card := needsCard(t, page)
	if code != http.StatusOK || !strings.Contains(card, `hx-get="/r/acme/app/agents/needs" hx-trigger="load"`) || !strings.Contains(card, `class="skeleton"`) ||
		strings.Contains(card, "Couldn't work out") {
		t.Fatalf("no plan kept while GitHub stalls: %d\n%s", code, card)
	}
	sh.free()
	if _, part := getHX(t, c, srv.URL+"/r/acme/app/agents/needs"); strings.Contains(part, "skeleton") || strings.Contains(part, "hx-get") || strings.Contains(part, "Couldn't work out") || !strings.Contains(part, "Are there enough?") {
		t.Fatalf("needs part after the read: %s", part)
	}
}

// #3173: the plans kept are per repository and capped, the one used
// longest ago dropped first.
func TestAgentsPlansCapped(t *testing.T) {
	t.Parallel()

	var c agentsPlans
	at := time.Date(2026, 11, 21, 9, 0, 0, 0, time.UTC)
	plan := func(n int) agentplan.Plan { return agentplan.Plan{Builders: agentplan.Line{Need: n}} }
	for i := range maxAgentsPlans + 5 {
		c.put(fmt.Sprintf("acme/r%d", i), plan(i), at)
		if i == maxAgentsPlans-1 {
			c.last("acme/r0") // used again: kept
		}
	}
	if n := c.len(); n != maxAgentsPlans {
		t.Fatalf("%d kept, want %d", n, maxAgentsPlans)
	}
	if p, _, ok := c.last("ACME/R0"); !ok || p.Builders.Need != 0 {
		t.Errorf("acme/r0, used lately, dropped: %+v %v", p, ok)
	}
	for _, gone := range []string{"acme/r1", "acme/r5"} {
		if _, _, ok := c.last(gone); ok {
			t.Errorf("%s, used longest ago, kept", gone)
		}
	}
	newest := fmt.Sprintf("acme/r%d", maxAgentsPlans+4)
	if p, _, ok := c.last(newest); !ok || p.Builders.Need != maxAgentsPlans+4 {
		t.Errorf("the newest: %+v %v", p, ok)
	}
	c.put(newest, plan(7), at.Add(time.Minute))
	if p, when, _ := c.last(newest); p.Builders.Need != 7 || !when.Equal(at.Add(time.Minute)) || c.len() != maxAgentsPlans {
		t.Errorf("put again: %+v at %v, %d kept", p, when, c.len())
	}
	// Each Server keeps its own.
	a, b := &Server{}, &Server{}
	a.agentsPlanCache().put("acme/app", plan(1), at)
	if _, _, ok := b.agentsPlanCache().last("acme/app"); ok || a.agentsPlanCache() != a.agentsPlanCache() {
		t.Error("two servers share their plans")
	}
}

// #3173: while a launcher test runs, "Your agents" asks every 8 s for the
// list part alone, not the whole page; the part is that card only, with
// the page's access check.
func TestAgentsListPart(t *testing.T) {
	t.Parallel()

	app, u, db := launcherServer(t)
	db.saved["l-1"] = sealedLauncher(t, app, "l-1", "acme/app")
	site := strings.TrimSuffix(u, "/api/v1/launchers")
	c := http.DefaultClient
	const poll = `hx-get="/r/acme/app/agents/list?of=connections" hx-trigger="every 8s"`

	if code, _, row := postHX(t, c, site, "/r/acme/app/agents/test", url.Values{"launcher": {"l-1"}}); code != http.StatusOK || !strings.Contains(row, `hx-get="/r/acme/app/agents/list"`) || strings.Contains(row, `hx-get="/r/acme/app/agents"`) {
		t.Fatalf("Test's row: %d\n%s", code, row)
	}
	_, page := getTeam(t, c, site+"/r/acme/app/agents")
	if !strings.Contains(page, `id="yours-card" `+poll) || strings.Contains(page, `hx-select="#yours-card"`) {
		t.Fatalf("the page doesn't poll the list part:\n%s", page)
	}
	code, part := getHX(t, c, site+"/r/acme/app/agents/list")
	if code != http.StatusOK || !strings.HasPrefix(part, `<div id="yours-card"`) || !strings.Contains(part, poll) || !strings.Contains(part, statusTesting) ||
		strings.Contains(part, "Are there enough?") || strings.Contains(part, "Add an agent") || strings.Contains(part, "<html") {
		t.Fatalf("list part: %d\n%s", code, part)
	}
	// Once the test run called in and opened the code, the card asks no more.
	db.mu.Lock()
	for i := range db.starts {
		db.starts[i].CalledIn, db.starts[i].Ended = time.Now(), time.Now()
	}
	db.mu.Unlock()
	if _, part := getHX(t, c, site+"/r/acme/app/agents/list"); strings.Contains(part, poll) || strings.Contains(part, statusTesting) {
		t.Errorf("list part after the call-in:\n%s", part)
	}
	// Without script the part's address is the page.
	nc := *c
	nc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	if resp, err := nc.Get(site + "/r/acme/app/agents/list"); err != nil || resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/r/acme/app/agents" {
		t.Fatalf("list part without script: %v %v", resp, err)
	} else {
		resp.Body.Close()
	}
}

// #3173: the parts check access as the page does: someone signed in who
// can't open a repository gets none of them.
func TestAgentsPartsAccess(t *testing.T) {
	t.Parallel()

	srv, _, _, c := signedInMergeSite(t)
	for _, path := range []string{"/r/acme/app/agents/list", "/r/acme/app/agents/needs"} {
		if code, body := getHX(t, c, srv.URL+path); code != http.StatusOK || !strings.Contains(body, `-card"`) {
			t.Errorf("%s with access: %d", path, code)
		}
	}
	for _, path := range []string{"/r/other/app/agents", "/r/other/app/agents/list", "/r/other/app/agents/needs"} {
		if code, body := getHX(t, c, srv.URL+path); code != http.StatusNotFound || strings.Contains(body, "yours-card") || strings.Contains(body, "needs-card") {
			t.Errorf("%s without access: %d", path, code)
		}
	}
}

// #3213: an htmx row post whose row is gone answers HX-Redirect to the
// Agents page (never a 303 or a bare error), and the page says what
// happened from a fixed key; without script nothing changes.
func TestAgentsRowGoneHX(t *testing.T) {
	t.Parallel()
	site, _, _, browser, set := runsAsSite(t)
	const pause = "/r/acme/app/agents/launcher-pause"
	gone := url.Values{"launcher": {"l-removed"}}
	set("admin")

	// A refusal: the launcher isn't there any more.
	code, hd, body := postHX(t, browser, site.URL, pause, gone)
	if code != http.StatusOK || hd.Get("HX-Redirect") != "/r/acme/app/agents?rowfail=gone" {
		t.Fatalf("gone launcher: %d, HX-Redirect %q\n%s", code, hd.Get("HX-Redirect"), body)
	}
	_, page := get(t, browser, site.URL+hd.Get("HX-Redirect"))
	if !strings.Contains(page, html.EscapeString(rowFailText("gone"))) {
		t.Errorf("Agents page doesn't say the row is gone:\n%s", page)
	}
	// A success with the row gone: the launcher is removed after the pause.
	// (An agent nobody has seen has no row to answer with.)
	set("write")
	code, hd, body = postHX(t, browser, site.URL, "/r/acme/app/agents/pause", url.Values{"agent": {"octo/nobody"}})
	if code != http.StatusOK || hd.Get("HX-Redirect") != "/r/acme/app/agents" {
		t.Fatalf("pause with no row: %d, HX-Redirect %q\n%s", code, hd.Get("HX-Redirect"), body)
	}
	// Text in the address is never shown.
	_, page = getTeam(t, browser, site.URL+"/r/acme/app/agents?rowfail=<b>x</b>")
	if strings.Contains(page, "<b>x</b>") {
		t.Error("the page showed text from the address")
	}
	// Without script: still the plain error.
	set("admin")
	if code, _ := postPage(t, browser, site.URL, pause, gone); code != http.StatusNotFound {
		t.Fatalf("no script: %d, want 404 as before", code)
	}
}

func TestRowFailKey(t *testing.T) {
	t.Parallel()
	for code, want := range map[int]string{http.StatusForbidden: "denied", http.StatusNotFound: "gone", http.StatusServiceUnavailable: "later", http.StatusBadGateway: "later"} {
		if got := rowFailKey(code); got != want || rowFailText(got) == "" {
			t.Errorf("%d: key %q (text %q), want %q", code, got, rowFailText(got), want)
		}
	}
	if rowFailText("anything else") != "" {
		t.Error("an unknown key has text")
	}
}

// #2931: "Other ways" is one part of Add an agent.
func TestAgentsPageOtherWaysOnce(t *testing.T) {
	t.Parallel()

	_, u, _ := launcherServer(t)
	body := getPanel(t, http.DefaultClient, strings.TrimSuffix(u, "/api/v1/launchers"), "addagent")
	if n := strings.Count(body, "Other ways"); n != 1 {
		t.Errorf("\"Other ways\" appears %d times, want once ", n)
	}
}

// #1829: the page starts with "Now": who works (with no one working, who was
// last here and how the connections are) and the button to add an agent.
// The jobs that are off are folded, and an agent working now is Today's too.
func TestAgentsPageStartsWithNow(t *testing.T) {
	t.Parallel()

	j := newJobSite(t, builderAgent("l-a"))
	_, b := get(t, j.c, j.srv.URL+"/r/acme/app/agents")
	has(t, b, ">Now</h2>", "Nobody is working", "1 connection, on.", `hx-get="/r/acme/app/panel/addagent"`, `<details class="ui-fold" id="agents-off"><summary>5 more jobs you can turn on</summary>`)
	inOrder(t, b, ">Now</h2>", "Add an agent", ">Who does what</h2>", "5 more jobs you can turn on", `id="feature-planner"`)
	if strings.Index(b, `id="feature-builders"`) > strings.Index(b, `id="agents-off"`) {
		t.Error("a job that is on must not be folded away")
	}
}

// savedTodayServer is a server whose Today cards, saved by another copy, hold
// one agent working on #7.
func savedTodayServer(t *testing.T) (*Server, *httptest.Server) {
	t.Helper()
	st := &MemoryLiveCards{}
	now := time.Date(2026, 11, 27, 9, 0, 0, 0, time.UTC)
	data, err := encodeLive(liveData{
		Repo:      "acme/app",
		Status:    route.Status{Agents: 1},
		LastAgent: "octo/builder-1",
		LastAgo:   "2 minutes ago",
		Working: []working{{
			Lease: lease.Lease{Agent: "octo/builder-1", Task: "#7"},
			Title: "Fix the login", Since: "2 minutes ago", Left: "50 minutes left",
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	st.SaveLiveCards(context.Background(), "acme/app", data, now.Add(-time.Minute))
	var calls atomic.Int64
	return savedCardsServer(t, st, now, &calls)
}

// #1829: with Today's cards saved and an agent working, Agents' "Now" shows
// that agent and the same number Today counts.
func TestAgentsNowCountsTodaysSavedAgents(t *testing.T) {
	t.Parallel()

	_, srv := savedTodayServer(t)
	_, page := get(t, noFollow(), srv.URL+"/r/acme/app/agents")
	has(t, page, "1 agent working", "octo/builder-1", "#7")
	if strings.Contains(page, "Nobody is working") {
		t.Errorf("Now says nobody works while Today's saved cards count an agent:\n%s", page)
	}
}

// #1829: with Today's cards saved and the code host never answering, Now
// still shows at once, from the saved cards.
func TestAgentsNowFromSavedCardsWhileReadsStall(t *testing.T) {
	t.Parallel()

	app, srv := savedTodayServer(t)
	sh := stallRouter(t, app)
	sh.on()
	app.Router.Invalidate("acme/app")
	_, page := get(t, noFollow(), srv.URL+"/r/acme/app/agents")
	has(t, page, ">Now</h2>", "1 agent working")
	sh.free()
}
