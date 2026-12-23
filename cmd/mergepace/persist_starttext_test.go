package main

import (
	"context"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/web"
)

// #549: the wired server's launcher store saves which instructions a start
// got, the first version kept. Before the database is up the save is an
// error, which start_info logs and answers anyway.
func TestLauncherDBSavesStartText(t *testing.T) {
	p, _, app := newPersister(t, freshDB(t))
	useDatabase(app, p)
	st, ok := app.Launch.Store.(web.StartTextSaver)
	if !ok {
		t.Fatalf("Launch.Store = %T, which saves no start's instructions", app.Launch.Store)
	}
	ctx := context.Background()
	if err := st.SaveStartText(ctx, "acme/app", "s-00000000a1", "aaaaaaaaaaaa"); err == nil {
		t.Fatal("save before the database is up: no error")
	}
	p.conn.Store(p.db)
	start := launcher.Start{ID: "s-00000000a1", Repo: "acme/app", LauncherID: "l-1", Role: launcher.RoleBuilder, Rule: "new_work",
		At: time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC), Result: launcher.ResultSent}
	if err := p.db.AddStart(ctx, start); err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{"aaaaaaaaaaaa", "bbbbbbbbbbbb"} {
		if err := st.SaveStartText(ctx, "acme/app", "s-00000000a1", v); err != nil {
			t.Fatal(err)
		}
	}
	if got, ok, err := p.db.StartTextVersion(ctx, "acme/app", "s-00000000a1"); err != nil || !ok || got != "aaaaaaaaaaaa" {
		t.Fatalf("saved %q (%v), %v; want the first version", got, ok, err)
	}
}
