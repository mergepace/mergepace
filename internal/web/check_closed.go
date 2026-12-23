package web

import (
	"context"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/github"
)

// Ending the merge check when its pull request is merged or closed (#366):
// the last word on GitHub is "Merged" or "Closed without merging", never a
// "Waiting" that nothing will replace.

// The titles and summaries of an ended check (messages design, "Check
// run": Merged / Closed without merging).
const (
	checkMergedTitle   = "Merged"
	checkClosedTitle   = "Closed without merging"
	checkMergedSummary = "This pull request was merged. **Next:** nothing to do."
	checkClosedSummary = "This pull request was closed without merging. If it is opened again, Mergepace checks it again before it can merge. **Next:** nothing to do."
)

// The words postedCheck.status keeps for an ended check. Neither is
// "success", so no hold after a settings change (holdPosted,
// recheckStale) and no sweep (sweepChecks) looks at it again.
const (
	checkEndedMerged = "merged"
	checkEndedClosed = "closed"
)

// endCheckFor bounds ending one check: its tries and their waits.
const endCheckFor = time.Minute

// ended reports whether l is the check posted when its pull request was
// merged or closed.
func (l postedCheck) ended() bool {
	return l.status == checkEndedMerged || l.status == checkEndedClosed
}

// endCheckEvent ends the merge check of the pull request a pull_request
// "closed" delivery is about (endCheck), in the background so the delivery
// isn't kept waiting on the code host. The payload says the head and
// whether it was merged: nothing is read for it.
func (s *Server) endCheckEvent(ctx context.Context, event, action, repo string, pr *webhookPR) {
	if event != "pull_request" || action != "closed" || pr == nil || !s.checksOn() ||
		!validRepo(repo) || pr.Number <= 0 || pr.Head.SHA == "" {
		return
	}
	number, head, merged := pr.Number, pr.Head.SHA, pr.Merged
	ctx = context.WithoutCancel(ctx)
	s.goBackground("merge check end", func() {
		ctx, cancel := context.WithTimeout(ctx, endCheckFor)
		defer cancel()
		s.endCheck(ctx, repo, number, head, merged)
	})
}

// endCheck posts the last merge check of repo#pr, closed on head: "Merged"
// or "Closed without merging", one write and no read from the code host,
// and keeps it as what was posted, in memory and in the database, so a
// repeated delivery, another server copy or a restart doesn't post it
// again. Its saved "may merge" result is forgotten, so a settings change
// holds nothing there.
//
// Nothing gets looser: the check on a commit counts for every pull request
// with that head, and a required check passes on a success (and on a
// neutral one). So "Merged" passes only where Mergepace's own last result
// on that same head already let it merge; every other end is a failure, so
// it never lets another pull request on the commit through, nor a closed
// one opened again before it is decided again (the reopened event queues
// that decision, which is posted over it). While another pull request this
// copy checked has the same head, nothing is posted: its own result stays.
// A pull request whose check was never posted (an old one, or one from
// before checks were on) is left as it is.
func (s *Server) endCheck(ctx context.Context, repo string, pr int, head string, merged bool) {
	key := checkKey(repo, pr)
	s.loadPostedCheck(ctx, key, repo, pr)
	status, title, summary := checkEndedClosed, checkClosedTitle, checkClosedSummary
	if merged {
		status, title, summary = checkEndedMerged, checkMergedTitle, checkMergedSummary
	}
	sig := head + "|" + status
	q := s.queue()
	q.mu.Lock()
	l, known := q.last[key]
	if !known || l.key == sig || q.headSharedLocked(key, repo, head) {
		q.mu.Unlock()
		return // never posted, already ended, or another pull request's result stays
	}
	pass := merged && l.head == head && l.status == "success"
	// Marked ended before it is posted, so a hold after a settings change
	// or the sweep doesn't post over it meanwhile. The key stays empty
	// until it is posted, so a delivery sent again still posts it.
	q.last[key] = postedCheck{repo: repo, pr: pr, head: head, status: status, at: s.Now()}
	q.mu.Unlock()
	if err := s.forgetYes(ctx, repo, pr, "", time.Time{}); err != nil {
		s.Log.Debug("merge check: couldn't forget an ended pull request's result; a settings change skips it", "repo", repo, "pr", pr, "err", err)
	}
	run := github.CheckRun{Name: CheckName, HeadSHA: head, Status: "completed", Conclusion: "failure"}
	if pass {
		run.Conclusion = "success"
	}
	run.Output.Title, run.Output.Summary = title, summary
	s.addCheckLinks(&run, repo, pr)
	if err := s.postTried(ctx, repo, run); err != nil {
		s.Log.Warn("merge check: couldn't post the last check of a merged or closed pull request; it shows its earlier result", "repo", repo, "pr", pr, "err", err)
		return
	}
	now := s.Now()
	done := postedCheck{repo: repo, pr: pr, head: head, key: sig, status: status, at: now, decided: now}
	q.mu.Lock()
	q.last[key] = done
	q.mu.Unlock()
	s.savePostedCheck(ctx, done)
	s.Log.Info("merge check ended", "repo", repo, "pr", pr, "status", status, "conclusion", run.Conclusion)
}

// headSharedLocked reports whether another pull request of repo this copy
// posted a check for (one not ended) has head as its head too. Called with
// q.mu held.
func (q *checkQueue) headSharedLocked(key, repo, head string) bool {
	for k, o := range q.last {
		if k != key && o.head == head && !o.ended() && strings.EqualFold(o.repo, repo) {
			return true
		}
	}
	return false
}

// endedOn reports whether repo#pr's check was ended on head (endCheck), as
// this copy remembers it or, without that, as the database saved it (read
// only, so nothing more is remembered here). A read that fails counts as
// not ended: the hold is then posted, as before.
func (s *Server) endedOn(ctx context.Context, repo string, pr int, head string) bool {
	q := s.queue()
	q.mu.Lock()
	l, ok := q.last[checkKey(repo, pr)]
	q.mu.Unlock()
	if ok {
		return l.ended() && l.head == head
	}
	db := s.postedStore()
	if db == nil {
		return false
	}
	rctx, cancel := context.WithTimeout(ctx, postedReadFor)
	defer cancel()
	c, found, err := db.PostedCheckOf(rctx, repo, pr)
	return err == nil && found && c.Head == head && (c.Status == checkEndedMerged || c.Status == checkEndedClosed)
}
