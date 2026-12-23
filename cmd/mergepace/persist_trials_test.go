package main

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/learn"
	"github.com/mergepace/mergepace/internal/store"
)

// #551: trials are the database's, so another server copy (a second store
// on the same database) sees the open trial, can't start a second one and
// can't change a result once it is decided; before the database is up
// every call fails and no trial counts as open.
func TestTrialsWiredToTheDatabase(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	tr := learn.Trial{Repo: "acme/app", ChangeKey: "setting:reviewers_at_once=3", Setting: "reviewers_at_once",
		Old: json.RawMessage(`2`), New: json.RawMessage(`3`), Seed: 42, Started: now, Ends: now.Add(14 * 24 * time.Hour)}

	none := learnTrials(func() *store.DB { return nil })
	if _, ok, err := none.Open(ctx, "acme/app"); !errors.Is(err, errNoDB) || ok {
		t.Fatalf("open before the database is up: %v %v, want errNoDB and none", ok, err)
	}
	if _, err := none.Start(ctx, tr); !errors.Is(err, errNoDB) {
		t.Fatalf("start before the database is up: %v", err)
	}
	if err := none.Finish(ctx, 1, store.TrialKept, learn.Why{}, now); !errors.Is(err, errNoDB) {
		t.Fatalf("finish before the database is up: %v", err)
	}
	if _, err := none.Results(ctx, "acme/app", 10); !errors.Is(err, errNoDB) {
		t.Fatalf("results before the database is up: %v", err)
	}
	if _, err := none.TriedSince(ctx, "acme/app", tr.ChangeKey, now); !errors.Is(err, errNoDB) {
		t.Fatalf("tried before the database is up: %v", err)
	}

	p, _, _ := newPersister(t, freshDB(t))
	one, other := learnTrials(func() *store.DB { return p.db }), learnTrials(func() *store.DB { return p.db })
	started, err := one.Start(ctx, tr)
	if err != nil || started.ID == 0 || started.State != store.TrialTrying {
		t.Fatalf("start: %v %+v", err, started)
	}
	if _, err := other.Start(ctx, tr); !errors.Is(err, store.ErrTrialOpen) {
		t.Fatalf("a second copy's start: %v, want ErrTrialOpen", err)
	}
	if got, ok, err := other.Open(ctx, "acme/app"); err != nil || !ok || got.ID != started.ID || got.Seed != 42 {
		t.Fatalf("another copy's open trial: %v %v %+v", err, ok, got)
	}
	end := now.Add(14 * 24 * time.Hour)
	if err := one.Finish(ctx, started.ID, store.TrialDropped, learn.Why{Code: "no_change"}, end); err != nil {
		t.Fatal(err)
	}
	if err := other.Finish(ctx, started.ID, store.TrialKept, learn.Why{Code: "better"}, end); err != nil {
		t.Fatal(err)
	}
	res, err := other.Results(ctx, "acme/app", 10)
	if err != nil || len(res) != 1 || res[0].State != store.TrialDropped {
		t.Fatalf("results: %v %+v, want the first result, dropped", err, res)
	}
	if tried, err := other.TriedSince(ctx, "acme/app", tr.ChangeKey, end.Add(-90*24*time.Hour)); err != nil || !tried {
		t.Fatalf("tried since: %v %v", tried, err)
	}
}
