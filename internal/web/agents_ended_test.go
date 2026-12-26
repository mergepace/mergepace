package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agents"
	"github.com/mergepace/mergepace/internal/launcher"
)

// endedAgents is the agents seen that read nothing once their context
// ended, and remember whether it had.
type endedAgents struct {
	agents.Memory
	mu    sync.Mutex
	ended []bool
}

func (c *endedAgents) AgentsSeen(ctx context.Context, repo string) ([]agents.Agent, error) {
	c.mu.Lock()
	c.ended = append(c.ended, ctx.Err() != nil)
	c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return c.Memory.AgentsSeen(ctx, repo)
}

// endedLaunchers is fakeLaunchers that reads nothing once its context ended.
type endedLaunchers struct {
	*fakeLaunchers
	mu    sync.Mutex
	ended []bool
}

func (c *endedLaunchers) RepoLaunchers(ctx context.Context, repo string) ([]launcher.Launcher, error) {
	c.mu.Lock()
	c.ended = append(c.ended, ctx.Err() != nil)
	c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return c.fakeLaunchers.RepoLaunchers(ctx, repo)
}

// #2041 item 3: the Agents page reads with its request's context, so a
// cancelled request stops reading at once instead of after agentsSeenWait.
func TestAgentsPageReadsStopWithTheRequest(t *testing.T) {
	t.Parallel()

	app, _, db := launcherServer(t)
	const repo = "acme/app"
	db.saved["l-b"] = launcher.Launcher{ID: "l-b", Repo: repo, Kind: "made", Role: launcher.RoleBuilder, Broken: launcher.BrokenReason}
	seen := &endedAgents{}
	if _, err := seen.Memory.NoteAgent(context.Background(), repo, agents.Agent{Name: "octo/builder", Via: agents.ViaKey, FirstSeen: time.Now(), LastSeen: time.Now()}); err != nil {
		t.Fatal(err)
	}
	ls := &endedLaunchers{fakeLaunchers: db}
	app.SeenAgents = &agents.Book{Store: seen}
	app.Launch.Store = ls

	// A request that is still open reads everything.
	r := httptest.NewRequest(http.MethodGet, "/r/acme/app/agents", nil)
	d := pageData{Repo: repo}
	app.agentsListData(r, &d, true)
	if d.AgentsErr != "" || len(d.AgentRows) != 2 {
		t.Fatalf("open request: rows %+v, error %q", d.AgentRows, d.AgentsErr)
	}

	ls.mu.Lock()
	openReads := len(ls.ended)
	ls.mu.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	d = pageData{Repo: repo}
	app.agentsListData(r.WithContext(ctx), &d, true)
	if d.AgentsErr == "" {
		t.Error("a cancelled request read the agents seen anyway")
	}
	for _, r := range d.AgentRows {
		if r.IsLauncher {
			t.Errorf("a cancelled request read the launchers anyway: %+v", r)
		}
	}
	seen.mu.Lock()
	defer seen.mu.Unlock()
	ls.mu.Lock()
	defer ls.mu.Unlock()
	if len(seen.ended) != 2 || seen.ended[0] || !seen.ended[1] {
		t.Errorf("agents seen read with ended contexts %v, want [false true]", seen.ended)
	}
	if openReads == 0 || len(ls.ended) <= openReads || slices.Contains(ls.ended[:openReads], true) || slices.Contains(ls.ended[openReads:], false) {
		t.Errorf("launchers read with ended contexts %v, want only the first %d open", ls.ended, openReads)
	}
}
