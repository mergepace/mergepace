package web

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"
	"text/template"
	"time"

	"github.com/mergepace/mergepace/internal/agents"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
)

// Resuming an agent's launcher with the agent forgets the kept reviewer
// hold, as resuming the launcher itself does, so it shows at once (#2206).
func TestAgentLauncherResumeForgetsHold(t *testing.T) {
	t.Parallel()

	app, _, db := launcherServer(t)
	const repo = "acme/app"
	l := sealedLauncher(t, app, "l-1", repo)
	l.Paused = true
	db.saved["l-1"] = l
	app.sameAccount.mu.Lock()
	app.sameAccount.init()
	app.sameAccount.reads.Put(repo, sameAccountRead{held: map[string]dispatch.CantApprove{"l-1": dispatch.CantApproveSameAccount}, at: app.Now()})
	app.sameAccount.mu.Unlock()
	if err := app.resumeAgentLauncher(context.Background(), repo, "l-1", "octo"); err != nil {
		t.Fatal(err)
	}
	if db.saved["l-1"].Paused {
		t.Fatal("launcher still paused")
	}
	app.sameAccount.mu.Lock()
	_, kept := app.sameAccount.reads.Get(repo)
	app.sameAccount.mu.Unlock()
	if kept {
		t.Fatal("the reviewer hold was kept after the resume")
	}
}

// #2438: the "Other ways" section is labelled by an element the page
// has: "Other ways" when it lists them, else the planner line, so it never
// points at nothing.
func TestAgentsOtherWaysLabel(t *testing.T) {
	t.Parallel()

	srv, app, h, c := signedInMergeSite(t)
	h.mu.Lock()
	h.perm = "write"
	h.mu.Unlock()
	forgetPerms(app)
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.Planner = config.PlannerQuestions }); err != nil {
		t.Fatal(err)
	}
	_, b := get(t, c, srv.URL+"/r/acme/app/team")
	m := regexp.MustCompile(`<section class="card" aria-labelledby="([^"]+)">\s*<p id="planner-agent">`).FindStringSubmatch(b)
	if m == nil || !strings.Contains(b, `id="`+m[1]+`"`) {
		t.Fatalf("the section's label points at nothing (%v):\n%s", m, b)
	}

	// Its opening tag, alone: the planner line labels it when no other way
	// is listed.
	src, err := os.ReadFile("templates/agents.html")
	if err != nil {
		t.Fatal(err)
	}
	tag := regexp.MustCompile(`<section class="card" aria-labelledby="[^\n]*planner-agent[^\n]*">`).Find(src)
	if tag == nil {
		t.Fatal("no section labelled by the planner line")
	}
	tmpl := template.Must(template.New("tag").Parse(string(tag)))
	for other, want := range map[bool]string{true: `aria-labelledby="other"`, false: `aria-labelledby="planner-agent"`} {
		var d struct {
			Add struct {
				Other  []string
				Events *struct{}
			}
		}
		if other {
			d.Add.Other = []string{"Webhook"}
		}
		var out strings.Builder
		if err := tmpl.Execute(&out, d); err != nil || !strings.Contains(out.String(), want) {
			t.Errorf("other ways %v: %q %v, want %s", other, out.String(), err, want)
		}
	}
}

// #2622: the Agents page says how many runs did nothing in the last 7 days,
// the same count the Report gives, and links to the Report. Without ready
// stats it says nothing.
func TestAgentsPageShowsRunsThatDidNothing(t *testing.T) {
	t.Parallel()

	f := twoReposTwoDays()
	f.runs = []store.StatsRun{
		{Repo: "acme/app", Started: statsNow.Add(-3 * time.Hour), Ended: statsNow.Add(-2 * time.Hour)},
		{Repo: "acme/app", Started: statsNow.Add(-5 * time.Hour), Ended: statsNow.Add(-4 * time.Hour)},
		{Repo: "acme/app", Started: statsNow.Add(-6 * time.Hour), Ended: statsNow.Add(-5 * time.Hour), DidSomething: true},
	}
	// The runs table says 2 runs did nothing; the agents' rows (as the Report
	// and the Agents table count) say 3: the count shown follows the rows.
	f.days = append(f.days, store.StatsDay{Repo: "acme/app", Day: day(12), Agent: "builder-b", Runs: 4, RunsIdle: 1, RunsSilent: 2})
	app := statsPage(t, f)
	app.App = ghapp.New(1, testAppKey(t), "http://127.0.0.1:1")
	r := httptest.NewRequest(http.MethodGet, "/r/acme/app/team", nil)
	d := pageData{Repo: "acme/app"}
	app.agentsData(r, &d)
	want, err := app.readStatsAt(r, []string{"acme/app"}, 7, statsNow)
	if err != nil || want.State != statsReady {
		t.Fatalf("the Report's stats are not ready: %q, %v", want.State, err)
	}
	if !d.AgentsIdleShow || d.AgentsIdle != 3 || d.AgentsIdleDays != 7 {
		t.Fatalf("idle runs: show %v, count %d (want 3), days %d", d.AgentsIdleShow, d.AgentsIdle, d.AgentsIdleDays)
	}

	// Without a database there is nothing to say.
	app.Usage = nil
	d = pageData{Repo: "acme/app"}
	app.agentsData(r, &d)
	if d.AgentsIdleShow {
		t.Error("said how many runs did nothing without any stats")
	}
}

