package web

import (
	"context"
	"html"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agents"
	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/launcher"
)

// Issue #1879: the Agents page counts the same agents as the Overview: a
// reviewer or fixer run Mergepace started that still runs shows as
// Working, not Waiting, with what it does; two runs of one agent show on
// its row as "(and 1 more)".
func TestAgentsPageCountsStartedRuns(t *testing.T) {
	t.Parallel()

	app, _, db := launcherServer(t)
	const repo = "acme/app"
	ctx := context.Background()
	now := app.Now()
	for _, l := range []launcher.Launcher{
		{ID: "l-r", Repo: repo, Kind: "made", Role: launcher.RoleReviewer},
		{ID: "l-f", Repo: repo, Kind: "made", Role: launcher.RoleBuilder},
		{ID: "l-b", Repo: repo, Kind: "made", Role: launcher.RoleBuilder},
	} {
		db.saved[l.ID] = l
	}
	app.Launch.Store = &agentLaunchersDB{fakeLaunchers: db, byAgt: map[string]string{
		"octo/reviewer": "l-r", "octo/fixer": "l-f", "octo/builder": "l-b", "octo/idle": "l-f"}}
	mk := func(id, launcherID string, role launcher.Role, pr int) launcher.Start {
		return launcher.Start{ID: id, Repo: repo, LauncherID: launcherID, Role: role, Rule: "build", PR: pr,
			At: now.Add(-5 * time.Minute), Result: launcher.ResultSent, CalledIn: now.Add(-4 * time.Minute)}
	}
	db.starts = []launcher.Start{
		mk("s-aaaaaaaaaa", "l-r", launcher.RoleReviewer, 12),
		mk("s-bbbbbbbbbb", "l-r", launcher.RoleReviewer, 14),
		mk("s-cccccccccc", "l-f", launcher.RoleBuilder, 12), // a fixer
		mk("s-dddddddddd", "l-b", launcher.RoleBuilder, 0),  // holds a claim
	}
	if _, err := app.Router.Leases.Grant(repo, "octo/builder-s-dddddddddd", "#9", []string{"a.go"}, time.Hour, now.Add(-3*time.Minute)); err != nil {
		t.Fatal(err)
	}
	for _, a := range []struct {
		name string
		last time.Duration
	}{{"octo/reviewer", time.Minute}, {"octo/fixer", time.Minute}, {"octo/builder", time.Minute}, {"octo/idle", 30 * time.Minute}} {
		if _, err := app.SeenAgents.Store.NoteAgent(ctx, repo, agents.Agent{Name: a.name, Via: agents.ViaStart, FirstSeen: now.Add(-time.Hour), LastSeen: now.Add(-a.last)}); err != nil {
			t.Fatal(err)
		}
	}

	st, err := app.Router.Status(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	if st = app.withRunning(ctx, repo, st); st.Agents != 4 {
		t.Fatalf("overview counts %d agents (%+v), want 4", st.Agents, st.Running)
	}
	rows, err := app.agentStatuses(repo, now)
	if err != nil {
		t.Fatal(err)
	}
	working, got := 0, map[string]agentStatus{}
	for _, r := range rows {
		got[r.Name] = r
		if r.Status == statusWorking {
			working++
			if strings.Contains(r.Detail, "(and 1 more)") {
				working++
			}
		}
	}
	if working != st.Agents {
		t.Errorf("Agents page counts %d working, Overview %d: %+v", working, st.Agents, rows)
	}
	if r := got["octo/reviewer"]; r.Status != statusWorking || !strings.Contains(r.Detail, "reviewing #12, 5 min in (and 1 more)") {
		t.Errorf("reviewer = %+v, want working on both reviews", r)
	}
	if r := got["octo/fixer"]; r.Status != statusWorking || !strings.Contains(r.Detail, "fixing #12") {
		t.Errorf("fixer = %+v, want working, fixing #12", r)
	}
	if r := got["octo/builder"]; r.Status != statusWorking || !strings.Contains(r.Detail, "working on #9") {
		t.Errorf("builder = %+v, want its claim", r)
	}
	if r := got["octo/idle"]; r.Status == statusWorking {
		t.Errorf("idle = %+v: its last call was before the fixer run called in, so it isn't that run", r)
	}
	// Each working run Mergepace started can be stopped (#1020): the run
	// its line names, by its claim or by its start.
	for name, want := range map[string]string{"octo/builder": "s-dddddddddd", "octo/fixer": "s-cccccccccc", "octo/idle": ""} {
		if r := got[name]; r.RunStart != want {
			t.Errorf("%s stops run %q, want %q", name, r.RunStart, want)
		}
	}
	if r := got["octo/reviewer"]; r.RunStart != "s-aaaaaaaaaa" && r.RunStart != "s-bbbbbbbbbb" {
		t.Errorf("reviewer stops run %q, want one of its reviews", r.RunStart)
	}
	// Its other review has its own stop (#61), and both are offered.
	if r := got["octo/reviewer"]; len(r.MoreStarts) != 1 || r.MoreStarts[0] == r.RunStart || (r.MoreStarts[0] != "s-aaaaaaaaaa" && r.MoreStarts[0] != "s-bbbbbbbbbb") {
		t.Errorf("reviewer's other runs = %v beside %q, want the other review", r.MoreStarts, r.RunStart)
	}
	if r := got["octo/builder"]; len(r.MoreStarts) != 0 {
		t.Errorf("builder = %+v: one run has no other to stop", r)
	}
	var out strings.Builder
	row := agentRow{Name: "octo/reviewer", Status: statusWorking, Class: "ok", StopStart: got["octo/reviewer"].RunStart, MoreStarts: got["octo/reviewer"].MoreStarts}
	if err := app.pageTemplates("agents").ExecuteTemplate(&out, "yours", pageData{Repo: repo, Tab: tabAgents, AgentsPage: &agentsPageView{Of: "builders"}, CanWrite: true, AgentRows: []agentRow{row}}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"s-aaaaaaaaaa", "s-bbbbbbbbbb"} {
		if !strings.Contains(out.String(), `name="start" value="`+id+`"`) {
			t.Errorf("no Stop this run for %s", id)
		}
	}
	if n := strings.Count(out.String(), `action="/r/acme/app/agents/stop-run"`); n != 2 {
		t.Errorf("%d stop forms, want one per run (2)", n)
	}
}

// Two runs of one launcher at once each show on the agent named with their
// own start ID, not both on the one seen last; an agent named for an earlier,
// finished run of that launcher takes neither (#1879).
func TestAgentsPageStartedRunsByStartID(t *testing.T) {
	t.Parallel()

	app, _, db := launcherServer(t)
	const repo = "acme/app"
	ctx := context.Background()
	now := app.Now()
	db.saved["l-r"] = launcher.Launcher{ID: "l-r", Repo: repo, Kind: "made", Role: launcher.RoleReviewer}
	a, b, old := "octo/reviewer-s-aaaaaaaaaa", "octo/reviewer-s-bbbbbbbbbb", "octo/reviewer-s-eeeeeeeeee"
	app.Launch.Store = &agentLaunchersDB{fakeLaunchers: db, byAgt: map[string]string{a: "l-r", b: "l-r", old: "l-r"}}
	mk := func(id string, pr int) launcher.Start {
		return launcher.Start{ID: id, Repo: repo, LauncherID: "l-r", Role: launcher.RoleReviewer, Rule: "build", PR: pr,
			At: now.Add(-5 * time.Minute), Result: launcher.ResultSent, CalledIn: now.Add(-4 * time.Minute)}
	}
	db.starts = []launcher.Start{mk("s-aaaaaaaaaa", 12), mk("s-bbbbbbbbbb", 14)}
	for _, s := range []struct {
		name string
		last time.Duration
	}{{a, 2 * time.Minute}, {b, time.Minute}, {old, 30 * time.Second}} {
		if _, err := app.SeenAgents.Store.NoteAgent(ctx, repo, agents.Agent{Name: s.name, Via: agents.ViaStart, FirstSeen: now.Add(-time.Hour), LastSeen: now.Add(-s.last)}); err != nil {
			t.Fatal(err)
		}
	}

	rows, err := app.agentStatuses(repo, now)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]agentStatus{}
	for _, r := range rows {
		got[r.Name] = r
	}
	for name, want := range map[string]string{a: "reviewing #12", b: "reviewing #14"} {
		r := got[name]
		if r.Status != statusWorking || !strings.Contains(r.Detail, want) || strings.Contains(r.Detail, "more)") {
			t.Errorf("%s = %+v, want working, %s only", name, r, want)
		}
	}
	if r := got[old]; r.Status == statusWorking {
		t.Errorf("%s = %+v: named for a finished run, so it isn't either running one", old, r)
	}
}

