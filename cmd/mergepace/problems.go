package main

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/duework"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/operator"
	"github.com/mergepace/mergepace/internal/problems"
	"github.com/mergepace/mergepace/internal/safe"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web"
)

// EnvProblemsRepo is the repository (owner/name) that gets a GitHub issue
// for each kind of error this server hits (docs/server-problems.md). Unset:
// the errors still make cases for the operator, and no issue.
const EnvProblemsRepo = "MERGEPACE_PROBLEMS_REPO"

// serverProblems is the server's error reports: always counted (they make
// cases when there is a database), with issues only when repo is set.
type serverProblems struct {
	repo  string // "" for no issues
	seen  *problems.Collector
	log   *slog.Logger // the log without the watch on it
	watch *slog.Logger // the log with it; the plain one when off
	now   func() time.Time
}

// problemsFrom reads EnvProblemsRepo and puts the watch on log.
func problemsFrom(getenv func(string) string, now func() time.Time, log *slog.Logger) serverProblems {
	p := serverProblems{log: log, now: now, seen: problems.New(now)}
	p.watch = slog.New(p.seen.Watch(log.Handler()))
	repo := strings.TrimSpace(getenv(EnvProblemsRepo))
	if repo == "" {
		return p
	}
	if owner, name, ok := strings.Cut(repo, "/"); !ok || !github.ValidRepo(owner, name) {
		log.Warn("issues for server errors are off: " + EnvProblemsRepo + " must be a repository, as owner/name. Fix it and restart Mergepace.")
		return p
	}
	p.repo = repo
	return p
}

// watchCrashes sends the crashes in background work, which package safe
// writes to Go's own log otherwise, to the watched log. Call it before any
// loop starts.
func (p serverProblems) watchCrashes() {
	safe.Default.SetLog(p.watch)
}

// start saves a case for each kind of error, and opens its issue when a
// repository is named, until ctx ends, on every server copy: each sees only
// its own errors, and the database keeps two from writing the same case or
// issue. Without the database nothing is kept.
func (p serverProblems) start(ctx context.Context, status any, keeper *persister, label string, due *duework.Scheduler) {
	if keeper == nil {
		if p.repo != "" {
			p.log.Warn("issues for server errors are off: they need the GitHub App and the database. Set both up and restart Mergepace.")
		}
		return
	}
	f := &problems.Filer{Repo: p.repo, Labels: problemLabels(label), Version: version, Log: p.log, Now: p.now, Started: p.now(),
		Cases: errorCases{conn: keeper.conn.Load, wake: func() { wakeJob(due, operator.ErrorJob, "") }}}
	if issues, ok := status.(problems.Issues); ok && p.repo != "" {
		f.Issues, f.Keys = issues, alertKeysDB{keeper.conn.Load}
		p.log.Info("server errors open issues", "repo", p.repo)
	} else if p.repo != "" {
		p.log.Warn("issues for server errors are off: they need the GitHub App and the database. Set both up and restart Mergepace.")
	}
	safe.Go("server problems", func() { f.Run(ctx, p.seen) })
}

// errorCases saves the server's errors as operator cases (problems.Cases)
// and wakes the job that closes them when one opens.
type errorCases struct {
	conn func() *store.DB
	wake func()
}

func (e errorCases) SawServerError(ctx context.Context, key, title, ver string, now time.Time) (int64, bool, error) {
	db := e.conn()
	if db == nil {
		return 0, false, web.ErrNoDatabase
	}
	id, opened, err := db.SawServerError(ctx, key, title, ver, now)
	if err == nil && opened {
		e.wake()
	}
	return id, opened, err
}

const (
	// errorFirstLook, errorLook and errorBudget are when and for how long
	// the job is run on a server whose background work is on timers: a
	// look with nothing due is one read of saved rows.
	errorFirstLook = 2 * time.Minute
	errorLook      = 30 * time.Minute
	errorBudget    = 5 * time.Minute
)

// keepErrorCases registers the job that closes the cases of errors that
// stayed away (operator.CloseQuietErrors), until ctx ends. In requests mode
// the tick and the requests run it; otherwise nothing runs the scheduler, so
// it runs the job itself. Without the scheduler it does nothing.
func keepErrorCases(due *duework.Scheduler, conn func() *store.DB, mode duework.Mode, log *slog.Logger) func(context.Context) {
	return func(ctx context.Context) {
		if due == nil {
			return
		}
		err := due.Register(duework.Job{Name: operator.ErrorJob, Run: func(ctx context.Context, _ string, now time.Time) (next time.Time, err error) {
			safe.Step(ctx, operator.ErrorJob, func() {
				db := conn()
				if db == nil {
					err = web.ErrNoDatabase
					return
				}
				next, err = operator.CloseQuietErrors(ctx, db, version, now)
			})
			return next, err
		}})
		if err != nil {
			log.Error("operator-error-cases: couldn't register its job, so it never runs until this is fixed and the server restarts", "err", err)
			return
		}
		if mode == duework.Requests {
			<-ctx.Done()
			return
		}
		t := time.NewTimer(errorFirstLook)
		defer t.Stop()
		for gap := errorFirstLook; ; gap = errorLook {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
			if _, err := due.RunJobs(ctx, errorBudget, operator.ErrorJob); err != nil && ctx.Err() == nil {
				log.Warn("error cases: some work couldn't be read or saved; it is tried again later", "err", err)
			}
			t.Reset(gap)
		}
	}
}

// problemLabels are "bug" and the label that makes an issue a task.
func problemLabels(task string) []string {
	if task == "" {
		return []string{"bug"}
	}
	return []string{"bug", task}
}
