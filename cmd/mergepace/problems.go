package main

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/problems"
	"github.com/mergepace/mergepace/internal/safe"
)

// EnvProblemsRepo is the repository (owner/name) that gets a GitHub issue
// for each kind of error this server hits (docs/server-problems.md). Unset:
// errors are only in the log.
const EnvProblemsRepo = "MERGEPACE_PROBLEMS_REPO"

// serverProblems is the server's error reports, off when repo is "".
type serverProblems struct {
	repo  string
	seen  *problems.Collector
	log   *slog.Logger // the log without the watch on it
	watch *slog.Logger // the log with it; the plain one when off
	now   func() time.Time
}

// problemsFrom reads EnvProblemsRepo and puts the watch on log.
func problemsFrom(getenv func(string) string, now func() time.Time, log *slog.Logger) serverProblems {
	p := serverProblems{log: log, watch: log, now: now}
	repo := strings.TrimSpace(getenv(EnvProblemsRepo))
	if repo == "" {
		return p
	}
	if owner, name, ok := strings.Cut(repo, "/"); !ok || !github.ValidRepo(owner, name) {
		log.Warn("issues for server errors are off: " + EnvProblemsRepo + " must be a repository, as owner/name. Fix it and restart Mergepace.")
		return p
	}
	p.repo, p.seen = repo, problems.New(now)
	p.watch = slog.New(p.seen.Watch(log.Handler()))
	return p
}

// watchCrashes sends the crashes in background work, which package safe
// writes to Go's own log otherwise, to the watched log. Call it before any
// loop starts.
func (p serverProblems) watchCrashes() {
	if p.repo != "" {
		safe.Default.Log = p.watch
	}
}

// start opens the issues until ctx ends, on every server copy: each sees
// only its own errors, and the database keeps two from writing the same
// issue.
func (p serverProblems) start(ctx context.Context, status any, keeper *persister, label string) {
	if p.repo == "" {
		return
	}
	issues, ok := status.(problems.Issues)
	if !ok || keeper == nil {
		p.log.Warn("issues for server errors are off: they need the GitHub App and the database. Set both up and restart Mergepace.")
		return
	}
	f := &problems.Filer{Repo: p.repo, Labels: problemLabels(label), Version: version, Issues: issues,
		Keys: alertKeysDB{keeper.conn.Load}, Log: p.log, Now: p.now, Started: p.now()}
	p.log.Info("server errors open issues", "repo", p.repo)
	safe.Go("server problems", func() { f.Run(ctx, p.seen) })
}

// problemLabels are "bug" and the label that makes an issue a task.
func problemLabels(task string) []string {
	if task == "" {
		return []string{"bug"}
	}
	return []string{"bug", task}
}
