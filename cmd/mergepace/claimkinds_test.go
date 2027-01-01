package main

import (
	"context"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/stats"
)

// The server counts each kind's tasks sent back through launcherDB (#1737):
// nothing, and no error, before the database is connected; the store's
// answer once it is.
func TestBuilderKindResultsThroughLauncherDB(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	kinds := []stats.BuilderKind{{Name: "Database", Files: []string{"**/*.sql"}}}
	now := time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)
	if got, err := (launcherDB{&persister{}}).BuilderKindResults(ctx, "acme/app", kinds, now); got != nil || err != nil {
		t.Fatalf("before the database is up: %+v %v", got, err)
	}
	p, _, _ := newPersister(t, freshDB(t))
	p.conn.Store(p.db)
	got, err := (launcherDB{p}).BuilderKindResults(ctx, "acme/app", kinds, now)
	if err != nil || len(got) != 1 {
		t.Fatalf("with the database: %+v %v", got, err)
	}
}
