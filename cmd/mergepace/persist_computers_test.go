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
