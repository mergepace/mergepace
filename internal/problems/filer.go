package problems

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"time"

	"github.com/mergepace/mergepace/internal/apperrors"
	"github.com/mergepace/mergepace/internal/clienterr"
	"github.com/mergepace/mergepace/internal/faults"
)

const (
	// Together, MaxNewADay and gather are the shared rules of
	// internal/faults: many kinds at once make one issue, at most
	// MaxNewADay new issues a day (by all server copies), and gather is
	// how long after the first problem the others are waited for.
	Together   = faults.Together
	MaxNewADay = faults.MaxNewADay
	gather     = faults.Gather
	// retry is how long after a failed write it is tried again.
	retry = 10 * time.Minute
	// settle is how long after an issue was closed a server must have
	// started for its errors to open it again: a server that started
	// sooner may have been built before the fix.
	settle = 30 * time.Minute
	// callWait bounds one round of writes.
	callWait = 2 * time.Minute
)

// Issues writes to the code host: the same writer as the issues made from
// a team's errors (apperrors.IssueHost). An issue is found again by its
// title, among those Mergepace opened itself.
type Issues = apperrors.IssueHost

// Keys says, for all server copies and across restarts, whether something
// was done already (store.DB's event_once keys).
type Keys interface {
	ClaimEventOnce(ctx context.Context, repo, key string, now time.Time) (first bool, err error)
	ForgetEventOnce(ctx context.Context, repo, key string) error
}

// Cases saves a kind of error as an operator case (store.DB). The same
// kind seen again joins its open case: no second one.
type Cases interface {
	SawServerError(ctx context.Context, key, title, version string, now time.Time) (id int64, opened bool, err error)
}

// Filer opens the issues and saves the cases.
type Filer struct {
	Repo    string // owner/name
	Labels  []string
	Version string // the commit the server runs
	// Issues and Keys are nil for no issues (no repository named): the
	// errors still make cases. Cases is nil for no cases.
	Issues Issues
	Keys   Keys
	Cases  Cases
	// Approve keeps body, the exact text of the new issue n, as one agents
	// may take (#675; owner, 2026-12-24): any edit of it waits for a person.
	// It is asked only where ownWords says so. nil, or an error: the issue
	// waits for a person to add the task label.
	Approve func(ctx context.Context, repo string, n int, body string) error
	// Log must not be a logger the Collector watches: a write that fails
	// never becomes a problem of its own.
	Log     *slog.Logger
	Now     func() time.Time
	Started time.Time // when this server started
}

// Run opens issues for c's problems until ctx ends.
func (f *Filer) Run(ctx context.Context, c *Collector) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-c.Ready():
		}
		if !wait(ctx, gather) {
			return
		}
		for !f.File(ctx, c) {
			if !wait(ctx, retry) {
				return
			}
		}
	}
}

