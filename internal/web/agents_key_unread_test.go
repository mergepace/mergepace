package web

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agents"
	"github.com/mergepace/mergepace/internal/agenttoken"
)

// #1750: an agent whose access key can't be read just now says so on its
// row, instead of the row silently losing what the key tells; a key that
// doesn't exist adds nothing.
func TestAgentStatusesSayKeysUnread(t *testing.T) {
	t.Parallel()

	app, _, _ := launcherServer(t)
	const repo = "acme/app"
	now := time.Date(2026, 11, 10, 18, 0, 0, 0, time.UTC)
	if _, err := app.SeenAgents.Store.NoteAgent(context.Background(), repo, agents.Agent{Name: "octo/key", Via: agents.ViaKey, KeyID: "some-key", FirstSeen: now, LastSeen: now}); err != nil {
		t.Fatal(err)
	}
	if _, err := app.SeenAgents.Store.NoteAgent(context.Background(), repo, agents.Agent{Name: "octo/web", Via: agents.ViaConnector, FirstSeen: now, LastSeen: now}); err != nil {
		t.Fatal(err)
	}
	details := func(b agenttoken.Backend) map[string]bool {
		t.Helper()
		r := &agenttoken.Registry{}
		if err := r.UseBackend(context.Background(), b, now); err != nil {
			t.Fatal(err)
		}
		app.Issued = r
		got, err := app.agentStatuses(repo, now)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]bool{}
		for _, g := range got {
			if strings.Contains(g.Detail, keysUnreadText) {
				t.Errorf("row %s says the keys are unread: %q", g.Name, g.Detail)
			}
			out[g.Name] = g.KeyUnread
		}
		return out
	}
	got := details(&downKeys{sharedKeys{rows: map[string]agenttoken.Issued{}}})
	if !got["octo/key"] || got["octo/web"] {
		t.Fatalf("with the keys unreadable: %v", got)
	}
	got = details(&sharedKeys{rows: map[string]agenttoken.Issued{}})
	if got["octo/key"] {
		t.Fatalf("with the key not found: %v", got)
	}
}

// With access keys unreadable, the Agents page says so once, above the
// list, and no row repeats it (#2206).
func TestAgentsPageSaysKeysUnreadOnce(t *testing.T) {
	t.Parallel()

	app, _, _ := launcherServer(t)
	const repo = "acme/app"
	now := time.Now().UTC()
	for _, name := range []string{"octo/one", "octo/two"} {
		if _, err := app.SeenAgents.Store.NoteAgent(context.Background(), repo, agents.Agent{Name: name, Via: agents.ViaKey, KeyID: "key-" + name, FirstSeen: now, LastSeen: now}); err != nil {
			t.Fatal(err)
		}
	}
	page := func(b agenttoken.Backend) pageData {
		t.Helper()
		r := &agenttoken.Registry{}
		if err := r.UseBackend(context.Background(), b, now); err != nil {
			t.Fatal(err)
		}
		app.Issued = r
		d := pageData{Repo: repo}
		app.agentsListData(httptest.NewRequest(http.MethodGet, "/r/acme/app/agents", nil), &d, true)
		return d
	}
	d := page(&downKeys{sharedKeys{rows: map[string]agenttoken.Issued{}}})
	if d.AgentsErr != keysUnreadText || len(d.AgentRows) != 2 {
		t.Fatalf("keys unreadable: notice %q, rows %+v", d.AgentsErr, d.AgentRows)
	}
	for _, r := range d.AgentRows {
		if strings.Contains(r.Detail, keysUnreadText) {
			t.Errorf("row %s repeats the notice: %q", r.Name, r.Detail)
		}
	}
	if d := page(&sharedKeys{rows: map[string]agenttoken.Issued{}}); d.AgentsErr != "" {
		t.Fatalf("keys readable: notice %q", d.AgentsErr)
	}
}

// More keys than one read takes (agenttoken.MaxGetMany) that don't exist
// add nothing to their rows: they are read in chunks, not left unread
// (#1750). With the keys unreadable, every such row says so.
func TestAgentStatusesManyMissingKeys(t *testing.T) {
	t.Parallel()

	app, _, _ := launcherServer(t)
	const repo = "acme/app"
	now := time.Date(2026, 11, 10, 18, 0, 0, 0, time.UTC)
	n := agenttoken.MaxGetMany*2 + 1
	for i := range n {
		a := agents.Agent{Name: fmt.Sprintf("octo/key-%d", i), Via: agents.ViaKey, KeyID: fmt.Sprintf("gone-%d", i), FirstSeen: now, LastSeen: now}
		if _, err := app.SeenAgents.Store.NoteAgent(context.Background(), repo, a); err != nil {
			t.Fatal(err)
		}
	}
	unread := func(b agenttoken.Backend) (rows, says int) {
		t.Helper()
		r := &agenttoken.Registry{}
		if err := r.UseBackend(context.Background(), b, now); err != nil {
			t.Fatal(err)
		}
		app.Issued = r
		got, err := app.agentStatuses(repo, now)
		if err != nil {
			t.Fatal(err)
		}
		for _, g := range got {
			if strings.HasPrefix(g.Name, "octo/key-") {
				rows++
				if g.KeyUnread {
					says++
				}
			}
		}
		return rows, says
	}
	if rows, says := unread(&sharedKeys{rows: map[string]agenttoken.Issued{}}); rows != n || says != 0 {
		t.Fatalf("keys not found: %d of %d rows say keys unread, want 0 of %d", says, rows, n)
	}
	if rows, says := unread(&downKeys{sharedKeys{rows: map[string]agenttoken.Issued{}}}); rows != n || says != n {
		t.Fatalf("keys unreadable: %d of %d rows say keys unread, want %d", says, rows, n)
	}
}
