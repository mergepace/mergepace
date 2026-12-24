package web

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/listcache"
)

// With the runs_as reads full of one organization's launchers, another
// organization's launcher read a moment ago is not read from GitHub again
// (#3508).
func TestRunsAsReadsEvictPerOrganization(t *testing.T) {
	t.Parallel()
	_, app := connectorApp(t, "write")
	gh, client := newAccountsHost(t)
	app.GitHub = client
	now := time.Now()
	app.Now = func() time.Time { return now }
	app.Launch.Store = &fakeLaunchers{saved: map[string]launcher.Launcher{}}
	app.per.runsAs.set(&runsAsMemo{reads: listcache.NewLRU[string, runsAsRead](3, 3, repoOwnerOfKey)})
	gh.set("octo", 2, false)
	ctx := context.Background()
	app.launcherAccount(ctx, launcher.Launcher{ID: "l-1", Repo: "acme/app", RunsAs: "octo"})
	for i := range 4 {
		app.launcherAccount(ctx, launcher.Launcher{ID: fmt.Sprintf("b-%d", i), Repo: "Big/One", RunsAs: "octo"})
	}
	before := gh.reads.Load()
	now = now.Add(time.Second)
	app.launcherAccount(ctx, launcher.Launcher{ID: "l-1", Repo: "acme/app", RunsAs: "octo"})
	if gh.reads.Load() != before {
		t.Fatal("another organization's launcher was read from GitHub again after the reads filled")
	}
}

// With the kept Setup answers full of one organization's repositories,
// another organization's answer read a moment ago is not read again, and a
// read that began before a forget is still not kept once the forget's
// generation was given up (#3508).
func TestSameAccountReadsEvictPerOrganization(t *testing.T) {
	t.Parallel()
	app, _, db := launcherServer(t)
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	app.Now = func() time.Time { return now }
	reads := 0
	app.Launch.Store = forgetLauncherStore{fakeLaunchers: db, forget: func() { reads++ }}
	m := &app.sameAccount
	m.mu.Lock()
	m.init()
	m.reads = listcache.NewLRU[string, sameAccountRead](3, 3, repoOwnerOfKey)
	m.gen = listcache.NewLRU[string, uint64](3, 3, repoOwnerOfKey)
	m.mu.Unlock()
	ctx := context.Background()
	app.heldReviewers(ctx, "acme/app")
	for i := range 4 {
		app.heldReviewers(ctx, fmt.Sprintf("big/r%d", i))
	}
	before := reads
	now = now.Add(time.Second)
	app.heldReviewers(ctx, "acme/app")
	if reads != before {
		t.Fatal("another organization's answer was read again after the answers filled")
	}

	// A generation given up moves the floor past every one given.
	app.forgetSameAccount("acme/one")
	m.mu.Lock()
	seen := m.genOf("acme/one")
	m.mu.Unlock()
	for i := range 4 {
		app.forgetSameAccount(fmt.Sprintf("acme/f%d", i))
	}
	m.mu.Lock()
	again := m.genOf("acme/one")
	m.mu.Unlock()
	if again == seen {
		t.Fatalf("a repository whose generation was given up is still at %d", seen)
	}
}
