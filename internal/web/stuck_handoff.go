package web

// Stuck's line for a pushed branch whose pull request was never opened
// (#6264, part 3 of #6213): it reads the rows saved for it (#6256), nothing
// else: no timer and no read of the code host.

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/interrupted"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/route"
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
	// A task whose run stopped has its one line on Today
	// (interruptedLine): no separate item for it.
	stopped := map[string]bool{}
	for _, st := range interrupted.Waiting(s.savedStops(ctx, repo), now) {
		stopped[strings.ToLower(st.Task)] = true
	}
	// Mergepace's own events say a pull request was opened from a branch
	// before the open pull requests' list does.
	opened := handoffsOpened(s.Events, repo)
	opens := s.handoffOpenOn(repo) // unreadable counts as off: the line shows at once
	var out []stuck.PendingHandoff
	for _, h := range rows {
		if now.Sub(h.SavedAt) >= handoffShowFor || h.Unfinished() && stopped[strings.ToLower(h.Task)] {
			continue
		}
		if at, ok := opened[strings.ToLower(h.Task)+"\n"+h.Branch]; ok && !at.Before(h.SavedAt) {
			continue
		}
		out = append(out, stuck.PendingHandoff{Task: h.Task, Branch: h.Branch, Why: h.Why, Unfinished: h.Unfinished(), Since: h.SavedAt,
			Opens: opens, Error: h.LastError})
	}
	return out
}

// handoffsOpened is when a pull request was opened from each hand-off's
// branch, by lower-case task and branch joined by a newline, from repo's
// events.
func handoffsOpened(log *events.Log, repo string) map[string]time.Time {
	if log == nil {
		return nil
	}
	out := map[string]time.Time{}
	for _, e := range log.Recent(repo, events.KeepPerRepo) {
		if e.Kind == events.HandoffPROpened && e.Task != "" && e.Detail != "" && e.At.After(out[strings.ToLower(e.Task)+"\n"+e.Detail]) {
			out[strings.ToLower(e.Task)+"\n"+e.Detail] = e.At
		}
	}
	return out
}

// accountHoldReader reads the accounts held for credits (the launcher
// store, *store.DB, is one).
type accountHoldReader interface {
	AccountHolds(ctx context.Context, accounts, launchers []string) ([]interrupted.AccountHold, error)
}

// savedStops is repo's saved interrupted tasks, the newest first. Without a
// store, or when the rows can't be read, there are none (a failed read is
// logged).
func (s *Server) savedStops(ctx context.Context, repo string) []interrupted.Stop {
	if s.Router == nil {
		return nil
	}
	st, ok := s.Router.Handoffs.(route.InterruptedStore)
	if !ok {
		return nil
	}
	cctx, cancel := context.WithTimeout(ctx, handoffReadWait)
	defer cancel()
	stops, err := st.InterruptedTasks(cctx, repo, stuck.MaxItems*4)
	if err != nil {
		s.Log.Warn("web: couldn't read the interrupted tasks", "repo", repo, "err", err)
		return nil
	}
	return notTakenAgain(s, repo, stops)
}

// notTakenAgain is stops without those whose task an agent holds a claim on
// now: they ended, though the next decision is what deletes them
// (route.readInterrupted). Claims that can't be read leave every stop in.
func notTakenAgain(s *Server, repo string, stops []interrupted.Stop) []interrupted.Stop {
	if s.Router.Leases == nil || len(stops) == 0 {
		return stops
	}
	active, err := s.Router.Leases.ReadActive(repo, s.Now())
	if err != nil {
		s.Log.Warn("web: couldn't read the claims beside the interrupted tasks", "repo", repo, "err", err)
		return stops
	}
	return slices.DeleteFunc(stops, func(st interrupted.Stop) bool {
		return slices.ContainsFunc(active, func(l lease.Lease) bool { return strings.EqualFold(l.Task, st.Task) })
	})
}

// interruptedLine is Today's one line for all of repo's interrupted tasks
// (docs/design/resume/README.md, section 3; #1469), "" when none waits. It
// reads saved rows only: the stops and the holds of their accounts. When the
// holds can't be read it still says the work is saved, without a reason it
// can't know (fail closed: no time is promised).
func (s *Server) interruptedLine(ctx context.Context, repo string, now time.Time) string {
	stops := s.savedStops(ctx, repo)
	if len(interrupted.Waiting(stops, now)) == 0 {
		return ""
	}
	var holds []interrupted.AccountHold
	if r, ok := s.Launch.Store.(accountHoldReader); ok && r != nil {
		cctx, cancel := context.WithTimeout(ctx, handoffReadWait)
		var err error
		holds, err = r.AccountHolds(cctx, interrupted.Accounts(stops), nil)
		cancel()
		if err != nil {
			s.Log.Warn("web: couldn't read the accounts held for credits", "repo", repo, "err", err)
			holds = nil
		}
	}
	return interrupted.FactsOf(stops, holds, now).Line(now)
}
