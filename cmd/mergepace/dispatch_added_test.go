package main

import (
	"context"
	"sync"
	"testing"
)

// gatedListDB holds its first list read until release is closed; later reads
// answer at once.
type gatedListDB struct {
	*fakeDispatchDB
	once    sync.Once
	entered chan struct{}
	release chan struct{}
}

func (g *gatedListDB) LauncherRepos(ctx context.Context) ([]string, error) {
	first := false
	g.once.Do(func() { first = true })
	list, err := g.fakeDispatchDB.LauncherRepos(ctx)
	if first {
		close(g.entered)
		<-g.release
	}
	return list, err
}

// A repository Changed added while a read was under way stays in the list
// even when another read finishes first and an older read's answer, made
// before the launcher was saved, is applied last.
func TestChangedSurvivesOverlappingReads(t *testing.T) {
	t.Parallel()
	app, _, log := dispatchApp(t, true)
	db := &gatedListDB{
		fakeDispatchDB: &fakeDispatchDB{repos: []string{"acme/app"}},
		entered:        make(chan struct{}),
		release:        make(chan struct{}),
	}
	k := newDispatcher(app, db, log)
	ctx := context.Background()
	slow := make(chan struct{})
	go func() {
		k.load(ctx)
		close(slow)
	}()
	<-db.entered
	k.Repos(ctx) // a second read, answered and applied while the first waits
	k.Changed("new/repo")
	close(db.release)
	<-slow
	if !k.has("new/repo") {
		t.Fatal("a repository whose launcher was added was dropped by an older read")
	}
}
