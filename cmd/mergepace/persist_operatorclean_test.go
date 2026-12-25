package main

import (
	"context"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/duework"
	"github.com/mergepace/mergepace/internal/store"
)

// The daily cleanup of old operator cases is a job on the due-work
// scheduler and runs on the daily timer, so a quiet server (no case opens,
// no line is saved) drops cases closed over their keep time; without a
// database it does nothing.
func TestOperatorCleanupJob(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	p, _, app := newPersister(t, freshDB(t))
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	p.now = func() time.Time { return now }

	if err := p.cleanOperatorCases(ctx); err != nil {
		t.Fatalf("without a database: %v", err)
	}

	due, err := duework.New(dueWorkDB{p.conn.Load}, duework.Options{Holder: "test"})
	if err != nil {
		t.Fatal(err)
	}
	app.Due = due
	p.registerDueJobs()
	if !registered(due, jobOperatorCleanup) {
		t.Fatalf("%q isn't on the due-work scheduler", jobOperatorCleanup)
	}

	p.conn.Store(p.db)
	old := now.Add(-store.KeepOperatorCases - time.Hour)
	oldID, _, err := p.db.SawServerError(ctx, "old", "old", "v1", old)
	if err != nil {
		t.Fatal(err)
	}
	keptID, _, _ := p.db.SawServerError(ctx, "kept", "kept", "v1", old)
	p.db.CloseOperatorCase(ctx, oldID, "op", "", old)
	p.db.CloseOperatorCase(ctx, keptID, "op", "", now.Add(-time.Hour))
	if err := p.cleanOperatorCases(ctx); err != nil {
		t.Fatal(err)
	}
	if _, found, _ := p.db.OperatorCaseOf(ctx, oldID); found {
		t.Error("the old closed case is still kept")
	}
	if _, found, _ := p.db.OperatorCaseOf(ctx, keptID); !found {
		t.Error("a recently closed case was dropped")
	}
}
