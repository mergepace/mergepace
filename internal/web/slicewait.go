package web

import (
	"context"

	"github.com/mergepace/mergepace/internal/safe"
)

// WaitBackground waits until every background job a page started, the due
// work a tick or a request ran, every launcher kick and the check queue's
// work due now on this server have finished, and returns ctx's error if ctx
// ends first. Tests use it (see
// settleBackground); it adds no wait to a normal request (#6138).
func (s *Server) WaitBackground(ctx context.Context) error {
	done := make(chan struct{})
	safe.Go("wait background", func() {
		// The jobs that start others wait first: a saved-page read starts
		// background jobs (task files, access checks), and a WaitGroup
		// whose count is zero must not get its first Add while another
		// goroutine is already in Wait (a race on main otherwise).
		for range 2 {
			s.rulesSnapFacts.WG.Wait()
			s.reportFacts.WG.Wait()
			s.teamFacts.WG.Wait()
			s.live.WG.Wait()
			s.orgLast.snap.WG.Wait()
			s.background.Wait()
			s.Launch.kicks.Wait()
		}
		close(done)
	})
	select {
	case <-done:
	case <-ctx.Done():
		return ctx.Err()
	}
	// Checks queued and due now, running or being listed; a check that
	// waits for a later time stays queued (SettleChecks). Returns at once
	// when the check loop isn't running.
	return s.SettleChecks(ctx)
}
