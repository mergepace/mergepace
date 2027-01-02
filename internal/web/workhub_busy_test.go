package web

import (
	"context"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/workerstate"
)

// #1901: a computer whose agent works stays on the Agents page, one line,
// with a link to its task, even with two runs; read from the saved starts.
func TestComputersOfKeepsBusyComputer(t *testing.T) {
	t.Parallel()
	app, _, db := workHubServer(t)
	book := shareComputers(t, app, db)
	now := app.Now()
	app.Issued.Add(agenttoken.Claims{Nonce: "n1", By: "octo", Kind: agenttoken.KindWorker, Role: "builder", Repos: []string{"acme/app"}, Issued: now.Add(-time.Hour).Unix(), Expires: now.Add(time.Hour).Unix()}, now)
	book.set([]workerstate.Computer{{KeyID: "n1", Repo: "acme/app", Role: "builder", Machine: "build-1", Agent: "codex", At: now.Add(-10 * time.Minute)}}, nil)
	add := func(id, task string) {
		if err := db.AddStart(context.Background(), launcher.Start{ID: id, Repo: "acme/app", LauncherID: "w-1", Role: launcher.RoleBuilder, Rule: "new_work",
			Task: task, At: now.Add(-5 * time.Minute), CalledIn: now.Add(-4 * time.Minute), Result: launcher.ResultSent, Offer: launcher.OfferSent, Holder: "n1"}); err != nil {
			t.Fatal(err)
		}
	}
	add("s-aaaaaaaaaa", "#55")
	lines := computersOf(context.Background(), app, "acme/app")
	if len(lines) != 1 || lines[0].Left || lines[0].Name != "Codex on build-1" || lines[0].Busy != "works on #55" || lines[0].Href != "/r/acme/app/pr/55" {
		t.Fatalf("one run: %+v", lines)
	}
	add("s-bbbbbbbbbb", "#56")
	lines = computersOf(context.Background(), app, "acme/app")
	if len(lines) != 1 || lines[0].Busy != "works on #55 and #56" || lines[0].Href != "" {
		t.Fatalf("two runs: %+v", lines)
	}
	if got := ComputerNames(app)(context.Background(), "acme/app")["n1"]; got != "Codex on build-1" {
		t.Fatalf("name: %q", got)
	}
}
