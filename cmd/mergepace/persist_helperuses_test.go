package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/helperuse"
	"github.com/mergepace/mergepace/internal/store"
)

// #274: the helper's suggestions and weekly runs are the database's, so
// another server copy (a second keeper on the same database) sees what one
// kept and can't apply it twice; before the database is up every call
// fails and no weekly use counts as due.
func TestHelperUsesWiredToTheDatabase(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)

	none := helperUses(func() *store.DB { return nil })
	if due, err := none.Due(ctx, "acme/app", helperuse.TokenReport, now); !errors.Is(err, errNoDB) || due {
		t.Fatalf("due before the database is up: %v %v, want errNoDB and not due", due, err)
	}
	if _, err := none.Keep(ctx, "acme/app", helperuse.TaskFiles, []helperuse.Change{{Kind: helperuse.KindFiles, Target: "#40", Files: []string{"a.go"}}}, now); !errors.Is(err, errNoDB) {
		t.Fatalf("keep before the database is up: %v", err)
	}
	if _, err := none.Waiting(ctx, "acme/app", helperuse.TaskFiles); !errors.Is(err, errNoDB) {
		t.Fatalf("list before the database is up: %v", err)
	}
	if _, err := none.Apply(ctx, "acme/app", 1, "octo", now); !errors.Is(err, errNoDB) {
		t.Fatalf("apply before the database is up: %v", err)
	}

	p, _, _ := newPersister(t, freshDB(t))
	one, other := helperUses(func() *store.DB { return p.db }), helperUses(func() *store.DB { return p.db })
	kept, err := one.Keep(ctx, "acme/app", helperuse.TokenReport, []helperuse.Change{{Kind: helperuse.KindRoleText, Role: "builder", Text: "Run the tests you touched first."}}, now)
	if err != nil || len(kept) != 1 {
		t.Fatalf("keep: %v %+v", err, kept)
	}
	if due, err := other.Due(ctx, "acme/app", helperuse.TokenReport, now.Add(time.Hour)); err != nil || due {
		t.Fatalf("another copy after the run: due=%v err=%v", due, err)
	}
	waiting, err := other.Waiting(ctx, "acme/app", helperuse.TokenReport)
	if err != nil || len(waiting) != 1 || waiting[0].Change.Text != "Run the tests you touched first." {
		t.Fatalf("another copy lists: %v %+v", err, waiting)
	}
	if _, err := one.Apply(ctx, "acme/app", kept[0].ID, "octo", now); err != nil {
		t.Fatal(err)
	}
	if _, err := other.Apply(ctx, "acme/app", kept[0].ID, "octo", now); !errors.Is(err, helperuse.ErrDecided) {
		t.Fatalf("applied by a second copy: %v, want ErrDecided", err)
	}
}
