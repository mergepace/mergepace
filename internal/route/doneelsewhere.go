package route

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
)

// mergedCloses is what the pull requests merged into the default branch in
// the last 24 hours say they close: the facts markDoneElsewhere needs, with
// no git host types.
type mergedCloses struct {
	pr     int
	closes []int
	// partOf is the issues it says it is part of: kept for the give-back
	// check only (closedAfter); it never marks a task done.
	partOf []int
	at     time.Time // when it merged; zero if unknown
}

// mergedInto lists the pull requests of recent that were merged into
// branch and say they close an issue.
func mergedInto(recent []codehost.Change, branch string) []mergedCloses {
	var out []mergedCloses
	for _, p := range recent {
		if p.Merged.IsZero() || len(p.Closes)+len(p.PartOf) == 0 || !strings.EqualFold(p.Base, branch) {
			continue
		}
		out = append(out, mergedCloses{pr: p.Number, closes: slices.Clone(p.Closes), partOf: slices.Clone(p.PartOf), at: p.Merged})
	}
	return out
}

// markDoneElsewhere sets doneBy on each open pull request whose task was
// done by another pull request: it says it closes issues (and fixes no
// Mergepace task), and every one of them is closed by some other pull
// request merged into the default branch and not put back as a task since
// (reopened: when each issue was, #1210). doneBy is the first merged pull
// request found for the first issue. Anything it can't tell leaves the
// pull request holding its files (fail closed): with known false (the
// reopens couldn't be read) none is marked, and a merge with no known time
// doesn't count against a reopen.
func markDoneElsewhere(inFlight []InFlight, merged []mergedCloses, reopened map[int]time.Time, known bool) {
	for i := range inFlight {
		f := &inFlight[i]
		f.doneBy, f.doneIssue = 0, 0
		if !known || f.PR == 0 || len(f.closes) == 0 || len(f.fixes) > 0 {
			continue
		}
		by := 0
		for _, issue := range f.closes {
			found := mergedBefore(f.PR, issue, merged, reopened)
			if found == 0 {
				by = 0
				break
			}
			if by == 0 {
				by = found
			}
		}
		if by != 0 {
			f.doneBy, f.doneIssue = by, f.closes[0]
		}
	}
}

// mergedBefore is the first pull request of merged, other than pr, that
// closes issue and merged after the issue was last put back as a task
// (reopened), or 0.
func mergedBefore(pr, issue int, merged []mergedCloses, reopened map[int]time.Time) int {
	back, wasBack := reopened[issue]
	for _, m := range merged {
		if m.pr == pr || !slices.Contains(m.closes, issue) {
			continue
		}
		if wasBack && (m.at.IsZero() || !back.Before(m.at)) {
			continue // put back after this merge, or can't tell
		}
		return m.pr
	}
	return 0
}

// stillHolding is inFlight without the pull requests whose task another
// pull request did: the ones that hold files.
func stillHolding(inFlight []InFlight) []InFlight {
	out := make([]InFlight, 0, len(inFlight))
	for _, f := range inFlight {
		if f.doneBy == 0 {
			out = append(out, f)
		}
	}
	return out
}

// MaxDoneElsewhere is the most pull requests DoneElsewhere lists.
const MaxDoneElsewhere = 50

// DoneElsewhere is an open pull request whose task another merged pull
// request did: Issue is the task, By the merged pull request, Opened when
// the open one was opened (zero if unknown).
type DoneElsewhere struct {
	PR     int
	Issue  int
	By     int
	Opened time.Time
}

// doneElsewhere lists the pull requests of inFlight that markDoneElsewhere
// marked, oldest first, at most MaxDoneElsewhere.
func doneElsewhere(inFlight []InFlight) []DoneElsewhere {
	var out []DoneElsewhere
	for _, f := range inFlight {
		if f.doneBy != 0 {
			out = append(out, DoneElsewhere{PR: f.PR, Issue: f.doneIssue, By: f.doneBy, Opened: f.opened})
		}
	}
	slices.SortStableFunc(out, func(a, b DoneElsewhere) int { return a.PR - b.PR })
	if len(out) > MaxDoneElsewhere {
		out = out[:MaxDoneElsewhere]
	}
	return out
}

