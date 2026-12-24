package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/apperrors"
	"github.com/mergepace/mergepace/internal/store"
)

// #569: errors are saved through the task webhook's store, which fails
// without the database, and the hourly prune empties their text after 30
// days and deletes them after 400, also when no error arrives any more.
func TestFlushPrunesOldAppErrors(t *testing.T) {
	url := freshDB(t)
	ctx := context.Background()
	if _, _, err := (taskHooksDB{func() *store.DB { return nil }}).SaveErrors(ctx, "acme/app", nil, time.Now()); !errors.Is(err, errNoDB) {
		t.Fatalf("without the database: %v", err)
	}
	p, _, _ := newPersister(t, url)
	clock := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	p.now = func() time.Time { return clock }
	p.load(ctx)
	p.conn.Store(p.db)
	hooks := taskHooksDB{p.conn.Load}
	for _, r := range []apperrors.Report{
		{Type: "Quiet", Text: "quiet text", Count: 1, At: clock.Add(-apperrors.TextFor - time.Hour)},
		{Type: "Gone", Text: "gone text", Count: 1, At: clock.Add(-apperrors.KeepFor - time.Hour)},
	} {
		if kept, _, err := hooks.SaveErrors(ctx, "acme/app", []apperrors.Report{r}, clock); err != nil || kept != 1 {
			t.Fatalf("save: %d, %v", kept, err)
		}
	}
	if first, err := hooks.FirstRequest(ctx, "c-1", "sha256=aa", clock, clock.Add(-time.Hour)); err != nil || !first {
		t.Fatalf("first request: %v %v", first, err)
	}
	p.flush(ctx)
	if !p.prunedAppErrors.Equal(clock) {
		t.Fatalf("pruned at %v", p.prunedAppErrors)
	}
	c, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(ctx)
	rows, _ := c.Query(ctx, `SELECT type || ':' || text FROM app_error_kinds ORDER BY type`)
	left, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(left) != 1 || left[0] != "Quiet:" {
		t.Fatalf("left after the prune: %v %v", left, err)
	}
}

// The task's page and the Report read errors through the same store, which
// fails without the database.
func TestAppErrorReadsNeedTheDatabase(t *testing.T) {
	t.Parallel()
	d := taskHooksDB{func() *store.DB { return nil }}
	if _, err := d.AppErrorKinds(context.Background(), "acme/app", 10); !errors.Is(err, errNoDB) {
		t.Fatalf("kinds: %v", err)
	}
	if _, err := d.AppErrorWatchesAll(context.Background(), "acme/app"); !errors.Is(err, errNoDB) {
		t.Fatalf("watches: %v", err)
	}
}
