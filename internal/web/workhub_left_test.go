package web

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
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

// fakeComputers keeps computers in memory (workerstate.Book): what was
// saved, and what ComputersLeft answers (or err).
type fakeComputers struct {
	mu    sync.Mutex
	saved []workerstate.Computer
	left  []workerstate.Computer
	err   error
}

func (f *fakeComputers) SaveComputer(_ context.Context, c workerstate.Computer) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.saved = append(f.saved, c)
	return f.err
}

func (f *fakeComputers) ComputersLeft(_ context.Context, repo string, _ time.Time) ([]workerstate.Computer, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.left, f.err
}

func (f *fakeComputers) savedNow() []workerstate.Computer {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]workerstate.Computer(nil), f.saved...)
}

func (f *fakeComputers) set(left []workerstate.Computer, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.left, f.err = left, err
}

// keptComputers is the shared waits of server copies that keep their
// computers too, as the database does.
type keptComputers struct {
	*fakeCopies
	*fakeComputers
}

// shareComputers makes app one of several server copies whose database
// keeps the computers (fakeComputers).
func shareComputers(t *testing.T, app *Server, db *stateLaunchers) *fakeComputers {
	t.Helper()
	book := &fakeComputers{}
	app.ShareWaits(keptComputers{&fakeCopies{servers: []*Server{app}, launchers: db}, book}, false)
	t.Cleanup(app.StopWaits)
	return book
}

// #1860: a wait that ends saves its computer for every server copy: its
// key's ID, repositories, role, computer, agent and start command, never
// the key; the same key's next wait within a minute saves nothing more,
// unless the save failed.
func TestWaitSavesComputer(t *testing.T) {
	t.Parallel()
	app, srv, db := workHubServer(t)
	book := shareComputers(t, app, db)
	wtok, c := worker(t, app, "builder")
	start := "/opt/mp/mergepace work"
	wait := func() {
		<-waitFor(srv.URL+"/api/v1/work/wait?tiers=standard&agent_name=codex&machine=build-1&start="+url.QueryEscape(start), wtok)
	}
	wait()
	wait()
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
	// A save that fails is tried again with the next wait.
	app.hub.mu.Lock()
	app.hub.left.Unsaved(c.Nonce)
	app.hub.mu.Unlock()
	book.set(nil, errors.New("database down"))
	wait()
	wait()
	if n := len(book.savedNow()); n != 3 {
		t.Fatalf("after a failed save: %d saves, want 3 (tried again)", n)
	}
}

// #1860: the Agents page's Connections list the computers the database
// keeps as left (from any server copy, or before a restart): once each,
// with the later of the saved and remembered times; not one that waits
// here now, nor one whose key ended; two with the same name stay two.
// When they can't be read, it lists what this copy knows, as before.
func TestComputersOfListsSavedLeft(t *testing.T) {
	t.Parallel()
	app, _, db := workHubServer(t)
	book := shareComputers(t, app, db)
	now := app.Now()
	for _, n := range []string{"n1", "n2", "n3", "n4", "ended"} {
		app.Issued.Add(agenttoken.Claims{Nonce: n, By: "octo", Kind: agenttoken.KindWorker, Role: "builder", Repos: []string{"acme/app"}, Issued: now.Add(-time.Hour).Unix(), Expires: now.Add(time.Hour).Unix()}, now)
	}
	if _, err := app.Issued.Cancel("ended", "octo", now); err != nil {
		t.Fatal(err)
	}
	book.set([]workerstate.Computer{
		{KeyID: "n1", Repo: "acme/app", Role: "builder", Machine: "build-1", Agent: "codex", Start: "/opt/mp/mergepace work", At: now.Add(-2 * time.Hour)},
		{KeyID: "n2", Repo: "acme/app", Role: "builder", Machine: "build-1", Agent: "codex", Start: "rm -rf / ; mergepace work", At: now.Add(-3 * time.Hour)},
		{KeyID: "n3", Repo: "acme/app", Role: "reviewer", Machine: "waits", At: now.Add(-time.Hour)},
		{KeyID: "n4", Repo: "acme/app", Role: "builder", Machine: "here", At: now.Add(-3 * time.Hour)},
		{KeyID: "ended", Repo: "acme/app", Role: "builder", Machine: "gone", At: now.Add(-time.Hour)},
	}, nil)
	h := &app.hub
	h.mu.Lock()
	// n4: this copy remembers a later time; n3 waits here now.
	h.left.Note(workerstate.Stopped{Key: "n4", Repos: []string{"acme/app"}, Role: "builder", Name: "Codex on here", Start: workerstate.DefaultStart, At: now.Add(-time.Minute)})
	h.perRepo = map[string]map[string]*waiter{"acme/app": {"n3": {key: agenttoken.Claims{Nonce: "n3", Role: "reviewer"}, start: workerstate.DefaultStart}}}
	h.waiting["n3"] = h.perRepo["acme/app"]["n3"]
	h.mu.Unlock()
	var got []string
	for _, l := range computersOf(context.Background(), app, "acme/app") {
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
	book.set(nil, errors.New("database down"))
	lines := computersOf(context.Background(), app, "acme/app")
	if len(lines) != 2 || lines[0].Name != "Codex on here" && lines[1].Name != "Codex on here" {
		t.Fatalf("unread: %+v", lines)
	}
}
