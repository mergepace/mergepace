package web

import (
	"context"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/github"
)

// When CI finishes behind an empty check suite (#169).
//
// Some apps make a check suite on every push and never add a check run to
// it. The CI read counts such a suite as running for ten minutes after it
// was made, until the app is noted as building nothing in the repository
// (github.Client.KeepNoRunApps); from then on it isn't waited for. While it
// is (the first pull request after the app is installed), the merge check
// is decided again exactly when that wait ends (HeadSuite.SuiteWaitUntil),
// through the check queue and one scheduled wake of its job, not on the
// next follow-up minutes later. The merge check's summary names the apps
// not waited for, so a person can see why.

// suiteWaitWake queues pull request pr's check for when the empty check
// suites on head stop counting, when the last CI read of head says that is
// all that is left to wait for and it is ahead. A check queued sooner
// keeps its time. In requests mode the queue's job is woken then
// (Scheduler.WakeAt); the loop takes the check when it is due.
func (s *Server) suiteWaitWake(ctx context.Context, repo string, pr int, head string) {
	if s.GitHub == nil || head == "" || !s.checksOn() {
		return
	}
	owner, name, _ := strings.Cut(repo, "/")
	hs, ok := s.GitHub.HeadSuites(owner, name, head)
	now := s.Now()
	if !ok || !hs.SuiteWaitUntil.After(now) {
		return
	}
	at := hs.SuiteWaitUntil
	q := s.queue()
	key := checkKey(repo, pr)
	q.mu.Lock()
	if old, queued := q.due[key]; queued && !old.at.After(at) {
		q.mu.Unlock()
		return // due sooner already
	} else if queued {
		old.at = at
		q.due[key] = old
	} else if len(q.due) < checkQueued {
		q.due[key] = checkJob{repo: repo, pr: pr, at: at, first: now}
	} else {
		q.mu.Unlock()
		return // the queue is full: the follow-ups still come
	}
	wake := s.requestsMode() && s.Due != nil && (q.queueNext.IsZero() || at.Before(q.queueNext))
	if wake {
		q.queueNext = at
	}
	q.mu.Unlock()
	if !wake {
		return
	}
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := s.Due.WakeAt(wctx, checkQueueJob, "", at); err != nil {
		s.Log.Debug("merge check: couldn't save when the CI wait ends; the follow-ups still come", "repo", repo, "pr", pr, "err", err)
	}
}

// notWaitedFor adds to run's summary, before its links, the apps the CI
// read of its head left out because they build nothing in the repository
// (HeadSuite.NotWaitedFor), and what undoes it. Nothing when there are
// none, or the head wasn't read here lately.
func (s *Server) notWaitedFor(run *github.CheckRun, repo string) {
	if s.GitHub == nil || run.HeadSHA == "" {
		return
	}
	owner, name, _ := strings.Cut(repo, "/")
	hs, ok := s.GitHub.HeadSuites(owner, name, run.HeadSHA)
	if !ok || len(hs.NotWaitedFor) == 0 {
		return
	}
	names := make([]string, 0, len(hs.NotWaitedFor))
	for _, a := range hs.NotWaitedFor {
		names = append(names, a.Label())
	}
	body, links := splitCheckLinks(run)
	run.Output.Summary = body + "\n\n**Not waited for:** " + strings.Join(names, ", ") +
		" (made no checks on earlier commits here). Mergepace waits for an app again once it makes a check," +
		" and always waits for the checks the branch requires." + links
}
