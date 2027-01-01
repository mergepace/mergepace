package web

import (
	"context"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agents"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/stuck"
)

// #2911: a reviewer launcher that runs as no one, whose reviewer runs get
// no approval key for that reason only, says so on its row with "Use my
// account for the reviewer connections"; one that runs as someone and one
// that starts no reviewers don't; after the press, the line goes.
func TestAgentsLauncherRowNoApprovalKey(t *testing.T) {
	t.Parallel()
	site, _, _, browser, _ := runsAsSite(t)
	const action = `action="/r/acme/app/setup/reviewers-run-as-me"`
	body := getPanel(t, browser, site.URL, "connections")
	page := html.UnescapeString(body)
	if n := strings.Count(page, noKeyRunsAsText); n != 1 {
		t.Fatalf("the no-key line shows %d times, want once (l-1's row)\n%s", n, body)
	}
	if n := strings.Count(body, action); n != 1 {
		t.Fatalf("%d one-click fixes, want one on l-1's row", n)
	}
	// On l-1's row: after its name, before the next launcher's.
	_, row, _ := strings.Cut(page, `value="l-1"`)
	if i := strings.Index(row, `value="l-2"`); i >= 0 {
		row = row[:i]
	}
	_, before, _ := strings.Cut(page, "ID l-1")
	if !strings.Contains(row, "Use my account for the reviewer connections") || !strings.Contains(before, noKeyRunsAsText) {
		t.Errorf("the line or the button isn't on l-1's row")
	}

	if code, _ := postPage(t, browser, site.URL, "/r/acme/app/setup/reviewers-run-as-me", nil); code != http.StatusOK {
		t.Fatalf("the press: %d", code)
	}
	_, body = getTeam(t, browser, site.URL+"/r/acme/app/agents")
	if strings.Contains(html.UnescapeString(body), noKeyRunsAsText) || strings.Contains(body, action) {
		t.Error("the line stays once the launcher runs as the admin")
	}
}

