package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/helperuse"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web"
)

// #159: the server keeps the token report's suggestions in the database:
// with none connected every call fails (nothing is kept, nothing counts as
// due), and once it is, a suggestion kept through the server's keeper is
// listed by another copy's.
func TestUseTokenReportKeepsOnTheDatabase(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)

	down := &web.Server{}
	useTokenReport(down, func() *store.DB { return nil })
	if down.HelperUses.Store == nil {
		t.Fatal("the server has no keeper for the helper's suggestions")
	}
	if _, err := down.HelperUses.Waiting(ctx, "acme/app", helperuse.TokenReport); !errors.Is(err, errNoDB) {
		t.Fatalf("before the database is up: %v", err)
	}

	p, _, _ := newPersister(t, freshDB(t))
	one, other := &web.Server{}, &web.Server{}
	useTokenReport(one, func() *store.DB { return p.db })
	useTokenReport(other, func() *store.DB { return p.db })
	if _, err := one.HelperUses.Keep(ctx, "acme/app", helperuse.TokenReport, []helperuse.Change{{Kind: helperuse.KindRoleText, Role: "builder", Text: "Keep runs short."}}, now); err != nil {
		t.Fatal(err)
	}
	list, err := other.HelperUses.Waiting(ctx, "acme/app", helperuse.TokenReport)
	if err != nil || len(list) != 1 || list[0].State != helperuse.StateWaiting {
		t.Fatalf("another copy lists %+v (%v)", list, err)
	}
	if due, err := other.HelperUses.Due(ctx, "acme/app", helperuse.TokenReport, now.Add(time.Hour)); err != nil || due {
		t.Fatalf("the run was saved, so it isn't due an hour later: %v %v", due, err)
	}
}
