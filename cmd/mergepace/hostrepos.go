package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/codehost/gitlab"
	"github.com/mergepace/mergepace/internal/hostevents"
	"github.com/mergepace/mergepace/internal/hostsource"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web"
)

// readHostRepos has app read the repositories of connected groups from their
// own code hosts: the router, the files and who may open or change them. After
// shareHostSignIns, whose tokens it reads with, and before the server serves.
func readHostRepos(app *web.Server, conn func() *store.DB, log *slog.Logger) {
	m := &app.MoreSignIns
	if m.Hooks == nil || app.Router == nil {
		return
	}
	m.Repos = hostsource.New(func() hostsource.Store {
		if db := conn(); db != nil {
			return db
		}
		return nil
	}, m.Groups.GroupTokens)
	m.Repos.People = m.Groups.Tokens
	m.Repos.Now = app.Now
	for _, h := range m.Hosts.Hosts {
		a, err := gitlab.New(gitlab.Config{ID: h.ID, BaseURL: h.URL, Token: m.Repos.Token(h.ID)})
		if err != nil {
			log.Warn("hosts: this host's repositories can't be read", "host", h.ID, "err", err)
			continue
		}
		m.Repos.Hosts[h.ID] = a
	}
	app.Router.SourceOf = func(repo string) route.Source {
		if r := m.Repos.Of(repo); r != nil {
			return r
		}
		return nil // not a nil *Repo in the interface, which would be a reader
	}
	if main, ok := app.RepoFiles.(hostsource.MainFiles); ok {
		app.RepoFiles = hostsource.Files{Main: main, Sources: m.Repos}
	}
	steps := hostevents.Handler{Claims: app.Router.Leases, EndMerged: app.Router.EndMerged, Now: app.Now, Log: log,
		Fixed: func(ctx context.Context, repo string, refs []string, commit string, at time.Time) error {
			if h, ok := app.TaskHooks.(hostevents.Fixes); ok { // set after this
				return h.ErrorFixMerged(ctx, repo, refs, commit, at)
			}
			return nil
		},
		Closed: func(ctx context.Context, repo, body string) { web.HostClosed(ctx, app, repo, body) },
		Record: func(ctx context.Context, repo string, number int, step codehost.Step) {
			web.RecordHostStep(ctx, app, repo, number, step)
		}}
	m.Hooks.Arrived = func(ctx context.Context, repo string, about codehost.Event) error {
		// Which event it was isn't read yet, so everything is read again, once
		// a burst of them settles.
		app.Router.Changed(repo, route.Change{Tasks: true, Pulls: true, Merged: true, Queue: true, Main: true})
		web.HostEvent(app, repo, about)
		if about.Step == nil {
			return nil
		}
		return steps.Arrived(ctx, repo, about.Change, *about.Step)
	}
}
