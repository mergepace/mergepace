package route

import (
	"fmt"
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
	at     time.Time // when it merged; zero if unknown
}

// mergedInto lists the pull requests of recent that were merged into
// branch and say they close an issue.
func mergedInto(recent []codehost.Change, branch string) []mergedCloses {
	var out []mergedCloses
	for _, p := range recent {
		if p.Merged.IsZero() || len(p.Closes) == 0 || !strings.EqualFold(p.Base, branch) {
			continue
		}
		out = append(out, mergedCloses{pr: p.Number, closes: slices.Clone(p.Closes), at: p.Merged})
	}
	return out
}

// markDoneElsewhere sets doneBy on each open pull request whose task was
// done by another pull request: it says it closes issues (and fixes no
// Mergepace task), and every one of them is closed by some other pull
// request merged into the default branch. doneBy is the first merged pull
// request found for the first issue. Anything it can't tell leaves the
// pull request holding its files (fail closed).
func markDoneElsewhere(inFlight []InFlight, merged []mergedCloses) {
	for i := range inFlight {
		f := &inFlight[i]
		f.doneBy, f.doneIssue = 0, 0
		if f.PR == 0 || len(f.closes) == 0 || len(f.fixes) > 0 {
			continue
		}
		by := 0
		all := true
		for _, issue := range f.closes {
			found := 0
			for _, m := range merged {
				if m.pr != f.PR && slices.Contains(m.closes, issue) {
					found = m.pr
					break
				}
			}
			if found == 0 {
				all = false
				break
			}
			if by == 0 {
				by = found
			}
		}
		if all {
			f.doneBy, f.doneIssue = by, f.closes[0]
		}
	}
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

// mergedFor is how long a merged pull request counts against the issues it
// closes: the window of the merged list (PullsActiveSince, 24 hours).
const mergedFor = 24 * time.Hour

// noteReopened remembers that issue number was put back at now (r.mu not
// held), at most maxDropped per repository, the oldest first out.
func (r *Router) noteReopened(key string, number int, now time.Time) {
	if r.reopened == nil {
		r.reopened = map[string]map[int]time.Time{}
	}
	d := r.reopened[key]
	for n, at := range d {
		if now.Sub(at) >= mergedFor {
			delete(d, n)
		}
	}
	if d == nil {
		d = map[int]time.Time{}
		r.reopened[key] = d
	}
	if _, ok := d[number]; !ok && len(d) >= maxDropped {
		oldest, first := 0, true
		for n, at := range d {
			if first || at.Before(d[oldest]) {
				oldest, first = n, false
			}
		}
		delete(d, oldest)
	}
	d[number] = now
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
