package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web"
	"github.com/mergepace/mergepace/internal/workerstate"
)

// #1860: the shared waits keep the computers workers waited from in the
// database, so every server copy and a restart list the same ones, and
// removing the app from a repository deletes its computers.
func TestWiredServerKeepsComputers(t *testing.T) {
	p, _, app := newPersister(t, freshDB(t))
	useDatabase(app, p)
	var book workerstate.Book = copyWaits{p.conn.Load}
	ctx, now := context.Background(), time.Now().UTC().Truncate(time.Second)
	if err := book.SaveComputer(ctx, store.WorkerComputer{KeyID: "k1", Repos: []string{"acme/app"}, At: now}); !errors.Is(err, web.ErrNoDatabase) {
		t.Fatalf("before the database is up: %v", err)
	}
	p.conn.Store(p.db)
	if err := p.db.SaveTokens(ctx, []agenttoken.Issued{{Nonce: "k1", By: "octo", Kind: "worker", Role: "builder", Repos: []string{"acme/app", "acme/web"}, Issued: now.Add(-time.Hour), Expires: now.Add(time.Hour)}}, now); err != nil {
		t.Fatal(err)
	}
	if err := book.SaveComputer(ctx, store.WorkerComputer{KeyID: "k1", Repos: []string{"acme/app", "acme/web"}, Role: "builder", Machine: "build-1", At: now.Add(-time.Minute)}); err != nil {
		t.Fatal(err)
	}
	if got, err := book.ComputersLeft(ctx, "acme/app", now); err != nil || len(got) != 1 || got[0].Machine != "build-1" {
		t.Fatalf("kept: %+v %v", got, err)
	}
	st, ok := app.Launch.Store.(web.OrgRepoStore)
	if !ok {
		t.Fatalf("Launch.Store = %T, which drops no repositories", app.Launch.Store)
	}
	if err := st.DropRepos(ctx, []string{"acme/app"}); err != nil {
		t.Fatal(err)
	}
	if got, err := book.ComputersLeft(ctx, "acme/app", now); err != nil || len(got) != 0 {
		t.Fatalf("after the app was removed: %+v %v", got, err)
	}
	if got, err := book.ComputersLeft(ctx, "acme/web", now); err != nil || len(got) != 1 {
		t.Fatalf("another repository's: %+v %v", got, err)
	}
}

// #1860: the hourly prune deletes computers a day old even when no worker
// waits again, so a switched-off computer's row doesn't stay for good.
func TestFlushPrunesOldComputers(t *testing.T) {
	p, _, _ := newPersister(t, freshDB(t))
	clock := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	p.now = func() time.Time { return clock }
	ctx := context.Background()
	p.load(ctx)
	p.conn.Store(p.db)
	if err := p.db.SaveTokens(ctx, []agenttoken.Issued{{Nonce: "k1", By: "octo", Kind: "worker", Role: "builder", Repos: []string{"acme/app"}, Issued: clock.Add(-48 * time.Hour), Expires: clock.Add(time.Hour)}}, clock.Add(-48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := p.db.SaveComputer(ctx, store.WorkerComputer{KeyID: "k1", Repos: []string{"acme/app"}, Machine: "build-1", At: clock.Add(-store.ComputerKept - time.Hour)}); err != nil {
		t.Fatal(err)
	}
	p.flush(ctx)
	if !p.prunedComputers.Equal(clock) {
		t.Fatalf("pruned at %v", p.prunedComputers)
	}
	if n, err := p.db.DeleteOldComputers(ctx, clock); err != nil || n != 0 {
		t.Fatalf("after the prune, %d old rows were left (%v)", n, err)
	}
}