// #1966: two agents from one launcher, builder-strong and reviewer-a, under
// names without a start ID. The reviewer's run shows on reviewer-a, the
// agent whose saved start ID names it, even though builder-strong called
// last (the guess would pick it). A run no saved start names still falls
// back to the guess: the latest agent from its launcher, not reviewer-a,
// which is the other run.
func TestAgentsPageStartedRunsBySavedStart(t *testing.T) {
	t.Parallel()

	app, _, db := launcherServer(t)
	const repo = "acme/app"
	ctx := context.Background()
	now := app.Now()
	db.saved["l-s"] = launcher.Launcher{ID: "l-s", Repo: repo, Kind: "made", Role: launcher.RoleBuilder}
	const builder, reviewer, other = "octo/builder-strong", "octo/reviewer-a", "octo/fixer"
	mk := func(id string, role launcher.Role, pr int) launcher.Start {
		return launcher.Start{ID: id, Repo: repo, LauncherID: "l-s", Role: role, Rule: "build", PR: pr,
			At: now.Add(-5 * time.Minute), Result: launcher.ResultSent, CalledIn: now.Add(-4 * time.Minute)}
	}
	db.starts = []launcher.Start{mk("s-aaaaaaaaaa", launcher.RoleReviewer, 12), mk("s-bbbbbbbbbb", launcher.RoleBuilder, 14)}
	ldb := &agentLaunchersDB{fakeLaunchers: db, byAgt: map[string]string{builder: "l-s", other: "l-s"}}
	app.Launch.Store = ldb
	for _, s := range []struct {
		name string
		last time.Duration
	}{{reviewer, 3 * time.Minute}, {other, 2 * time.Minute}, {builder, time.Minute}} {
		if _, err := app.SeenAgents.Store.NoteAgent(ctx, repo, agents.Agent{Name: s.name, Via: agents.ViaStart, FirstSeen: now.Add(-time.Hour), LastSeen: now.Add(-s.last)}); err != nil {
			t.Fatal(err)
		}
	}
	// The reviewer's run called in under the name with its start ID: the
	// note saves its launcher and its start on reviewer-a's row.
	if ok, err := ldb.NoteAgentLauncher(ctx, repo, reviewer, "s-aaaaaaaaaa"); err != nil || !ok {
		t.Fatalf("note: %v %v", ok, err)
	}

	rows, err := app.agentStatuses(repo, now)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]agentStatus{}
	for _, r := range rows {
		got[r.Name] = r
	}
	if r := got[reviewer]; r.Status != statusWorking || !strings.Contains(r.Detail, "reviewing #12") || strings.Contains(r.Detail, "more)") {
		t.Errorf("%s = %+v, want working, reviewing #12 only", reviewer, r)
	}
	if r := got[reviewer]; r.RunStart != "s-aaaaaaaaaa" {
		t.Errorf("%s stops run %q, want its own", reviewer, r.RunStart)
	}
	// s-bbbbbbbbbb: no saved start names it, so the guess: the agent from
	// l-s seen latest (builder-strong), never reviewer-a.
	if r := got[builder]; r.Status != statusWorking || strings.Contains(r.Detail, "reviewing") || r.RunStart != "s-bbbbbbbbbb" {
		t.Errorf("%s = %+v, want working on s-bbbbbbbbbb by the guess", builder, r)
	}
	if r := got[other]; r.Status == statusWorking {
		t.Errorf("%s = %+v: neither run is it", other, r)
	}
}

