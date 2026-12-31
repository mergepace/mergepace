package web

import (
	"context"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agents"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/settings"
)

// #275: each status with its detail line, most urgent first; a run's name
// (start ID) counts under its stable name; a task given back without news
// shows on a quiet agent.
func TestAgentStatuses(t *testing.T) {
	t.Parallel()

	app, _, _ := launcherServer(t)
	const repo = "acme/app"
	now := time.Date(2026, 11, 10, 18, 0, 0, 0, time.UTC)
	if _, _, err := app.Settings.Update(repo, func(st *settings.Settings) {
		st.ClaimMinutes = 120
		st.PauseAgent("octo/paused", "octo", now)
	}); err != nil {
		t.Fatal(err)
	}
	store := app.SeenAgents.Store
	note := func(name, via, key string, seen time.Time) {
		t.Helper()
		if _, err := store.NoteAgent(context.Background(), repo, agents.Agent{Name: name, Via: via, KeyID: key, FirstSeen: seen, LastSeen: seen}); err != nil {
			t.Fatal(err)
		}
	}
	// A key, cancelled at 16:02.
	_, c, err := app.Tokens.Make(repo, "octo", now.Add(-24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if err := app.Issued.Add(c, now.Add(-24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := app.Issued.Cancel(c.Nonce, "octo", time.Date(2026, 11, 10, 16, 2, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	note("octo/ci", agents.ViaKey, c.Nonce, now.Add(-2*time.Hour))
	// The same key on an agent that now comes through the connector: not cancelled for it.
	note("octo/moved", agents.ViaConnector, c.Nonce, now.Add(-time.Minute))
	// Working: a run of octo/builder holds #12 since 17:40.
	note("octo/builder", agents.ViaStart, "", now.Add(-time.Minute))
	if _, err := app.Router.Leases.Grant(repo, "octo/builder-s-7f3c01a9b2", "#12", []string{"a.go"}, 2*time.Hour, now.Add(-20*time.Minute)); err != nil {
		t.Fatal(err)
	}
	// Waiting for work: a reviewer that approved #27 at 15:31 and never claimed.
	note("octo/reviewer", agents.ViaStart, "", now.Add(-10*time.Minute))
	app.Events.Add(events.Event{At: time.Date(2026, 11, 10, 15, 31, 0, 0, time.UTC), Repo: repo, Kind: events.Approved, Agent: "octo/reviewer-s-0000aaaa", PR: 27, Detail: "abc"})
	// Waiting for work: an agent that asked and holds nothing.
	note("octo/idle", agents.ViaKey, "", now.Add(-30*time.Minute))
	// Quiet since 15:10, with #15 given back at 17:10.
	note("laptop-1", agents.ViaKey, "", time.Date(2026, 11, 10, 15, 10, 0, 0, time.UTC))
	app.Events.Add(events.Event{At: time.Date(2026, 11, 10, 17, 10, 0, 0, time.UTC), Repo: repo, Kind: events.ClaimExpired, Agent: "laptop-1", Task: "#15", Detail: "quiet 120"})
	// Quiet, with an older give-back from before its last call: left out.
	note("octo/old", agents.ViaConnector, "", now.Add(-3*time.Hour))
	app.Events.Add(events.Event{At: now.Add(-5 * time.Hour), Repo: repo, Kind: events.ClaimExpired, Agent: "octo/old", Task: "#9"})
	// Paused.
	note("octo/paused", agents.ViaKey, "", now.Add(-5*time.Minute))

	got, err := app.agentStatuses(repo, now)
	if err != nil {
		t.Fatal(err)
	}
	want := []agentStatus{
		{Name: "octo/ci", Status: statusKeyCancelled, Detail: "Its access key was cancelled at 16:02 UTC · make a new one on Agents, under Access keys"},
		{Name: "laptop-1", Status: statusQuiet, Detail: "With an access key · quiet since 15:10 UTC · #15 was given back at 17:10 UTC (no news from laptop-1)"},
		{Name: "octo/old", Status: statusQuiet, Detail: "Through the connector · quiet since 15:00 UTC"},
		{Name: "octo/builder", Status: statusWorking, Detail: "Started by Mergepace · working on #12, 20 min in"},
		{Name: "octo/moved", Status: statusWaiting, Detail: "Through the connector · last asked at 17:59 UTC"},
		{Name: "octo/reviewer", Status: statusWaiting, Detail: "Started by Mergepace · approved #27 at 15:31 UTC · never takes tasks"},
		{Name: "octo/idle", Status: statusWaiting, Detail: "With an access key · last asked at 17:30 UTC"},
		{Name: "octo/paused", Status: statusPaused, Detail: "Paused · gets no new tasks"},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d agents, want %d: %+v", len(got), len(want), got)
	}
	for i, w := range want {
		if g := got[i]; g.Name != w.Name || g.Status != w.Status || g.Detail != w.Detail {
			t.Errorf("%d: got %s %q %q,\nwant %s %q %q", i, g.Name, g.Status, g.Detail, w.Name, w.Status, w.Detail)
		}
	}

	// #5856: a reviewer that only approved is a reviewer (Reviewers on the
	// Agents page), a builder that claimed is not.
	for _, g := range got {
		if g.Role == "" != (g.Name != "octo/reviewer") {
			t.Errorf("%s: role %q", g.Name, g.Role)
		}
	}

	// A reviewer that also claimed doesn't say "never takes tasks"; a
	// second claim is counted; a claim not heard from for 85 min is quiet,
	// and reads in hours (the same words as Stuck now).
	app.Events.Add(events.Event{At: now.Add(-time.Hour), Repo: repo, Kind: events.ClaimReleased, Agent: "octo/reviewer", Task: "#3"})
	app.Router.Leases.Grant(repo, "octo/builder-s-1111", "#13", []string{"b.go"}, 2*time.Hour, now.Add(-10*time.Minute))
	got, _ = app.agentStatuses(repo, now.Add(time.Hour+5*time.Minute))
	for _, g := range got {
		switch g.Name {
		case "octo/reviewer":
			if g.Role != "" {
				t.Errorf("reviewer that claimed has role %q", g.Role)
			}
			if g.Status != statusWaiting || g.Detail != "Started by Mergepace · approved #27 at 15:31 UTC" {
				t.Errorf("reviewer that claimed: %q %q", g.Status, g.Detail)
			}
		case "octo/builder":
			if g.Detail != "Started by Mergepace · holds #12, quiet for 1 h 25 min (and 1 more)" {
				t.Errorf("builder: %q", g.Detail)
			}
		}
	}
}

// With no list of agents there are no statuses; a list that can't be read
// says so.
func TestAgentStatusesUnread(t *testing.T) {
	t.Parallel()

	app, _, _ := launcherServer(t)
	app.SeenAgents = nil
	if got, err := app.agentStatuses("acme/app", time.Now()); got != nil || err != nil {
		t.Fatalf("no list: %+v %v", got, err)
	}
	app.SeenAgents = &agents.Book{Store: &brokenAgents{}}
	if _, err := app.agentStatuses("acme/app", time.Now()); err == nil {
		t.Fatal("an unreadable list gave no error")
	}
}

func TestMinutesIn(t *testing.T) {
	t.Parallel()

	for d, want := range map[time.Duration]string{-time.Second: "0 min", 20 * time.Minute: "20 min", time.Hour: "1 h", 125 * time.Minute: "2 h 5 min"} {
		if got := minutesIn(d); got != want {
			t.Errorf("%v: %q, want %q", d, got, want)
		}
	}
}