// #2911: an admin pauses and resumes one launcher from its row: the row
// then says it is paused and offers Resume; the resume clears its kept
// "same account" hold, so it starts again at once. A launcher held by a
// paused agent isn't resumed there; write access isn't enough, and a key
// can't use the page address.
func TestAgentsLauncherPauseResume(t *testing.T) {
	t.Parallel()
	site, app, _, browser, set := runsAsSite(t)
	var kicked []string
	app.Launch.Kick = func(repo string) { kicked = append(kicked, repo) }
	pause := func(path, id string) (int, string) {
		t.Helper()
		return postPage(t, browser, site.URL, path, url.Values{"launcher": {id}})
	}
	paused := func(id string) bool {
		t.Helper()
		l, _, err := app.findLauncher(context.Background(), "acme/app", id)
		if err != nil {
			t.Fatal(err)
		}
		return l.Paused
	}

	if code, _ := pause("/r/acme/app/agents/launcher-pause", "l-9"); code != http.StatusNotFound {
		t.Fatalf("unknown launcher: %d", code)
	}
	if code, _ := pause("/r/acme/app/agents/launcher-pause", "l-3"); code != http.StatusSeeOther || !paused("l-3") {
		t.Fatalf("pause: %d, paused %v", code, paused("l-3"))
	}
	if !slices.ContainsFunc(app.Events.Recent("acme/app", 50), func(e events.Event) bool {
		return e.Kind == events.LauncherPaused && e.Launcher == "l-3" && e.Agent == "octo"
	}) {
		t.Error("the pause isn't recorded with who pressed")
	}
	_, body := getTeam(t, browser, site.URL+"/r/acme/app/agents?launcher=paused")
	page := html.UnescapeString(body)
	for _, w := range []string{launcherPausedNotice, launcherPausedText, `aria-label="Resume l-3"`, `action="/r/acme/app/agents/launcher-resume"`} {
		if !strings.Contains(page, w) {
			t.Errorf("page lacks %q", w)
		}
	}

	// A kept "same account" hold of the launcher goes with the resume.
	app.sameAccount.mu.Lock()
	app.sameAccount.init()
	app.sameAccount.reads.Put("acme/app", sameAccountRead{held: map[string]dispatch.CantApprove{"l-3": dispatch.CantApproveSameAccount}, at: time.Now()})
	app.sameAccount.mu.Unlock()
	if code, _ := pause("/r/acme/app/agents/launcher-resume", "l-3"); code != http.StatusSeeOther || paused("l-3") {
		t.Fatalf("resume: %d, paused %v", code, paused("l-3"))
	}
	// Background work may read the holds again after the resume and keep
	// that fresh answer: only the old hold of l-3 must be gone.
	app.sameAccount.mu.Lock()
	read, ok := app.sameAccount.reads.Get("acme/app")
	app.sameAccount.mu.Unlock()
	_, kept := read.held["l-3"]
	kept = ok && kept
	if kept || !slices.Contains(kicked, "acme/app") {
		t.Errorf("after the resume: hold kept %v, dispatcher kicked %v", kept, kicked)
	}

	// Held by a paused agent: Resume on the agent's row resumes it.
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) {
		st.PauseAgentWith("builder-1", "octo", time.Now(), "", "l-3")
	}); err != nil {
		t.Fatal(err)
	}
	if code, _ := pause("/r/acme/app/agents/launcher-pause", "l-3"); code != http.StatusSeeOther || !paused("l-3") {
		t.Fatalf("pause again: %d", code)
	}
	if code, body := pause("/r/acme/app/agents/launcher-resume", "l-3"); code != http.StatusConflict || !strings.Contains(body, "the agent builder-1 is paused") || !paused("l-3") {
		t.Fatalf("resume under a paused agent: %d %q, paused %v", code, body, paused("l-3"))
	}

	// Write access only: refused, nothing changes.
	set("write")
	if code, _ := pause("/r/acme/app/agents/launcher-pause", "l-1"); code != http.StatusForbidden || paused("l-1") {
		t.Fatalf("write access: %d, paused %v", code, paused("l-1"))
	}
	// A key on the page address.
	req, _ := http.NewRequest(http.MethodPost, site.URL+"/r/acme/app/agents/launcher-pause", strings.NewReader("launcher=l-1"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Authorization", "Bearer x")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if (resp.StatusCode != http.StatusForbidden && resp.StatusCode != http.StatusUnauthorized) || paused("l-1") {
		t.Fatalf("a key: %d, paused %v", resp.StatusCode, paused("l-1"))
	}
}