// #1883: the Agents page says which launcher Mergepace stopped starting
// agents with, when and why, with what to do, and which started again
// lately; launcher rows have no Pause. One that started again a day ago or
// more, or never stopped, isn't shown.
func TestAgentsPageLauncherStopped(t *testing.T) {
	t.Parallel()

	app, u, db := launcherServer(t)
	const repo = "acme/app"
	now := time.Now().UTC()
	db.saved["l-b"] = launcher.Launcher{ID: "l-b", Repo: repo, Kind: "made", Role: launcher.RoleBuilder, Broken: launcher.BrokenReason}
	db.saved["l-c"] = launcher.Launcher{ID: "l-c", Repo: repo, Kind: "made", Role: launcher.RoleReviewer}
	db.saved["l-d"] = launcher.Launcher{ID: "l-d", Repo: repo, Kind: "made", Role: launcher.RoleReviewer}
	db.saved["l-e"] = launcher.Launcher{ID: "l-e", Repo: repo, Kind: "made", Role: launcher.RoleBuilder}
	broke := now.Add(-2 * time.Hour).Truncate(time.Minute)
	for _, e := range []events.Event{
		{Kind: events.LauncherBroken, Detail: "l-b (made builder, x.example): " + launcher.BrokenReason, At: broke},
		{Kind: events.LauncherBroken, Detail: "l-c (made reviewer, x.example): " + launcher.BrokenReason, At: broke},
		{Kind: events.LauncherFixed, Detail: "l-c (made reviewer, x.example): its Test start called Mergepace.", At: broke.Add(time.Hour)},
		{Kind: events.LauncherFixed, Detail: "l-d (made reviewer, x.example): its Test start called Mergepace.", At: now.Add(-25 * time.Hour)},
	} {
		e.Repo, e.Agent = repo, "mergepace"
		app.Events.Add(e)
	}
	rows, err := app.agentStatuses(repo, now)
	if err != nil {
		t.Fatal(err)
	}
	// l-d and l-e are healthy: they show that they weren't tested (#2584).
	if len(rows) != 4 || rows[0].Name != "l-b" || rows[0].Status != statusStopped || rows[1].Name != "l-c" || rows[1].Status != statusStartedAgain ||
		rows[2].Status != statusNotTested || rows[3].Status != statusNotTested {
		t.Fatalf("rows %+v, want l-b stopped, then l-c started again, then two not tested", rows)
	}
	// A launcher's row says so by its field (#2041), not by its status.
	if !rows[0].IsLauncher || !rows[1].IsLauncher {
		t.Errorf("launcher rows not marked as launchers: %+v", rows)
	}
	if want := "Mergepace stopped starting agents with it at " + pastClock(broke, now) + ". Its last 3 starts never called Mergepace · " + launcherFixText; rows[0].Detail != want {
		t.Errorf("stopped detail %q, want %q", rows[0].Detail, want)
	}
	// The row has a Test button now (#1979), and Mergepace tests it on its
	// own too (#2448).
	if !strings.Contains(rows[0].Detail, "then press Test") || !strings.Contains(rows[0].Detail, "Mergepace also tests it on its own") {
		t.Errorf("stopped detail %q doesn't say to press Test", rows[0].Detail)
	}
	if !strings.Contains(rows[1].Detail, "Stopped at "+pastClock(broke, now)) || !strings.Contains(rows[1].Detail, "Started again at "+pastClock(broke.Add(time.Hour), now)) {
		t.Errorf("started again detail %q", rows[1].Detail)
	}

	site := strings.TrimSuffix(u, "/api/v1/launchers")
	_, body := getTeam(t, http.DefaultClient, site+"/r/acme/app/agents")
	for _, want := range []string{`<span class="ui-pill bad">Stopped starting</span>`, `<span class="ui-pill ok">Started again</span>`, "l-b", "Its last 3 starts never called Mergepace", "How agents start", `<div class="hint">Launcher`} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	// A launcher's row pauses the launcher itself (#2911), never an
	// agent by the launcher's name.
	for _, name := range []string{"l-b", "l-c"} {
		if !strings.Contains(body, `<input type="hidden" name="launcher" value="`+name+`">
        <button type="submit" aria-label="Pause `+name+`"`) || strings.Contains(body, `<input type="hidden" name="agent" value="`+name+`">`) {
			t.Errorf("launcher row %s doesn't pause its launcher", name)
		}
	}
	if !strings.Contains(body, `action="/r/acme/app/agents/launcher-pause"`) {
		t.Error("no launcher Pause form on the page")
	}
	// Test is on every launcher's row (#2584), named by the connection's
	// role and tier, never its ID (#3072), and a healthy one says it
	// wasn't tested.
	for name, conn := range map[string]string{"l-b": "Builder · standard", "l-c": "Reviewer · standard", "l-d": "Reviewer · standard", "l-e": "Builder · standard"} {
		if !strings.Contains(html.UnescapeString(body), `<input type="hidden" name="launcher" value="`+name+`">
      <button type="submit" aria-label="Test `+conn+`"`) {
			t.Errorf("no Test button named %q on %s's row", conn, name)
		}
		if strings.Contains(body, `aria-label="Test `+name+`"`) {
			t.Errorf("%s's Test button is named by its ID", name)
		}
	}
	if !strings.Contains(body, "Not tested yet") {
		t.Error("a launcher never tested doesn't say so")
	}
}

