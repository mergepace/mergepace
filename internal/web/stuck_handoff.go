package web

// Stuck's line for a pushed branch whose pull request was never opened
// (#6264, part 3 of #6213): it reads the rows saved for it (#6256), nothing
// else: no timer and no read of the code host.

import (
	"context"
	"time"

	"github.com/mergepace/mergepace/internal/stuck"
)

const (
	// handoffShowFor is how long a saved row is shown at most: the same
	// week route keeps it (route.handoffKeep); an older row has ended.
	handoffShowFor = 7 * 24 * time.Hour
	// handoffReadWait bounds the database read.
	handoffReadWait = 3 * time.Second
)

// pendingHandoffs is repo's saved pending hand-offs as stuck facts, the
// newest first, at most stuck.MaxItems. Without a store, or when the rows
// can't be read, there are none (fail closed: nothing wrong is shown); a
// failed read is logged.
func (s *Server) pendingHandoffs(ctx context.Context, repo string, now time.Time) []stuck.PendingHandoff {
	if s.Router == nil || s.Router.Handoffs == nil {
		return nil
	}
	cctx, cancel := context.WithTimeout(ctx, handoffReadWait)
	defer cancel()
	rows, err := s.Router.Handoffs.Handoffs(cctx, repo, stuck.MaxItems)
	if err != nil {
		s.Log.Warn("web: couldn't read the pushed branches waiting for their pull requests", "repo", repo, "err", err)
		return nil
	}
	var out []stuck.PendingHandoff
	for _, h := range rows {
		if now.Sub(h.SavedAt) >= handoffShowFor {
			continue
		}
		out = append(out, stuck.PendingHandoff{Task: h.Task, Branch: h.Branch, Why: h.Why, Unfinished: h.Unfinished(), Since: h.SavedAt})
	}
	return out
}