// A claim whose agent went quiet reads the same in Stuck now, Working now
// and on Agents: "quiet for 1 h 5 min", and Agents doesn't show it as plain
// Working.
func TestQuietClaimReadsTheSameEverywhere(t *testing.T) {
	t.Parallel()

	app, _, _ := launcherServer(t)
	const repo = "acme/app"
	ctx := context.Background()
	now := app.Now()
	if _, err := app.Router.Leases.Grant(repo, "octo/builder-a", "#9", []string{"a.go"}, 2*time.Hour, now.Add(-65*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := app.SeenAgents.Store.NoteAgent(ctx, repo, agents.Agent{Name: "octo/builder-a", Via: agents.ViaStart, FirstSeen: now.Add(-2 * time.Hour), LastSeen: now.Add(-65 * time.Minute)}); err != nil {
		t.Fatal(err)
	}
	const want = "quiet for 1 h 5 min"

	var stuckWhy string
	for _, it := range app.stuckNow(ctx, repo, route.Status{}, nil) {
		if it.Kind == stuck.ClaimQuiet {
			stuckWhy = it.Why
		}
	}
	if !strings.Contains(stuckWhy, want) || strings.Contains(stuckWhy, "(#") {
		t.Errorf("Stuck now says %q, want it to say %q", stuckWhy, want)
	}
	active := app.Router.Leases.Active(repo, now)
	if len(active) != 1 {
		t.Fatalf("%d claims, want 1", len(active))
	}
	if got := quietText(active[0].LastNews(), now); got != want {
		t.Errorf("Working now says %q, want %q", got, want)
	}
	rows, err := app.agentStatuses(repo, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Status != statusNoNews || !strings.Contains(rows[0].Detail, want) {
		t.Errorf("Agents shows %+v, want No news with %q", rows, want)
	}
}

// A connection isn't an agent: with only connections, a job's panel says that
// none has asked for work yet.
func TestJobPanelWithOnlyConnections(t *testing.T) {
	t.Parallel()
	j := newJobSite(t, builderAgent("l-1"))
	has(t, j.open("builders"), "None has asked for work yet.", "How they start", `id="launcher-l-1"`, "Add an agent")
}

// #4311: the steps for starting from GitHub events warn that a builder and
// a reviewer on one account stop the reviewer's approvals counting.
func TestGitHubEventsStepsWarnSameAccountReviewer(t *testing.T) {
	t.Parallel()
	site, _, _, browser, _ := runsAsSite(t)
	_, body := getTeam(t, browser, site.URL+"/r/acme/app/agents")
	if !strings.Contains(html.UnescapeString(body), "the reviewer's approvals stop counting once the builder takes a task. Give the reviewer its own access key") {
		t.Error("the GitHub events steps lack the same-account reviewer hint")
	}
}

// A computer counts as a connection on Agents, a paused connection is named,
// and an agent whose task has no news isn't counted as working (#1646).
func TestAgentsCountsComputersPausedAndNoNews(t *testing.T) {
	t.Parallel()

	app, _, db := launcherServer(t)
	const repo = "acme/app"
	now := app.Now()
	db.saved["w-1"] = launcher.Launcher{ID: "w-1", Repo: repo, Kind: launcher.KindWorker, Role: launcher.RoleReviewer}
	db.saved["l-1"] = launcher.Launcher{ID: "l-1", Repo: repo, Kind: "pasted", Role: launcher.RoleReviewer, Paused: true}
	if _, err := app.Router.Leases.Grant(repo, "octo/builder-a", "#9", []string{"a.go"}, 2*time.Hour, now.Add(-65*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := app.SeenAgents.Store.NoteAgent(t.Context(), repo, agents.Agent{Name: "octo/builder-a", Via: agents.ViaStart, FirstSeen: now.Add(-2 * time.Hour), LastSeen: now.Add(-65 * time.Minute)}); err != nil {
		t.Fatal(err)
	}
	f := agentsLook(app, httptest.NewRequest("GET", "/", nil), repo, "").AgentsPage.Facts
	if f.Connected != 2 || f.Paused != 1 || f.NoNews[launcher.RoleBuilder] != 1 || f.Working[launcher.RoleBuilder] != 0 {
		t.Errorf("facts %+v, want 2 connections, 1 paused, 1 builder with no news and none working", f)
	}
}

// #1800: two connections of one kind differ by themselves: the tier they
// serve, then a number; a name nobody shares stays as it was.
func TestConnTitlesTellSameKindApart(t *testing.T) {
	t.Parallel()
	kind := func(string) string { return "Claude Code" }
	mk := func(id, tier, url string) launcher.Launcher {
		return launcher.Launcher{ID: id, Kind: "webhook", Tier: tier, URL: url}
	}
	got := connTitles([]launcher.Launcher{
		mk("a", "strong", "https://x.example.com/h"),
		mk("b", "standard", "https://x.example.com/h"),
		mk("c", "standard", "https://x.example.com/h"),
		mk("d", "standard", "https://y.example.com/h"),
	}, kind)
	want := map[string]string{
		"a": "Claude Code at x.example.com, hard tasks",
		"b": "Claude Code at x.example.com, normal tasks",
		"c": "Claude Code at x.example.com, normal tasks 2",
		"d": "Claude Code at y.example.com",
	}
	for id, w := range want {
		if got[id] != w {
			t.Errorf("%s = %q, want %q", id, got[id], w)
		}
	}
}
