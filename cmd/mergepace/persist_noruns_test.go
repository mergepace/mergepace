package main

import (
	"context"
	"testing"

	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/testdb"
)

// #169: the apps noted as making no check runs are kept in the database,
// so another server copy (another noRunAppsDB on the same database) reads
// them, by host; a clear reaches it too. Before the database is up every
// call fails, and the client waits for every empty suite.
func TestNoRunAppsDBAcrossCopies(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	none := noRunAppsDB{conn: func() *store.DB { return nil }, host: "github.com"}
	if _, err := none.NoRunApps(ctx, "o/r"); err == nil {
		t.Fatal("no error reading before the database is up")
	}
	if err := none.NoteNoRunApps(ctx, "o/r", []github.NoRunApp{{ID: 7}}); err == nil {
		t.Fatal("no error noting before the database is up")
	}
	if err := none.ClearNoRunApps(ctx, "o/r", []int64{7}); err == nil {
		t.Fatal("no error clearing before the database is up")
	}

	url := testdb.Fresh(t, store.SchemaKey(), func(ctx context.Context, url string) error {
		db, err := store.Open(ctx, url)
		if err == nil {
			db.Close()
		}
		return err
	})
	db, err := store.Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	conn := func() *store.DB { return db }
	first := noRunAppsDB{conn: conn, host: "github.com"}
	second := noRunAppsDB{conn: conn, host: "github.com"}
	other := noRunAppsDB{conn: conn, host: "ghe.example.com"}
	if err := first.NoteNoRunApps(ctx, "o/r", []github.NoRunApp{{ID: 7, Slug: "pages", Name: "Cloudflare Pages"}}); err != nil {
		t.Fatal(err)
	}
	got, err := second.NoRunApps(ctx, "O/R")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != (github.NoRunApp{ID: 7, Slug: "pages", Name: "Cloudflare Pages"}) {
		t.Fatalf("another copy read %+v, want Cloudflare Pages (7)", got)
	}
	if got, err := other.NoRunApps(ctx, "o/r"); err != nil || len(got) != 0 {
		t.Fatalf("another host read %+v, %v; want none", got, err)
	}
	if err := second.ClearNoRunApps(ctx, "o/r", []int64{7}); err != nil {
		t.Fatal(err)
	}
	if got, err := first.NoRunApps(ctx, "o/r"); err != nil || len(got) != 0 {
		t.Fatalf("after a clear: %+v, %v; want none", got, err)
	}
}
