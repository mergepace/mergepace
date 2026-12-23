package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/route"
)

// #249: a server with a database reads GitHub's issues and Mergepace's own
// task list, kept in the database. Until the database is connected the
// list can't be read or changed; then a task added is kept, listed and
// recorded in the event log.
func TestServerKeepsOwnTasks(t *testing.T) {
	p, leases, app := newPersister(t, freshDB(t))
	app.Router = &route.Router{Src: &github.Client{}, Leases: leases, Config: config.Default(), Now: time.Now}
	useDatabase(app, p)
	srcs := app.Router.TaskSources
	// GitHub's issues, then the own list, then the connected trackers
	// (Linear, GitLab: one per registered kind).
	if len(srcs) < 2 || srcs[0].Name() != "github" {
		t.Fatalf("sources = %+v", srcs)
	}
	b, ok := srcs[1].(*route.Builtin)
	if !ok || b.Events != app.Events || b.Invalidate == nil {
		t.Fatalf("own list = %#v", srcs[1])
	}
	ctx := context.Background()
	if _, err := b.Put(ctx, "acme/app", "octo", route.TaskInput{Ref: "ABC-1", Title: "Export"}); !errors.Is(err, errNoDB) {
		t.Fatalf("before the database is up: %v", err)
	}
	if _, err := b.Tasks(ctx, "acme/app"); !errors.Is(err, errNoDB) {
		t.Fatalf("read before the database is up: %v", err)
	}
	p.conn.Store(p.db)
	if res, err := b.Put(ctx, "acme/app", "octo", route.TaskInput{Ref: "ABC-1", Title: "Export", Paths: []string{"api/**"}}); err != nil || res.Did != route.TaskWasAdded {
		t.Fatalf("put: %+v %v", res, err)
	}
	if _, err := b.Put(ctx, "acme/app", "octo", route.TaskInput{Ref: "#4", Title: "x"}); err == nil {
		t.Fatal("a GitHub ref was added")
	}
	tasks, err := b.Tasks(ctx, "acme/app")
	if err != nil || len(tasks) != 1 || tasks[0].Ref != "ABC-1" || tasks[0].SourceName != "builtin" || tasks[0].Paths[0] != "api/**" {
		t.Fatalf("tasks: %+v %v", tasks, err)
	}
	if err := b.Done(ctx, "acme/app", "ABC-1"); err != nil {
		t.Fatal(err)
	}
	pending, _ := app.Events.Pending()
	var kinds []string
	for _, e := range pending {
		if e.Task == "ABC-1" {
			kinds = append(kinds, e.Kind)
		}
	}
	if len(kinds) != 2 || kinds[0] != events.TaskAdded || kinds[1] != events.TaskDone {
		t.Fatalf("events: %v", kinds)
	}
}