// DoneElsewhere is repo's open pull requests whose task another merged pull
// request did (markDoneElsewhere), by number: nobody works on them, and
// Mergepace doesn't merge them. An error when the code host can't be read.
func (r *Router) DoneElsewhere(ctx context.Context, repo string) (map[int]DoneElsewhere, error) {
	snap, err := r.view(ctx, repo)
	if err != nil {
		return nil, hostErr(err)
	}
	out := map[int]DoneElsewhere{}
	for _, d := range doneElsewhere(snap.inFlight) {
		out[d.PR] = d
	}
	return out, nil
}

// mergedFor is how long a merged pull request counts against the issues it
// closes: the window of the merged list (PullsActiveSince, 24 hours).
const mergedFor = 24 * time.Hour

// ReopenedStore keeps when each issue was put back as a task (reopened,
// or given the task label again) in the database (#1210), so every server
// copy, and the same one after a restart, knows a pull request merged
// before then didn't finish it.
type ReopenedStore interface {
	// SaveReopenedIssue keeps that number was put back at at (a later
	// time wins), and deletes repo's rows older than keep and past most.
	SaveReopenedIssue(ctx context.Context, repo string, number int, at time.Time, keep time.Duration, most int) error
	// ReopenedIssues is repo's issues put back after since, with when.
	ReopenedIssues(ctx context.Context, repo string, since time.Time, most int) (map[int]time.Time, error)
}

// noteReopened remembers that issue number was put back at now (r.mu
// held), at most maxDropped per repository, the oldest first out.
func (r *Router) noteReopened(key string, number int, now time.Time) {
	r.noteReopenedAt(key, number, now, now)
}

// noteReopenedAt is noteReopened for a reopen at at, learnt at now (from
// the database, ReopenedStore): a later time already remembered is kept,
// and when the repository is full a reopen older than all of them is
// left out.
func (r *Router) noteReopenedAt(key string, number int, at, now time.Time) {
	if now.Sub(at) >= mergedFor {
		return
	}
	if r.reopened == nil {
		r.reopened = map[string]map[int]time.Time{}
	}
	d := r.reopened[key]
	for n, t := range d {
		if now.Sub(t) >= mergedFor {
			delete(d, n)
		}
	}
	if d == nil {
		d = map[int]time.Time{}
		r.reopened[key] = d
	}
	if was, ok := d[number]; ok {
		if was.After(at) {
			return
		}
	} else if len(d) >= maxDropped {
		oldest, first := 0, true
		for n, t := range d {
			if first || t.Before(d[oldest]) {
				oldest, first = n, false
			}
		}
		if at.Before(d[oldest]) {
			return
		}
		delete(d, oldest)
	}
	d[number] = at
}

// saveReopened keeps that issue n of repo was put back at at in the
// database (Reopened), so other server copies and a restart know it too.
// A failure is logged: this copy still knows it.
func (r *Router) saveReopened(repo string, n int, at time.Time) {
	if r.Reopened == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), closedStoreWait)
	err := r.Reopened.SaveReopenedIssue(ctx, repo, n, at, mergedFor, maxDropped)
	cancel()
	if err != nil {
		r.logger().Warn("done elsewhere: couldn't save that an issue was reopened; other server copies may still call it done", "repo", repo, "issue", n, "err", err)
	}
}

