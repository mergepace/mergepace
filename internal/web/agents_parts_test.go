package web

import (
	"fmt"
	"html"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agentplan"
	"github.com/mergepace/mergepace/internal/launcher"
)

// #3173: with no plan kept yet (as after a restart) and the router's read
// stalling, the page still shows, with a placeholder the part fills in.
func TestAgentsPageFirstPlanWhileReadsStall(t *testing.T) {
	t.Parallel()

	srv, app, _, c := signedInMergeSite(t)
	sh := stallRouter(t, app)
	// Read once, so the page's check that GitHub answers (hostNotice) is
	// answered by that read; then forget the plan and stall the next read.
	if code, _ := get(t, c, srv.URL+"/r/acme/app/team"); code != http.StatusOK {
		t.Fatalf("first load: %d", code)
	}
	app.WaitTeamReads() // the background read the visit started ends before the plan is forgotten
	*app.agentsPlanCache() = agentsPlans{}
	forgetTeamFacts(app) // the Team's saved facts too: none kept, as after a restart
	sh.on()
	app.Router.Invalidate("acme/app")
	code, page := get(t, c, srv.URL+"/r/acme/app/team")
	card := needsCard(t, page)
	if code != http.StatusOK || !strings.Contains(card, `hx-get="/r/acme/app/agents/needs" hx-trigger="load"`) || !strings.Contains(card, `class="skeleton"`) ||
		strings.Contains(card, "can't work this out") || !strings.Contains(page, "Agents by role") {
		t.Fatalf("no plan kept while GitHub stalls: %d\n%s", code, card)
	}
	sh.free()
	if _, part := getHX(t, c, srv.URL+"/r/acme/app/agents/needs"); strings.Contains(part, "skeleton") || strings.Contains(part, "hx-get") || strings.Contains(part, "can't work this out") || !strings.Contains(part, "Needs you") {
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
	const poll = `hx-get="/r/acme/app/agents/list" hx-trigger="every 8s"`

	if code, _, row := postHX(t, c, site, "/r/acme/app/agents/test", url.Values{"launcher": {"l-1"}}); code != http.StatusOK || !strings.Contains(row, `hx-get="/r/acme/app/agents/list"`) || strings.Contains(row, `hx-get="/r/acme/app/agents"`) {
		t.Fatalf("Test's row: %d\n%s", code, row)
	}
	_, page := get(t, c, site+"/r/acme/app/team")
	if !strings.Contains(page, `id="yours-card" `+poll) || strings.Contains(page, `hx-select="#yours-card"`) {
		t.Fatalf("the page doesn't poll the list part:\n%s", page)
	}
	code, part := getHX(t, c, site+"/r/acme/app/agents/list")
	if code != http.StatusOK || !strings.HasPrefix(part, `<div id="yours-card"`) || !strings.Contains(part, poll) || !strings.Contains(part, statusTesting) ||
		strings.Contains(part, "Needs you") || strings.Contains(part, "Add an agent") || strings.Contains(part, "<html") {
		t.Fatalf("list part: %d\n%s", code, part)
	}
	// Once the test run called in, the card asks no more.
	db.mu.Lock()
	for i := range db.starts {
		db.starts[i].CalledIn = time.Now()
	}
	db.mu.Unlock()
	if _, part := getHX(t, c, site+"/r/acme/app/agents/list"); strings.Contains(part, poll) || strings.Contains(part, statusTesting) {
		t.Errorf("list part after the call-in:\n%s", part)
	}
	// Without script the part's address is the page.
	nc := *c
	nc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	if resp, err := nc.Get(site + "/r/acme/app/agents/list"); err != nil || resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/r/acme/app/team" {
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
		if code, body := getHX(t, c, srv.URL+path); code != http.StatusOK || !strings.Contains(body, `<section class="card"`) {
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
	if code != http.StatusOK || hd.Get("HX-Redirect") != "/r/acme/app/team?rowfail=gone" {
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
	if code != http.StatusOK || hd.Get("HX-Redirect") != "/r/acme/app/team" {
		t.Fatalf("pause with no row: %d, HX-Redirect %q\n%s", code, hd.Get("HX-Redirect"), body)
	}
	// Text in the address is never shown.
	_, page = get(t, browser, site.URL+"/r/acme/app/team?rowfail=<b>x</b>")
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

// #2931: "Other ways" is one section on the page; the worker and CI steps
// inside Add an agent have a plain title of their own.
func TestAgentsPageOtherWaysOnce(t *testing.T) {
	t.Parallel()

	_, u, _ := launcherServer(t)
	site := strings.TrimSuffix(u, "/api/v1/launchers")
	_, body := get(t, http.DefaultClient, site+"/r/acme/app/team")
	if n := strings.Count(body, "Other ways"); n != 1 {
		t.Errorf("\"Other ways\" appears %d times, want once ", n)
	}
}

// #2997, App 9 (#194): "Add an agent" is a section of its own, right under
// your agents right now (mockup Team.dc.html), before the keys; the page has
// no "Show all (N)": only Older folds.
func TestAgentsPageAddAnAgentButtonIsFirst(t *testing.T) {
	t.Parallel()

	app, u, db := launcherServer(t)
	db.saved["l-a"] = launcher.Launcher{ID: "l-a", Repo: "acme/app", Kind: "made", Role: launcher.RoleBuilder, Tier: "light"}
	app.Launch.Store = &agentLaunchersDB{fakeLaunchers: db, byAgt: map[string]string{}}
	site := strings.TrimSuffix(u, "/api/v1/launchers")

	_, body := get(t, http.DefaultClient, site+"/r/acme/app/team")
	if strings.Count(body, `<h2 id="add">Add an agent</h2>`) != 1 {
		t.Fatalf("no Add an agent section:\n%s", body)
	}
	inOrder(t, body, `id="agents-now"`, `<h2 id="add">Add an agent</h2>`, `id="keys-card"`)
	if strings.Contains(body, "Show all (") {
		t.Errorf("the page offers Show all (N); only Older folds")
	}
}
