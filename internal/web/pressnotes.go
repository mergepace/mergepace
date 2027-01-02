package web

import (
	"context"
	"slices"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/decisions"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/stuck"
)

// What a press on a Stuck now row did, worked out each time the cards are
// drawn from what the press saved, never kept on the cards: a read behind
// the press replaces them, and the button would come back although the
// press worked. A row says it for as long as a second press would do
// nothing new.

// pressNotes puts those notes on d's rows. It is asked only for rows whose
// button the viewer would see. What can't be read leaves the button: its
// press checks everything again.
func (s *Server) pressNotes(ctx context.Context, d *liveData) {
	var notes []func(stuckLine) string
	if d.CanStartBuilder || d.CanStartAgain {
		if note := s.startBuilderNotes(ctx, d.Repo); note != nil {
			notes = append(notes, note)
		}
	}
	if d.CanRunAgain {
		notes = append(notes, func(l stuckLine) string { return s.runAgainNoteFor(d.Repo, l.runAgainPR()) })
	}
	if d.CanAnswer {
		if note := s.answerNotes(ctx, d.Repo); note != nil {
			notes = append(notes, note)
		}
	}
	if len(notes) == 0 {
		return
	}
	d.Stuck = slices.Clone(d.Stuck)
	for i := range d.Stuck {
		for _, note := range notes {
			if d.Stuck[i].Note == "" {
				d.Stuck[i].Note = note(d.Stuck[i])
			}
		}
	}
}

// startBuilderNotes says, for a row, that a builder an admin asked for is
// about to start, or that one works on its pull request; nil when that
// can't be read.
func (s *Server) startBuilderNotes(ctx context.Context, repo string) func(stuckLine) string {
	now := s.Now()
	all, err := s.Launch.Store.RecentStarts(ctx, repo, now.Add(-dispatch.BudgetWindow))
	if err != nil {
		s.Log.Warn("today: reading the recent starts", "repo", repo, "err", err)
		return nil
	}
	starts, evs := s.previewStarts(repo, all), s.Events.KeptLonger(repo)
	var claims []lease.Lease
	if s.Router.Leases != nil {
		claims = s.Router.Leases.Active(repo, now)
	}
	claiming := startsClaiming(claims)
	return func(l stuckLine) string {
		pr := l.startBuilderPR()
		switch {
		case pr <= 0:
			return ""
		case dispatch.AskedWaits(evs, starts, pr, now):
			return startBuilderNote(pr)
		case dispatch.AskedBusy(evs, starts, claiming, pr, now):
			return startBuilderGoingNote(pr)
		}
		return ""
	}
}

// startsClaiming is which starts' agents hold one of claims, by lower-case
// start ID (dispatch.AskedBusy's claiming).
func startsClaiming(claims []lease.Lease) map[string]bool {
	out := map[string]bool{}
	for _, l := range claims {
		if _, id, ok := launcher.StartIDFromAgent(l.Agent); ok {
			out[strings.ToLower(id)] = true
		}
	}
	return out
}

// runAgainNoteFor is what a row says while pull request pr's check was
// asked to run again a moment ago, or "".
func (s *Server) runAgainNoteFor(repo string, pr int) string {
	if pr <= 0 {
		return ""
	}
	head, apps, ok := s.otherAppPendingMark(repo, pr)
	if !ok || !s.runAgains.recent(checkKey(repo, pr)+"@"+head, s.Now()) {
		return ""
	}
	return runAgainNote(apps)
}

// answerNotes says, for a question's row, that one of its options was
// recorded since it was asked; nil when the decisions can't be read. An
// answer from before the question was asked again doesn't count.
func (s *Server) answerNotes(ctx context.Context, repo string) func(stuckLine) string {
	list, err := s.RepoDecisions(ctx, repo, decisionsShown)
	if err != nil {
		s.Log.Warn("today: reading the decisions", "repo", repo, "err", err)
		return nil
	}
	_, shown := s.shownLabel(repo)
	return func(l stuckLine) string {
		issue, err := strconv.Atoi(strings.TrimPrefix(l.Ref, "#"))
		if err != nil || l.Kind != stuck.NeedsAnswer {
			return ""
		}
		if slices.ContainsFunc(list, func(d decisions.Decision) bool {
			return d.Struck == nil && d.Issue == issue && !d.When.Before(l.Since) && slices.Contains(l.Options, d.Text)
		}) {
			return answerRecorded(shown)
		}
		return ""
	}
}
