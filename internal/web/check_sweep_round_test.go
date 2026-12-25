package web

import (
	"context"
	"time"
)

// sweepOpenPulls runs one round of the sweep over repos, as its job does for
// each (runSweepJob): it queues at most checkSweep pull requests, from index
// from on, and returns where the next round starts and how many it queued.
func (s *Server) sweepOpenPulls(ctx context.Context, repos []string, from int, spread time.Duration) (next, queued int) {
	if len(repos) == 0 {
		return 0, 0
	}
	n := min(len(repos), checkSweep)
	gap := spread / time.Duration(n)
	from %= len(repos)
	listed := 0
	for i := range n {
		if queued >= checkSweep {
			return (from + i) % len(repos), queued
		}
		repo := repos[(from+i)%len(repos)]
		if !validRepo(repo) {
			continue
		}
		s.loadSweepFacts(ctx, repo) // once per repository: its saved pace and checks (#3697)
		if !s.sweepRepoDue(repo) {
			continue // not listed: it isn't due on its own pace (paceEvery)
		}
		if listed > 0 && gap > 0 {
			t := time.NewTimer(gap)
			select {
			case <-ctx.Done():
				t.Stop()
				return (from + i) % len(repos), queued
			case <-t.C:
			}
		}
		listed++
		done, cut, err := s.sweepRepo(ctx, repo, checkSweep-queued)
		if err != nil {
			continue // logged; tried again next round
		}
		queued += done
		if cut {
			// This repository wasn't fully queued: the next round starts
			// with it, or after it when it began this round.
			return (from + max(i, 1)) % len(repos), queued
		}
	}
	return (from + n) % len(repos), queued
}