// "Add agents › CI" when Mergepace can't add the launcher itself: the last
// step says who adds it and how, with or without a docs address, so there
// is a next step either way.
func TestAgentsCIAddLauncherByHandStep(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, docs string
		want, lack []string
	}{
		{"no docs address", "",
			[]string{"ask whoever runs Mergepace to send", "<code>POST /api/v1/launchers</code>", "<code>acme/app</code>", "<code>code_host_event</code>", "<code>mergepace-launcher.yml</code>"},
			[]string{"launchers/start-event.md"}},
		{"docs address", "https://docs.example.com/mp",
			[]string{"ask whoever runs Mergepace", `href="https://docs.example.com/mp/launchers/start-event.md"`},
			[]string{"POST /api/v1/launchers"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv, app, h, c := signedInMergeSite(t)
			h.mu.Lock()
			h.perm = "admin"
			h.mu.Unlock()
			forgetPerms(app)
			app.Tokens, _ = agenttoken.NewSigner(testKey)
			app.PublicURL = "https://mp.example.com"
			app.RepoFiles = fakeRepoFiles{}
			app.DocsBase = tc.docs
			code, b := getTeam(t, c, srv.URL+"/r/acme/app/agents?where=ci&ci_agent=claude")
			if code != http.StatusOK {
				t.Fatalf("agents page: %d", code)
			}
			b = strings.ReplaceAll(b, "&#39;", "'")
			if !strings.Contains(b, "add the connection with the file's name") {
				t.Fatal("no step to add the launcher")
			}
			for _, w := range tc.want {
				if !strings.Contains(b, w) {
					t.Errorf("page lacks %q", w)
				}
			}
			for _, w := range tc.lack {
				if strings.Contains(b, w) {
					t.Errorf("page has %q", w)
				}
			}
		})
	}
}

