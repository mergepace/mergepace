package main

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/duework"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/notify"
	"github.com/mergepace/mergepace/internal/operator"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web"
)

// keepLimitOut tells people when GitHub's hourly limit runs out (#2007) and
// closes the operator's case once it is back, until ctx ends:
//
//   - the GitHub client calls the hook when GitHub refuses a call and the
//     limit starts; the database lets one server copy open the case, and
//     only that copy tells the repositories' admins (web.LimitOutTold), so
//     it is one message for each time, however many copies or repositories
//     see it. The operators are told as for any new case;
//   - the job closes the case when this copy's client says no limit is in
//     force (or, for a restarted copy that no longer knows it, after the
//     longest an hourly limit lasts). It runs when the case opens and when
//     the limit is due to end: no timer reads anything.
//
// Nothing here calls GitHub, so it works while the limit is out. Without
// the database, the scheduler or the GitHub client it does nothing.
func keepLimitOut(due *duework.Scheduler, app *web.Server, conn func() *store.DB, told operatorTold, log *slog.Logger) func(context.Context) {
	run := keepJob(due, operator.LimitOutJob, func(ctx context.Context, now time.Time) (time.Time, error) {
		db := conn()
		if db == nil {
			return time.Time{}, web.ErrNoDatabase
		}
		return operator.CloseLimitOut(ctx, limitOutDB{db}, limitEnds(app.GitHub), now)
	}, log)
	return func(ctx context.Context) {
		if app == nil || app.GitHub == nil || due == nil {
			return
		}
		cases := errorCases{conn: conn, told: told, wake: func() { wakeJob(due, operator.LimitOutJob, "") }}
		app.GitHub.OnLimitOut(func(o github.LimitOut) {
			limitOutOpened(ctx, cases, app.Now, limitOutTeller(app, log), o, log)
		})
		run(ctx)
	}
}

// limitOutOpened saves the case for o and, when this call opened it, tells
// the repositories' admins. A failure is logged: the log line "rate limit
// started" is there either way.
func limitOutOpened(ctx context.Context, cases errorCases, now func() time.Time, tell func(context.Context, github.LimitOut, int64), o github.LimitOut, log *slog.Logger) {
	id, opened, err := cases.SawServerError(ctx, operator.LimitOutCause(o.Installation), operator.LimitOutTitle(o.Host, o.Installation, o.Until), version, now())
	if err != nil {
		log.Warn("github: couldn't save the case about the limit running out, so nobody is told of it", "err", err)
		return
	}
	if opened {
		tell(ctx, o, id)
	}
}

// limitEnds reads this copy's client's limits once, for
// operator.CloseLimitOut.
func limitEnds(gh *github.Client) operator.LimitEnd {
	if gh == nil {
		return func(string) (time.Time, bool) { return time.Time{}, false }
	}
	byName := map[string]time.Time{}
	for _, u := range gh.Usage() {
		byName[strings.ToLower(u.Installation)] = u.LimitedUntil
	}
	return func(inst string) (time.Time, bool) {
		until, ok := byName[strings.ToLower(inst)]
		return until, ok
	}
}

// limitOutDB is the database for operator.CloseLimitOut: the server's open
// cases whose cause names a limit that ran out.
type limitOutDB struct{ *store.DB }

func (d limitOutDB) OpenLimitOutCases(ctx context.Context) ([]operator.LimitOutCase, error) {
	cases, err := d.OperatorCases(ctx, true, 0, 100)
	if err != nil {
		return nil, err
	}
	var out []operator.LimitOutCase
	for _, c := range cases {
		if inst, ok := operator.LimitOutInstallation(c.Cause); ok && c.Source == operator.Error && c.Owner == "" {
			out = append(out, operator.LimitOutCase{ID: c.ID, Installation: inst, Opened: c.Opened})
		}
	}
	return out, nil
}

func (d limitOutDB) CloseLimitOutCase(ctx context.Context, id int64, why string, now time.Time) (bool, error) {
	return d.CloseErrorCase(ctx, id, why, now)
}

// limitOutTeller tells the admins of o's repositories (notify.TellLimitOut)
// with app's notifications and links, and logs a failure: the case is
// saved and listed either way.
func limitOutTeller(app *web.Server, log *slog.Logger) func(context.Context, github.LimitOut, int64) {
	return func(ctx context.Context, o github.LimitOut, id int64) {
		if app.Notify == nil {
			return
		}
		base := ""
		if app.Auth != nil {
			base = strings.TrimSuffix(app.Auth.PublicURL(), "/")
		}
		links := notify.Links{Repo: func(repo string) string { return base + "/r/" + repo }}
		n := notify.LimitOut{Host: o.Host, Owner: o.Installation, Until: o.Until, Top: o.Top, TopCalls: o.TopCalls, Calls: o.Calls, Case: id}
		if err := notify.TellLimitOut(ctx, app.Notify, notify.Recipients{}, links, n, app.Now()); err != nil {
			log.Warn("github: couldn't tell the admins the limit ran out; the operator's case is there", "err", err)
		}
	}
}