// #2764: with 18 agents the closed page shows the active ones plus "Older
// (N)"; a launcher is named by role and task size with its ID under details;
// "Add an agent" is one folded button once an agent has called in.
func TestAgentsPageFoldsOlderAgents(t *testing.T) {
	t.Parallel()

	app, u, db := launcherServer(t)
	const repo = "acme/app"
	now := time.Now()
	db.saved["l-a"] = launcher.Launcher{ID: "l-a", Repo: repo, Kind: "made", Role: launcher.RoleBuilder, Tier: "light"}
	app.Launch.Store = &agentLaunchersDB{fakeLaunchers: db, byAgt: map[string]string{}}
	site := strings.TrimSuffix(u, "/api/v1/launchers")

	// Nobody has called in yet: "Add an agent" is open.
	_, body := get(t, http.DefaultClient, site+"/r/acme/app/team")
	if !strings.Contains(body, `<div id="add-steps">`) {
		t.Errorf("Add an agent is folded before any agent called in:\n%s", body)
	}
	if !strings.Contains(body, "Builder · light") || !strings.Contains(body, "ID l-a") {
		t.Errorf("launcher not named by role and tier with its ID under details:\n%s", body)
	}

	for i := 0; i < 18; i++ {
		seen := now.Add(-time.Minute)
		if i >= 3 {
			seen = now.Add(-9 * 24 * time.Hour)
		}
		a := agents.Agent{Name: fmt.Sprintf("octo/agent-%02d", i), Via: agents.ViaStart, FirstSeen: now.Add(-30 * 24 * time.Hour), LastSeen: seen}
		if _, err := app.SeenAgents.Store.NoteAgent(context.Background(), repo, a); err != nil {
			t.Fatal(err)
		}
	}
	_, body = get(t, http.DefaultClient, site+"/r/acme/app/team?open=older-agents") // the fold fills when opened (#6055)
	before, after, ok := strings.Cut(body, `<details id="older-agents" open>`)
	if !ok || !strings.Contains(after, "Older agents (15)") {
		t.Fatalf("no Older agents (15):\n%s", body)
	}
	for i := 0; i < 18; i++ {
		name := fmt.Sprintf(`aria-label="Pause octo/agent-%02d"`, i)
		if got := strings.Contains(before, name); got != (i < 3) {
			t.Errorf("agent %d above the fold: %v", i, got)
		}
		if got := strings.Contains(after, name); got != (i >= 3) {
			t.Errorf("agent %d under Older: %v", i, got)
		}
	}
	if strings.Contains(body, `id="add-steps"`) || !strings.Contains(body, `<h2 id="add">Add an agent</h2>`) {
		t.Errorf("Add an agent's steps are open although agents have called in, or its section is missing")
	}
}

func TestAgentOlderRules(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)
	old := now.Add(-4 * 24 * time.Hour)
	for _, c := range []struct {
		name string
		a    agentStatus
		want bool
	}{
		{"quiet for 10 days", agentStatus{LastSeen: now.Add(-10 * 24 * time.Hour), Status: statusQuiet}, true},
		{"quiet for 4 days stays", agentStatus{LastSeen: old, Status: statusQuiet}, false},
		{"seen an hour ago", agentStatus{LastSeen: now.Add(-time.Hour)}, false},
		{"just under 7 days", agentStatus{LastSeen: now.Add(-167 * time.Hour)}, false},
		{"quiet for 169 hours", agentStatus{LastSeen: now.Add(-169 * time.Hour), Status: statusQuiet}, true},
		{"cancelled key goes at once", agentStatus{LastSeen: now.Add(-time.Hour), Status: statusKeyCancelled}, true},
		{"cancelled key, never seen, goes", agentStatus{Status: statusKeyCancelled}, true},
		{"cancelled key but working stays", agentStatus{Status: statusKeyCancelled, RunStart: "s-00000000aa"}, false},
		{"never seen", agentStatus{}, false},
		{"working stays", agentStatus{LastSeen: old, Status: statusWorking}, false},
		{"a run working stays", agentStatus{LastSeen: old, RunStart: "s-00000000aa"}, false},
		// Paused names with no activity for over 7 days go under Older too.
		{"paused for 8 days goes", agentStatus{LastSeen: now.Add(-8 * 24 * time.Hour), Status: statusPaused, Paused: true}, true},
		{"paused, seen an hour ago, stays", agentStatus{LastSeen: now.Add(-time.Hour), Status: statusPaused, Paused: true}, false},
		{"a launcher stays", agentStatus{LastSeen: old, IsLauncher: true}, false},
	} {
		if got := agentOlder(c.a, now); got != c.want {
			t.Errorf("%s: %v", c.name, got)
		}
	}
	if got := launcherLabel(agentStatus{IsLauncher: true, Role: "reviewer", Tier: "strong"}); got != "Reviewer · strong" {
		t.Errorf("label %q", got)
	}
	if got := launcherLabel(agentStatus{IsLauncher: true}); got != "" {
		t.Errorf("label without role %q", got)
	}
	if got := launcherLabel(agentStatus{Role: "builder"}); got != "" {
		t.Errorf("an agent has no label: %q", got)
	}
}
