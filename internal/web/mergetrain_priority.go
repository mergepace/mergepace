package web

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/mergepace/mergepace/internal/mergequeue"
)

// The merge line's order (#1166, docs/design/launch "Merge planner"):
// trains, one-by-one updates with the base branch and the check after a
// stop rank pull requests with mergequeue.Before. What it needs beyond the
// waiting time comes from the router's queue, built from saved claims, the
// task list and open pull requests' Paths: no read of the code host. When
// the queue can't be read nothing unblocks tasks and nothing is a security
// fix, so the order is the merge wait, then oldest first.

// lineFacts is what the merge line knows of a repository's open pull
// requests from the router's queue.
type lineFacts struct {
	// waiting is, per pull request, how many tasks it unblocks, whole
	// After: chains counted (Queue.PullChains).
	waiting map[int]int
	// security marks the pull requests whose task carries the security
	// label (Queue.Security).
	security map[int]bool
}

// place is pull request pr's place in the line, fixMain and since from the
// caller.
func (l lineFacts) place(pr int, fixMain bool, since time.Time) mergequeue.Place {
	return mergequeue.Place{Number: pr, FixMain: fixMain, Security: l.security[pr], Waiting: l.waiting[pr], Since: since}
}

// lineFactsOf is repo's lineFacts from the router's queue; empty when it
// can't be read (logged).
func lineFactsOf(ctx context.Context, s *Server, repo string) lineFacts {
	if f := s.train().line; f != nil {
		return f(ctx, repo)
	}
	if s.Router == nil {
		return lineFacts{}
	}
	q, err := s.Router.Queue(ctx, repo)
	if err != nil {
		s.trainMarksWarn(repo, "merge line: couldn't read which tasks wait for which pull requests; the line goes by waiting time", err)
		return lineFacts{}
	}
	return lineFacts{waiting: q.PullChains, security: q.Security}
}

// lineSinceOf is since when pull request pr has waited in repo's merge
// line: the earlier of since (the caller's hold, which a new push starts
// again) and its saved mark's First, which a push, a restart or a train
// that ends keeps. So the "next to merge" slot and the check after a stop
// put first the one a train would (#1166). A zero since (unknown) counts
// as longest and stays. With no mark (no train can run here, so none is
// saved) or one that can't be read, since. A saved read, no code host call.
func lineSinceOf(ctx context.Context, s *Server, repo string, pr int, since time.Time) time.Time {
	if since.IsZero() {
		return since
	}
	if possible, known := s.trainPossible(repo); known && !possible {
		return since
	}
	m, ok, err := s.trainMarkOf(ctx, repo, pr)
	if err != nil {
		s.trainMarksWarn(repo, "merge line: couldn't read how long a pull request has waited; it goes by its hold's time", err)
		return since
	}
	if ok && !m.First.IsZero() && m.First.Before(since) {
		return m.First
	}
	return since
}

// trainFillLine sets Waiting and Security on ready from lineFactsOf.
func (s *Server) trainFillLine(ctx context.Context, repo string, ready []mergequeue.Ready) {
	l := lineFactsOf(ctx, s, repo)
	for i := range ready {
		ready[i].Waiting = l.waiting[ready[i].Number]
		ready[i].Security = l.security[ready[i].Number]
	}
}

// lineSort orders prs as the merge line does at now (mergequeue.Before),
// with place giving each one's place and wait the merge wait.
func lineSort(prs []int, place func(pr int) mergequeue.Place, now time.Time, wait time.Duration) {
	slices.SortStableFunc(prs, func(a, b int) int { return mergequeue.Before(place(a), place(b), now, wait) })
}

// trainFirstWords is the sentence saying which ready pull request goes
// first and why, " #12 goes first: 3 tasks wait for it."; "" when the
// order is the usual oldest first.
func (s *Server) trainFirstWords(ctx context.Context, repo string, ready []mergequeue.Ready) string {
	if len(ready) == 0 {
		return ""
	}
	rs := slices.Clone(ready)
	s.trainFillLine(ctx, repo, rs)
	now, wait := s.Now(), s.mergeWait(repo)
	first := mergequeue.LineOrder(now, wait)(rs)[0]
	if first.Number == mergequeue.OldestReady(rs)[0].Number {
		return ""
	}
	return fmt.Sprintf(" #%d goes first: %s.", first.Number, first.Place().Why(now, wait))
}