// #1965 item 2: runs still starting have no row yet but count on the
// Overview, so the Agents page says how many above the list, in the
// singular for one (#1994).
func TestAgentsPageSaysStarting(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		waiting int
		says    string
	}{
		{2, "2 starting: they show up here after their first request."},
		{1, "1 starting: it shows up here after its first request."},
	} {
		t.Run(strconv.Itoa(tc.waiting), func(t *testing.T) {
			t.Parallel()

			const repo = "acme/app"
			app, u, db := launcherServer(t)
			db.saved["l-a"] = launcher.Launcher{ID: "l-a", Repo: repo, Kind: "fake", Role: launcher.RoleBuilder, RunsAs: "octo"}
			now := time.Now()
			db.starts = append(db.starts,
				launcher.Start{ID: "s-00000000aa", Repo: repo, LauncherID: "l-a", Role: launcher.RoleBuilder, At: now.Add(-time.Minute), Result: launcher.ResultSent},
				launcher.Start{ID: "s-00000000cc", Repo: repo, LauncherID: "l-a", Role: launcher.RoleBuilder, At: now.Add(-time.Minute), Result: launcher.ResultSent, CalledIn: now.Add(-30 * time.Second)})
			if tc.waiting == 2 {
				db.starts = append(db.starts, launcher.Start{ID: "s-00000000bb", Repo: repo, LauncherID: "l-a", Role: launcher.RoleReviewer, PR: 12, At: now.Add(-time.Minute), Result: launcher.ResultSent})
			}
			if _, n, _ := app.agentsView(context.Background(), repo, now); n != tc.waiting {
				t.Fatalf("starting %d, want %d (s-00000000cc called in)", n, tc.waiting)
			}
			site := strings.TrimSuffix(u, "/api/v1/launchers")
			_, body := getTeam(t, http.DefaultClient, site+"/r/acme/app/agents")
			if !strings.Contains(body, tc.says) {
				t.Fatalf("page doesn't say %q:\n%s", tc.says, body)
			}
			if strings.Contains(body, "No agent has asked for work yet") {
				t.Error("page says no agent while some are starting")
			}
		})
	}
}

