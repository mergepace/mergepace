package main

import (
	"context"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/duework"
	"github.com/mergepace/mergepace/internal/faults"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/notify"
	"github.com/mergepace/mergepace/internal/operator"
	"github.com/mergepace/mergepace/internal/problems"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/safe"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web"
)

// EnvProblemsRepo is the repository (owner/name) that gets an issue for
// each kind of error this server hits (docs/server-problems.md): the short
// way to send the server's own errors where a team's errors go with
// app_errors.tasks_in issues. They are counted by the same rules
// (internal/faults) and written by the same issue writer
// (apperrors.FileIssue, #578). Unset: the errors still make cases for the
// operator, and no issue.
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
func (p serverProblems) start(ctx context.Context, status any, keeper *persister, label string, due *duework.Scheduler, told operatorTold) {
	if keeper == nil {
		if p.repo != "" {
			p.log.Warn("issues for server errors are off: they need the GitHub App and the database. Set both up and restart Mergepace.")
		}
		return
	}
	f := &problems.Filer{Repo: p.repo, Labels: problemLabels(label), Version: version, Log: p.log, Now: p.now, Started: p.now(),
		Cases: errorCases{conn: keeper.conn.Load, told: told, wake: func() { wakeJob(due, operator.ErrorJob, "") }}}
	if issues, ok := status.(problems.Issues); ok && p.repo != "" {
		f.Issues, f.Keys = issues, alertKeysDB{keeper.conn.Load}
		f.Approve = ownIssueText(taskTextsDB{keeper.conn.Load}, p.now)
		p.log.Info("server errors open issues", "repo", p.repo)
	} else if p.repo != "" {
		p.log.Warn("issues for server errors are off: they need the GitHub App and the database. Set both up and restart Mergepace.")
	}
	safe.Go("server problems", func() { f.Run(ctx, p.seen) })
}

// ownIssueText keeps the text of an issue about the server's own error as
// written by Mergepace, so agents may take it while it says exactly that
// (route.OwnTaskText). The host's time of the text isn't known (zero), which
// only makes the edited-after-label hold stricter.
func ownIssueText(texts route.TaskTextStore, now func() time.Time) func(context.Context, string, int, string) error {
	return func(ctx context.Context, repo string, n int, body string) error {
		return texts.ApproveTaskText(ctx, repo, "#"+strconv.Itoa(n), route.TextKey(body), route.OwnTaskText, now(), time.Time{})
	}
}

// errorCases saves the server's errors as operator cases (problems.Cases)
// and wakes the job that closes them when one opens.
type errorCases struct {
	conn func() *store.DB
	told operatorTold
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
		e.told.Told(ctx, []int64{id})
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
	return keepJob(due, operator.ErrorJob, func(ctx context.Context, now time.Time) (time.Time, error) {
		db := conn()
		if db == nil {
			return time.Time{}, web.ErrNoDatabase
		}
		return operator.CloseQuietErrors(ctx, db, version, now)
	}, mode, log)
}

// keepJob registers run as the server-wide job name on due, until ctx ends.
// In requests mode the tick and the requests run it; otherwise nothing runs
// the scheduler, so it runs the job itself: first errorFirstLook after the
// start, then every errorLook. Without the scheduler it does nothing.
func keepJob(due *duework.Scheduler, name string, run func(context.Context, time.Time) (time.Time, error), mode duework.Mode, log *slog.Logger) func(context.Context) {
	return func(ctx context.Context) {
		if due == nil {
			return
		}
		err := due.Register(duework.Job{Name: name, Run: func(ctx context.Context, _ string, now time.Time) (next time.Time, err error) {
			safe.Step(ctx, name, func() { next, err = run(ctx, now) })
			return next, err
		}})
		if err != nil {
			log.Error(name+": couldn't register its job, so it never runs until this is fixed and the server restarts", "err", err)
			return
		}
		if mode == duework.Requests {
			<-ctx.Done()
			return
		}
		t := time.NewTimer(errorFirstLook)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
			if _, err := due.RunJobs(ctx, errorBudget, name); err != nil && ctx.Err() == nil {
				log.Warn(name+": some work couldn't be read or saved; it is tried again later", "err", err)
			}
			t.Reset(errorLook)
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

// operatorTold tells the server's operators about cases that just opened
// ("An operator is notified only when a case needs a person"): one
// notification each, and one "N new cases need you" for a burst. Stuck
// work is never told (stuckCases). It reads
// who the operators are and Mergepace's address when it runs, so it follows
// the server's settings.
type operatorTold struct {
	conn   func() *store.DB
	admins func() []string // the operators' logins (MERGEPACE_SERVER_ADMINS)
	base   func() string   // Mergepace's own address
	now    func() time.Time
	log    *slog.Logger
}

// Told gives the operators who have signed in a notification for each case
// in ids. A failure is logged, never returned: the case is saved and listed
// either way.
func (t operatorTold) Told(ctx context.Context, ids []int64) {
	if t.conn == nil || t.admins == nil || t.now == nil || len(ids) == 0 {
		return
	}
	db := t.conn()
	if db == nil {
		return
	}
	now := t.now()
	people, err := db.OperatorPeople(ctx, t.admins(), now)
	if err != nil || len(people) == 0 {
		if err != nil {
			t.log.Warn("operator: couldn't tell the operators about a new case; it is on the Cases list", "err", err)
		}
		return
	}
	times, err := db.OperatorCaseTimes(ctx, now.Add(-faults.Gather))
	if err != nil {
		t.log.Warn("operator: couldn't tell the operators about a new case; it is on the Cases list", "err", err)
		return
	}
	told := 0 // stuck work opens quietly, so it is no part of a burst
	for _, c := range times {
		if c.Source != operator.Stuck {
			told++
		}
	}
	base := ""
	if t.base != nil {
		base = t.base()
	}
	for _, d := range notify.OperatorCaseDrafts(ids, told, now, base) {
		if _, err := notify.DeliverToOperators(ctx, db, d, people, 0, now); err != nil {
			t.log.Warn("operator: couldn't tell the operators about a new case; it is on the Cases list", "err", err)
		}
	}
}

// toldFor is how the operators are told on app's server: the logins in
// MERGEPACE_SERVER_ADMINS and the server's address, read when a case opens.
func toldFor(app *web.Server, conn func() *store.DB, log *slog.Logger) operatorTold {
	return operatorTold{conn: conn, log: log,
		admins: func() []string { return app.ServerAdmins },
		base: func() string {
			if app.Auth == nil {
				return ""
			}
			return app.Auth.PublicURL()
		},
		// app.Now is always set by wiring; if it were nil, nobody is told (fail closed).
		now: app.Now}
}
