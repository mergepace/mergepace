package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agents"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/web/agentspage"
)

func TestAgentPastRules(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	gone := now.Add(-25 * time.Hour)
	for _, c := range []struct {
		name string
		a    agentStatus
		want bool
	}{
		{"finished session", agentStatus{Connector: true, LastSeen: gone, Status: statusQuiet}, true},
		{"finished session over 7 days", agentStatus{Connector: true, LastSeen: now.Add(-9 * 24 * time.Hour)}, true},
		{"seen 23 hours ago stays", agentStatus{Connector: true, LastSeen: now.Add(-23 * time.Hour)}, false},
		{"never seen stays", agentStatus{Connector: true}, false},
		{"a connection started it", agentStatus{Connector: true, LastSeen: gone, Launcher: "l-a"}, false},
		{"an access key's agent", agentStatus{LastSeen: gone}, false},
		{"working", agentStatus{Connector: true, LastSeen: gone, Status: statusWorking}, false},
		{"holds a task", agentStatus{Connector: true, LastSeen: gone, Now: "#12, 20 min in", Runs: 1}, false},
		{"paused", agentStatus{Connector: true, LastSeen: gone, Paused: true, Status: statusPaused}, false},
		{"a run Mergepace started", agentStatus{Connector: true, LastSeen: gone, RunStart: "s-00000000aa"}, false},
		{"a launcher", agentStatus{Connector: true, LastSeen: gone, IsLauncher: true}, false},
	} {
		if got := agentPast(c.a, now); got != c.want {
			t.Errorf("%s: got %v", c.name, got)
		}
	}
}

// A finished session sits under "Past sessions" with Forget, a session that
// calls in again is back in the list, and a weekly reviewer still counts as
// an agent (Facts.Has, Facts.Seen) for 7 days.
func TestAgentsPageListsPastSessions(t *testing.T) {
	t.Parallel()

	app, u, _ := launcherServer(t)
	const repo = "acme/app"
	now := time.Now()
	site := strings.TrimSuffix(u, "/api/v1/launchers")
	note := func(name string, seen time.Time) {
		t.Helper()
		a := agents.Agent{Name: name, Via: agents.ViaConnector, FirstSeen: now.Add(-30 * 24 * time.Hour), LastSeen: seen}
		if _, err := app.SeenAgents.Store.NoteAgent(context.Background(), repo, a); err != nil {
			t.Fatal(err)
		}
	}
	note("octo/live", now.Add(-time.Minute))
	note("octo/finished", now.Add(-30*time.Hour))
	body := getPanel(t, http.DefaultClient, site, "builders")
	before, after, ok := strings.Cut(body, `id="past">Past sessions (1)</h3>`)
	if !ok {
		t.Fatalf("no Past sessions:\n%s", body)
	}
	if !strings.Contains(before, `aria-label="Pause octo/live"`) || strings.Contains(before, "octo/finished") {
		t.Errorf("above Past sessions:\n%s", before)
	}
	for _, want := range []string{"Sessions that worked here before. They aren&#39;t connected, and Mergepace can&#39;t start them.", `aria-label="Pause octo/finished"`, `Forget<span class="sr-only"> octo/finished`} {
		if !strings.Contains(after, want) && !strings.Contains(after, strings.ReplaceAll(want, "&#39;", "'")) {
			t.Errorf("under Past sessions, missing %q:\n%s", want, after)
		}
	}
	if strings.Contains(body, "Not seen for a while") {
		t.Errorf("a finished session is not 'Not seen for a while':\n%s", body)
	}

	note("octo/finished", now) // calls in again
	if body = getPanel(t, http.DefaultClient, site, "builders"); strings.Contains(body, "Past sessions") {
		t.Errorf("a session that called in is still past:\n%s", body)
	}
}

// A reviewer on a weekly schedule sits under Past sessions after a day, but
// still counts as an agent for 7 days (Facts.Has, Facts.Seen); after 8 days
// it counts no more.
func TestPastSessionStillCountsForItsJob(t *testing.T) {
	t.Parallel()

	app, _, _ := launcherServer(t)
	const repo = "acme/app"
	now := time.Now()
	if _, err := app.SeenAgents.Store.NoteAgent(context.Background(), repo, agents.Agent{Name: "octo/weekly", Via: agents.ViaConnector, FirstSeen: now.Add(-30 * 24 * time.Hour), LastSeen: now.Add(-5 * 24 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/r/acme/app/agents", nil)
	d := agentsLook(app, req, repo, agentspage.Builders)
	if len(d.ListPast()) != 1 {
		t.Fatalf("not listed as a past session: %+v", d.AgentRows)
	}
	if !d.AgentsPage.Facts.Seen || !d.AgentsPage.Facts.Has[launcher.RoleBuilder] {
		t.Errorf("a past session stopped counting before 7 days: %+v", d.AgentsPage.Facts)
	}
}

// A Forget that names nobody says where to pick one, by the headings the page
// shows (#1530).
func TestForgetNamesTheHeadings(t *testing.T) {
	t.Parallel()
	srv, app := connectorApp(t, "admin")
	c, _ := signIn(t, srv, "good")
	code, _, body := postHX(t, c, srv.URL, "/r/acme/app/agents/forget", url.Values{"agent": {""}})
	if code != http.StatusUnprocessableEntity || !strings.Contains(body, "Past sessions or Not seen for a while") || strings.Contains(body, "Older") {
		t.Fatalf("%d %q", code, body)
	}
	settleBackground(t, app)
}