// #2041 item 2: the launcher rows find their launcher by the event's own
// field, so a Detail that doesn't start with the launcher's ID still
// counts; an event recorded before the field was kept (none) still
// counts by its Detail, as before.
func TestAgentsLauncherRowsReadTheEventsLauncher(t *testing.T) {
	t.Parallel()

	app, _, db := launcherServer(t)
	const repo = "acme/app"
	now := time.Now().UTC()
	db.saved["l-new"] = launcher.Launcher{ID: "l-new", Repo: repo, Kind: "made", Role: launcher.RoleBuilder, Broken: launcher.BrokenReason}
	db.saved["l-old"] = launcher.Launcher{ID: "l-old", Repo: repo, Kind: "made", Role: launcher.RoleBuilder, Broken: launcher.BrokenReason}
	newAt, oldAt := now.Add(-2*time.Hour).Truncate(time.Minute), now.Add(-3*time.Hour).Truncate(time.Minute)
	for _, e := range []events.Event{
		{Kind: events.LauncherBroken, Launcher: "l-new", Detail: "something else: " + launcher.BrokenReason, At: newAt},
		{Kind: events.LauncherBroken, Detail: "l-old (made builder, x.example): " + launcher.BrokenReason, At: oldAt},
	} {
		e.Repo, e.Agent = repo, "mergepace"
		app.Events.Add(e)
	}
	rows, err := app.agentStatuses(repo, now)
	if err != nil {
		t.Fatal(err)
	}
	at := map[string]string{"l-new": pastClock(newAt, now), "l-old": pastClock(oldAt, now)}
	if len(rows) != 2 {
		t.Fatalf("rows %+v, want l-new and l-old", rows)
	}
	for _, r := range rows {
		if want := "stopped starting agents with it at " + at[r.Name] + "."; !strings.Contains(r.Detail, want) || !r.IsLauncher {
			t.Errorf("%s: %+v, want a launcher row saying %q", r.Name, r, want)
		}
	}
}

// #2447: a launcher stopped because its runs were refused shows the
// refusal and its fix, then only how to check it again: one next action,
// not the generic "fix what's wrong where it runs" too.
func TestAgentsPageLauncherStoppedByRefusals(t *testing.T) {
	t.Parallel()

	app, _, db := launcherServer(t)
	const repo = "acme/app"
	now := time.Now().UTC()
	why := launcher.RefusedReason(launcher.RefusedNoAccess)
	db.saved["l-b"] = launcher.Launcher{ID: "l-b", Repo: repo, Kind: "made", Role: launcher.RoleBuilder, Broken: why}
	broke := now.Add(-2 * time.Hour).Truncate(time.Minute)
	app.Events.Add(events.Event{Repo: repo, Agent: "mergepace", Kind: events.LauncherBroken, Detail: "l-b (made builder, x.example): " + why, At: broke})
	rows, err := app.agentStatuses(repo, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Status != statusStopped {
		t.Fatalf("rows %+v, want l-b stopped", rows)
	}
	want := "Mergepace stopped starting agents with it at " + pastClock(broke, now) + ". Its last 3 starts were refused: the account the run signs in as has no write access to the repository it was started for. " +
		"Fix: give that account write access, or sign the run in as one that has it · " + launcherRetestText
	if rows[0].Detail != want {
		t.Errorf("stopped detail %q, want %q", rows[0].Detail, want)
	}
	if strings.Contains(rows[0].Detail, "Fix what's wrong where it runs") {
		t.Errorf("two next actions: %q", rows[0].Detail)
	}
}