// reopensFor is when repo's issues were put back as tasks, for
// markDoneElsewhere: the saved ones (Reopened) read in with this copy's
// own, when merged has anything they could count against. known is false
// when the saved ones couldn't be read.
func (r *Router) reopensFor(ctx context.Context, repo string, merged []mergedCloses) (reopened map[int]time.Time, known bool) {
	key := strings.ToLower(repo)
	if r.Reopened != nil && len(merged) > 0 {
		now := r.now()
		c, cancel := context.WithTimeout(ctx, closedStoreWait)
		saved, err := r.Reopened.ReopenedIssues(c, repo, now.Add(-mergedFor), maxDropped)
		cancel()
		if err != nil {
			r.logger().Warn("done elsewhere: couldn't read the reopened issues; pull requests keep their files", "repo", repo, "err", err)
			return nil, false
		}
		r.mu.Lock()
		for n, at := range saved {
			r.noteReopenedAt(key, n, at, now)
		}
		r.mu.Unlock()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return maps.Clone(r.reopened[key]), true
}

// doneByMerge is the newest pull request in merged that closes GitHub issue
// number, or 0: the issue is already done, even if GitHub left it open. It
// is 0 when the issue was reopened (or got the task label back) after that
// merge. A merge with no known time still counts, and a reopen can't be
// compared with it, so the issue stays out (fail closed). Only the merged
// list the router already keeps is read: no git host calls, nothing is
// written.
func (r *Router) doneByMerge(key string, number int, merged []mergedCloses) int {
	return r.doneByMergeAt(key, number, merged).pr
}

// doneByMergeAt is doneByMerge with the merged pull request whole (zero
// value when the issue isn't done by a merge).
func (r *Router) doneByMergeAt(key string, number int, merged []mergedCloses) mergedCloses {
	if number <= 0 {
		return mergedCloses{}
	}
	var by *mergedCloses
	for i := range merged {
		m := &merged[i]
		if slices.Contains(m.closes, number) && (by == nil || m.at.After(by.at)) {
			by = m
		}
	}
	if by == nil {
		return mergedCloses{}
	}
	r.mu.Lock()
	at, back := r.reopened[key][number]
	r.mu.Unlock()
	if back && !by.at.IsZero() && at.After(by.at) {
		return mergedCloses{}
	}
	return *by
}

// IssueDoneElsewhere is an open issue the router passes over because a
// merged pull request closes it (the git host left it open): Issue is the
// issue, By the merged pull request, Merged when it merged (zero if
// unknown). A person closes the issue.
type IssueDoneElsewhere struct {
	Issue  int
	By     int
	Merged time.Time
}

// issuesDoneElsewhere lists the open issues of tasks that a pull request of
// merged closes (doneByMergeAt), oldest merge first, at most
// MaxDoneElsewhere. It reads only the lists the router already holds.
func (r *Router) issuesDoneElsewhere(key string, tasks []Task, merged []mergedCloses) []IssueDoneElsewhere {
	var out []IssueDoneElsewhere
	seen := map[int]bool{}
	for _, t := range tasks {
		if t.Number <= 0 || seen[t.Number] {
			continue
		}
		seen[t.Number] = true
		if m := r.doneByMergeAt(key, t.Number, merged); m.pr > 0 {
			out = append(out, IssueDoneElsewhere{Issue: t.Number, By: m.pr, Merged: m.at})
		}
	}
	slices.SortStableFunc(out, func(a, b IssueDoneElsewhere) int {
		if c := a.Merged.Compare(b.Merged); c != 0 {
			return c
		}
		return a.Issue - b.Issue
	})
	if len(out) > MaxDoneElsewhere {
		out = out[:MaxDoneElsewhere]
	}
	return out
}

// doneByMergeReason is the skip's reason, in plain words.
func doneByMergeReason(issue, by int) string {
	return fmt.Sprintf("#%d was already done by #%d, which merged; close the issue", issue, by)
}

// claimDoneByMerge answers a claim on a GitHub issue a merged pull request
// already did: wait, like a task that is taken. held is false for anything
// else.
func (r *Router) claimDoneByMerge(repo, task string, paths []string, snap *snapshot) (Result, bool) {
	n := issueNumber(task)
	by := r.doneByMerge(strings.ToLower(repo), n, snap.merged)
	if by == 0 {
		return Result{}, false
	}
	t := Task{Ref: task, Number: n, Paths: paths}
	return Result{Status: Wait, Why: NoFreeTask, Task: &t,
		Reason:  doneByMergeReason(n, by) + ". Take another task.",
		Skipped: []Skip{{Task: task, With: doneByMergeReason(n, by), Kind: SkipDone}}}, true
}
