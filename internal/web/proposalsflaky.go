package web

import (
	"context"
	"errors"
	"strings"

	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/proposals"
)

// offerFlakyRerun keeps the proposal "Re-run once before starting a
// fixer?" for repo when main went red and green again with no code change
// at least proposals.FlakyMainMin times in 7 days (#30). It reads only
// saved events and settings, never the code host. Nothing is offered when
// the setting is already on or can't be read (fail closed); the keeper
// refuses the same change while it waits (ErrExists) and for 30 days
// after Skip (ErrSkipped), so it comes once.
func (s *Server) offerFlakyRerun(ctx context.Context, repo string) {
	if s.Proposals == nil || s.Proposals.Store == nil || s.Events == nil {
		return
	}
	n := proposals.FlakyMainReds(mainEpisodes(ctx, s, repo, s.now().Add(-proposals.FlakyMainWindow)), s.now())
	in, ok := proposals.FlakyMainInput(strings.ToLower(repo), n)
	if !ok {
		return
	}
	now := s.proposalNow(ctx, repo, levels.RerunFailedOnMain)
	if on, isBool := now.(bool); !isBool || on {
		return
	}
	if _, err := s.Proposals.Propose(ctx, in, now); err != nil && !errors.Is(err, proposals.ErrExists) && !errors.Is(err, proposals.ErrSkipped) {
		s.Log.Warn("proposals: keeping the flaky main re-run offer", "repo", repo, "err", err)
	}
}