func wait(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// File writes what is due now: a case for each kind (Cases) and its issue
// (Issues). Neither stops the other. It is false when something couldn't be
// written and should be tried again.
func (f *Filer) File(ctx context.Context, c *Collector) bool {
	ctx, cancel := context.WithTimeout(ctx, callWait)
	defer cancel()
	ps := c.Due()
	again := make([]bool, len(ps))
	f.saveCases(ctx, ps, again)
	f.fileIssues(ctx, ps, again)
	ok := true
	for i, p := range ps {
		if again[i] {
			c.Return(p)
			ok = false
		}
	}
	return ok
}

// saveCases saves each problem as an operator case: it joins the open case
// of its kind or opens one. It marks the ones that couldn't be saved.
func (f *Filer) saveCases(ctx context.Context, ps []Problem, again []bool) {
	if f.Cases == nil {
		return
	}
	for i, p := range ps {
		if _, _, err := f.Cases.SawServerError(ctx, p.Key(), p.Title(), f.Version, f.Now()); err != nil {
			f.Log.Warn("server problems: couldn't save the case; trying again in 10 minutes. Check that the database answers", "err", err)
			again[i] = true
		}
	}
}

// fileIssues writes the issues for ps, marking the ones it couldn't write.
// With no Issues (no repository named) there is nothing to write. A kind
// whose issue was written already is not written twice when only its case
// is tried again: once keeps one a day.
func (f *Filer) fileIssues(ctx context.Context, ps []Problem, again []bool) {
	if f.Issues == nil {
		return
	}
	if faults.OneForAll(len(ps)) {
		if err := f.once(ctx, togetherTitle, func() error { return f.write(ctx, togetherTitle, togetherBody(ps, f.Version), "", false) }); err != nil {
			f.failed(err)
			for i := range ps {
				again[i] = true
			}
		}
		return
	}
	for i, p := range ps {
		title := p.Title()
		if err := f.once(ctx, title, func() error { return f.write(ctx, title, p.Body(f.Version), p.AgainComment(f.Version), p.ownWords()) }); err != nil {
			f.failed(err)
			again[i] = true
		}
	}
}

// ownWords says whether p's issue holds only Mergepace's own words, about
// something only the server's code can report. Not when a piece that looked
// like outside text was cut from its line, nor for a report from a browser,
// which anyone signed in can send.
func (p Problem) ownWords() bool { return !p.Cut && p.Text != clienterr.Message }

func (f *Filer) failed(err error) {
	f.Log.Warn("server problems: couldn't write the issue; trying again in 10 minutes. Check that the code host connection may write issues to the repository in MERGEPACE_PROBLEMS_REPO", "err", err)
}

// once does do at most once a day for title and version, whichever server
// copy sees the problem: a new version may open again what an older one had
// to leave closed. A do that fails is given back.
func (f *Filer) once(ctx context.Context, title string, do func() error) error {
	key := "problem:" + f.day() + ":" + sum(title) + ":" + f.Version
	first, err := f.Keys.ClaimEventOnce(ctx, f.Repo, key, f.Now())
	if err != nil || !first {
		return err
	}
	if err := do(); err != nil {
		f.forget(ctx, key)
		return err
	}
	return nil
}

func (f *Filer) forget(ctx context.Context, key string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := f.Keys.ForgetEventOnce(ctx, f.Repo, key); err != nil {
		f.Log.Warn("server problems: couldn't give back a problem after a failed write; it waits until tomorrow", "err", err)
	}
}

func (f *Filer) day() string { return f.Now().UTC().Format("2006-01-02") }

// write opens the issue with title, or opens a closed one again when this
// server started at least settle after it was closed, through the issue
// writer every error source shares (apperrors.FileIssue). An open one says
// it all already. own says agents may take a new one (Approve).
func (f *Filer) write(ctx context.Context, title, body, again string, own bool) error {
	iss := apperrors.Issue{Title: title, Body: body, Labels: f.Labels, Again: again,
		MayReopen: func(closed time.Time) bool { return !f.Started.Before(closed.Add(settle)) }}
	n, did, err := apperrors.FileIssue(ctx, f.Issues, f.Repo, iss, f.room)
	switch {
	case did == apperrors.IssueReopened && err != nil:
		// It is open again, which is what counts.
		f.Log.Warn("server problems: couldn't say on the issue that it happened again", "issue", n, "err", err)
		return nil
	case err != nil:
		return err
	case did == apperrors.IssueReopened:
		f.Log.Info("server problems: opened the issue again", "issue", n)
	case did == apperrors.IssueOpened:
		f.Log.Info("server problems: opened an issue", "issue", n)
		if !own || f.Approve == nil {
			return nil
		}
		if err := f.Approve(ctx, f.Repo, n, body); err != nil {
			f.Log.Warn("server problems: couldn't save the new issue's text, so it waits for a person to add the task label", "issue", n, "err", err)
		}
	case did == apperrors.IssueNoRoom:
		f.Log.Warn("server problems: today's issues are used up; this one waits until it happens again tomorrow", "title", title)
	}
	return nil
}

// room takes the first free one of today's new issues, for all server
// copies.
func (f *Filer) room(ctx context.Context) (func(), bool, error) {
	for i := range MaxNewADay {
		day, _ := faults.DayKey(f.Now(), i)
		key := "problem-" + day
		first, err := f.Keys.ClaimEventOnce(ctx, f.Repo, key, f.Now())
		if err != nil {
			return nil, false, err
		}
		if first {
			return func() { f.forget(ctx, key) }, true, nil
		}
	}
	return nil, false, nil
}

// sum is a short stable name for s.
func sum(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:3])
}
