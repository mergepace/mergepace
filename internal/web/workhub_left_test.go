package web

import (
	"github.com/mergepace/mergepace/internal/web/agentspage"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/workerstate"
)

// #1798: a worker says with its wait the command that starts it again; the
// Agents page shows it under the computer while it waits, and for a while
// after it stopped.
func TestWaitingWorkersStartAgain(t *testing.T) {
	t.Parallel()

	app, srv, _ := workHubServer(t)
	wtok, _ := worker(t, app, "builder")
	app.WaitLength = time.Second
	start := "~/.local/bin/mergepace work --setup acme-app-builder-codex"
	got := waitFor(srv.URL+"/api/v1/work/wait?tiers=standard&agent_name=codex&machine=build-1&start="+url.QueryEscape(start), wtok)
	waiting(app, 1)
	lines := app.waitingWorkers("acme/app")
	if len(lines) != 1 || lines[0].Start != start || lines[0].Left {
		t.Fatalf("waiting: %+v", lines)
	}
	<-got
	// Its wait ended: remembered, with its start command.
	app.hub.mu.Lock()
	gone := app.hub.left.In("acme/app", app.Now(), func(string) bool { return false })
	app.hub.mu.Unlock()
	if len(gone) != 1 || gone[0].Start != start || gone[0].Role != "builder" || gone[0].Name != "Codex on build-1" {
		t.Fatalf("left: %+v", gone)
	}
}

// A worker that doesn't wait now is still listed for a day, with its start
// command, and nothing said of why it doesn't wait (it may be busy, or on
// another server copy); one that waits again isn't listed twice.
func TestWaitingWorkersListLeft(t *testing.T) {
	t.Parallel()

	app, _, _ := workHubServer(t)
	now := app.Now()
	h := &app.hub
	h.mu.Lock()
	h.init()
	h.left.Note(workerstate.Stopped{Key: "n1", Repos: []string{"acme/app"}, Role: "builder", Name: "Codex on build-1", Start: "/opt/mp/mergepace work", At: now.Add(-time.Hour)})
	h.left.Note(workerstate.Stopped{Key: "n2", Repos: []string{"acme/app"}, Role: "reviewer", Start: workerstate.DefaultStart, At: now.Add(-time.Hour)})
	h.perRepo = map[string]map[string]*waiter{"acme/app": {"n2": {key: agenttoken.Claims{Nonce: "n2", Role: "reviewer"}, start: workerstate.DefaultStart}}}
	h.waiting["n2"] = h.perRepo["acme/app"]["n2"]
	h.mu.Unlock()
	lines := app.waitingWorkers("acme/app")
	if len(lines) != 2 {
		t.Fatalf("lines: %+v", lines)
	}
	for _, l := range lines {
		switch l.Role {
		case "builder":
			if !l.Left || l.Start != "/opt/mp/mergepace work" || l.Name != "Codex on build-1" {
				t.Errorf("left: %+v", l)
			}
		case "reviewer":
			if l.Left || l.Start != workerstate.DefaultStart {
				t.Errorf("waiting: %+v", l)
			}
		}
	}
	if got := app.waitingWorkers("other/x"); len(got) != 0 {
		t.Errorf("another repository: %+v", got)
	}
	// The page says it in words.
	var b strings.Builder
	if err := app.pageTemplates("agents").ExecuteTemplate(&b, "yours", pageData{Repo: "acme/app", Workers: lines, AgentsPage: &agentsPageView{Of: agentspage.Connections}}); err != nil {
		t.Fatal(err)
	}
	has(t, b.String(), "If its window closed, start it again on its computer with <code>/opt/mp/mergepace work</code>.",
		"If its window closed, start it again on its computer with <code>~/.local/bin/mergepace work</code>.")
	lacks(t, b.String(), "stopped")
}
