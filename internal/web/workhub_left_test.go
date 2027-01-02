package web

import (
	"context"
	"errors"
	"log/slog"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web/agentspage"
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
	has(t, b.String(), "Codex on build-1, last here <time datetime=\""+now.Add(-time.Hour).UTC().Format(time.RFC3339)+"\">",
		". Start it again on that computer with <code>/opt/mp/mergepace work</code>.",
		"If its window closed, start it again on its computer with <code>~/.local/bin/mergepace work</code>.")
	lacks(t, b.String(), "stopped", "Codex on build-1:")
}

// fakeComputers is a ComputerBook in memory: what was saved, and what
// ComputersLeft answers (or err).
type fakeComputers struct {
	mu    sync.Mutex
	saved []store.WorkerComputer
	left  []store.WorkerComputer
	err   error
}

func (f *fakeComputers) SaveComputer(_ context.Context, c store.WorkerComputer) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.saved = append(f.saved, c)
	return f.err
}

func (f *fakeComputers) ComputersLeft(_ context.Context, repo string, _ time.Time) ([]store.WorkerComputer, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.left, f.err
}

func (f *fakeComputers) savedNow() []store.WorkerComputer {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]store.WorkerComputer(nil), f.saved...)
}

// #1860: a wait that ends saves its computer for every server copy: its
// key's ID, repositories, role, computer, agent and start command, never
// the key; the same key's next wait within a minute saves nothing more.
func TestWaitSavesComputer(t *testing.T) {
	t.Parallel()
	app, srv, _ := workHubServer(t)
	book := &fakeComputers{}
	app.Computers = book // before any wait: only waits and pages read it
	wtok, c := worker(t, app, "builder")
	start := "/opt/mp/mergepace work"
	for range 2 {
		<-waitFor(srv.URL+"/api/v1/work/wait?tiers=standard&agent_name=codex&machine=build-1&start="+url.QueryEscape(start), wtok)
	}
	got := book.savedNow()
	if len(got) != 1 {
		t.Fatalf("saved %d times, want once: %+v", len(got), got)
	}
	g := got[0]
	if g.KeyID != c.Nonce || g.Role != "builder" || g.Machine != "build-1" || g.Agent != "codex" || g.Start != start ||
		strings.Join(g.Repos, ",") != "acme/app" || g.At.IsZero() {
		t.Fatalf("saved: %+v", g)
	}
	if strings.Contains(g.Start+g.Machine+g.Role+g.Agent, wtok) {
		t.Fatal("the key was saved")
	}
}

// A computer is saved at most once a minute for each key; a save that
// failed is tried again with the next wait.
func TestComputerSavesOnceAMinute(t *testing.T) {
	t.Parallel()
	book := &fakeComputers{}
	at := time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)
	s := &Server{Computers: book, Log: slog.New(slog.DiscardHandler), Now: func() time.Time { return at }}
	save := func(key string, d time.Duration) {
		s.saveComputer(context.Background(), store.WorkerComputer{KeyID: key, Repos: []string{"acme/app"}, At: at.Add(d)})
	}
	save("k1", 0)
	save("k1", 30*time.Second)
	save("k2", 30*time.Second) // another computer
	save("k1", time.Minute)
	if n := len(book.savedNow()); n != 3 {
		t.Fatalf("saves: %d, want 3", n)
	}
	book.mu.Lock()
	book.err = errors.New("database down")
	book.mu.Unlock()
	save("k3", 0)
	save("k3", time.Second)
	if n := len(book.savedNow()); n != 5 {
		t.Fatalf("after a failed save: %d saves, want 5 (tried again)", n)
	}
}

// #1860: the Agents page's Connections list the computers the database
// keeps as left (from any server copy, or before a restart): once each,
// with the later of the saved and remembered times; not one that waits
// here now, nor one whose key ended; two with the same name stay two.
// When they can't be read, it lists what this copy knows, as before.
func TestComputersOfListsSavedLeft(t *testing.T) {
	t.Parallel()
	book := &fakeComputers{}
	app, _, _ := workHubServer(t)
	app.Computers = book // before any wait or page: only those read it
	now := app.Now()
	for _, n := range []string{"n1", "n2", "n3", "n4", "ended"} {
		app.Issued.Add(agenttoken.Claims{Nonce: n, By: "octo", Kind: agenttoken.KindWorker, Role: "builder", Repos: []string{"acme/app"}, Issued: now.Add(-time.Hour).Unix(), Expires: now.Add(time.Hour).Unix()}, now)
	}
	if _, err := app.Issued.Cancel("ended", "octo", now); err != nil {
		t.Fatal(err)
	}
	book.left = []store.WorkerComputer{
		{KeyID: "n1", Repo: "acme/app", Role: "builder", Machine: "build-1", Agent: "codex", Start: "/opt/mp/mergepace work", At: now.Add(-2 * time.Hour)},
		{KeyID: "n2", Repo: "acme/app", Role: "builder", Machine: "build-1", Agent: "codex", Start: "rm -rf / ; mergepace work", At: now.Add(-3 * time.Hour)},
		{KeyID: "n3", Repo: "acme/app", Role: "reviewer", Machine: "waits", At: now.Add(-time.Hour)},
		{KeyID: "n4", Repo: "acme/app", Role: "builder", Machine: "here", At: now.Add(-3 * time.Hour)},
		{KeyID: "ended", Repo: "acme/app", Role: "builder", Machine: "gone", At: now.Add(-time.Hour)},
	}
	h := &app.hub
	h.mu.Lock()
	h.init()
	// n4: this copy remembers a later time; n3 waits here now.
	h.left.Note(workerstate.Stopped{Key: "n4", Repos: []string{"acme/app"}, Role: "builder", Name: "Codex on here", Start: workerstate.DefaultStart, At: now.Add(-time.Minute)})
	h.perRepo = map[string]map[string]*waiter{"acme/app": {"n3": {key: agenttoken.Claims{Nonce: "n3", Role: "reviewer"}, start: workerstate.DefaultStart}}}
	h.waiting["n3"] = h.perRepo["acme/app"]["n3"]
	h.mu.Unlock()
	var got []string
	for _, l := range app.computersOf(context.Background(), "acme/app") {
		away := "waits"
		if l.Left {
			away = now.Sub(l.At).String()
		}
		got = append(got, l.Name+"|"+l.By+"|"+l.Role+"|"+l.Start+"|"+away)
	}
	want := []string{
		"Codex on here|octo|builder|" + workerstate.DefaultStart + "|1m0s",
		"Codex on build-1|octo|builder|/opt/mp/mergepace work|2h0m0s",
		"Codex on build-1|octo|builder|" + workerstate.DefaultStart + "|3h0m0s",
		"|octo|reviewer|" + workerstate.DefaultStart + "|waits",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("lines:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	// Can't be read: this copy's own, as before.
	book.mu.Lock()
	book.err = errors.New("database down")
	book.mu.Unlock()
	lines := app.computersOf(context.Background(), "acme/app")
	if len(lines) != 2 || lines[0].Name != "Codex on here" && lines[1].Name != "Codex on here" {
		t.Fatalf("unread: %+v", lines)
	}
}
