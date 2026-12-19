package main

import (
	"context"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
)

// #90: once a merge's event is saved, each merged agent pull request counts
// in its organization's month: one marked a person's doesn't, one with no
// mark does (fail closed), a closed one doesn't, and saving the same merge
// again counts it once.
func TestPersisterCountsOrgMerges(t *testing.T) {
	t.Parallel()
	p, _, app := newPersister(t, freshDB(t))
	ctx := context.Background()
	at := time.Now().UTC().Truncate(time.Second)
	for _, e := range []events.Event{
		{At: at, Repo: "acme/app", Kind: events.PRMerged, PR: 1, Detail: "agent feat/1"},
		{At: at, Repo: "acme/app", Kind: events.PRMerged, PR: 2, Detail: "person fix/2"},
		{At: at, Repo: "Acme/web", Kind: events.PRMerged, PR: 3, Detail: "feat/3"}, // no mark: an agent's
		{At: at, Repo: "acme/app", Kind: events.PRClosed, PR: 4, Detail: "agent feat/4"},
		{At: at, Repo: "acme/app", Kind: events.PROpened, PR: 5, Detail: "agent feat/5"},
	} {
		app.Events.Add(e)
	}
	p.writeEventsLocked(ctx)
	n, err := p.db.OrgMonthMerges(ctx, "acme", at)
	if err != nil || n != 2 {
		t.Fatalf("acme this month: %d, %v; want 2", n, err)
	}
	p.countOrgMerges(ctx, []events.Event{{At: at, Repo: "acme/app", Kind: events.PRMerged, PR: 1, Detail: "agent feat/1"}})
	if n, err := p.db.OrgMonthMerges(ctx, "acme", at); err != nil || n != 2 {
		t.Fatalf("the same merge again: %d, %v; want 2", n, err)
	}
}

// #90: with the server's database the runner holds new work for the monthly
// merge cap; a store that isn't the database leaves it off. With no cap
// set (the default) nothing is held and nothing is read, so a database not
// connected yet changes nothing.
func TestDispatcherWiresOrgCap(t *testing.T) {
	t.Parallel()
	app, _, log := dispatchApp(t, true)
	if k := newDispatcher(app, &fakeDispatchDB{}, log); k.runner.OrgCap != nil {
		t.Fatal("the cap was wired for a store that isn't the database")
	}
	k := newDispatcher(app, launcherDB{&persister{}}, log)
	if k == nil || k.runner.OrgCap == nil {
		t.Fatal("with the database: the monthly merge cap isn't wired")
	}
	if s := k.runner.OrgCap(context.Background(), "acme/app", time.Now()); s.Capped() || s.Slowed {
		t.Fatalf("no cap set: %+v", s)
	}
}

// Merges into public repositories never count toward the monthly cap,
// saved again or not; a merge with no visibility counts (fail closed).
func TestCountOrgMergesSkipsPublic(t *testing.T) {
	t.Parallel()
	p, _, _ := newPersister(t, freshDB(t))
	ctx := context.Background()
	at := time.Now().UTC().Truncate(time.Second)
	es := []events.Event{
		{At: at, Repo: "acme/app", Kind: events.PRMerged, PR: 1, Detail: "agent feat/1", RepoPublic: true},
		{At: at, Repo: "acme/app", Kind: events.PRMerged, PR: 2, Detail: "agent feat/2"},
	}
	p.countOrgMerges(ctx, es)
	p.countOrgMerges(ctx, es[:1])
	if n, err := p.db.OrgMonthMerges(ctx, "acme", at); err != nil || n != 1 {
		t.Fatalf("one public and one private merge: %d, %v; want 1", n, err)
	}
}
