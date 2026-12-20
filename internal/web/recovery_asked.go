package web

// The questions waiting for an answer, as recovery reads them (#284). The
// dispatcher's runs read only the kept list (stuckLists, AskedSinceKept),
// never the task source, so a run on the dispatcher's pace makes no read
// of its own. The kept list follows events instead: a delivery that may
// change it (the question label added or taken off, a labelled issue
// closed or reopened, a comment on one) reads it again once, as webhook
// work, so bursts of comments make one read, and an answer that changed
// runs the dispatcher, whose recovery then sees it.

import (
	"context"
	"slices"
	"strings"

	"github.com/mergepace/mergepace/internal/recovery"
	"github.com/mergepace/mergepace/internal/route"
)

// RefreshAsked is route.Questions.RefreshAsked: the questions read again
// now, whatever the kept answer's age.
func (p *plannerLists) RefreshAsked(ctx context.Context, repo string) ([]route.Question, bool) {
	return p.q.RefreshAsked(ctx, repo)
}

// noteAskedEvent queues a read of repo's questions waiting for an answer
// when the delivery may have changed them, and recovery reads them on
// this server (on, with a store). Only the payload's label names and
// issue number are read: never its text.
func (s *Server) noteAskedEvent(ctx context.Context, event, repo string, p *webhookPayload) {
	if s.Router == nil || s.Recovery.Store == nil || repo == "" || p.Issue == nil || p.Issue.PullRequest != nil || p.Issue.Number <= 0 {
		return
	}
	cfg, err := s.Router.ConfigOf(repo)
	if err != nil || cfg.RecoveryMode() == string(recovery.ModeOff) {
		return // unreadable settings: a page's read still refreshes it
	}
	label := strings.TrimSpace(cfg.Tasks.QuestionLabel)
	if label == "" {
		return
	}
	carries := slices.ContainsFunc(p.Issue.Labels, func(l webhookLabel) bool { return strings.EqualFold(l.Name, label) })
	switch {
	case event == "issues" && (p.Action == "labeled" || p.Action == "unlabeled"):
		if p.Label == nil || !strings.EqualFold(p.Label.Name, label) {
			return
		}
	case event == "issues" && (p.Action == "closed" || p.Action == "reopened"):
		if !carries {
			return
		}
	case event == "issue_comment" && p.fits(event):
		if !carries {
			return
		}
	default:
		return
	}
	s.addHookWork(ctx, hookWork{Repo: repo, Key: "asked|" + strings.ToLower(repo), Kind: "asked", Again: true, Facts: &askedFacts{}})
}

// askedFacts is a read of the questions waiting for an answer after a
// delivery (noteAskedEvent): it reads nothing but its repository.
type askedFacts struct{}

func (*askedFacts) run(ctx context.Context, s *Server, repo string) {
	if s.Router == nil {
		return
	}
	lists := questionsOf(s.Router)
	before, wasUnread := lists.AskedKept(repo)
	after, unread := lists.RefreshAsked(ctx, repo)
	if unread || !wasUnread && sameAsked(before, after) {
		return
	}
	// Changed: the dispatcher's next run, now, sees it (recoveryNote).
	s.Launch.kickIfLaunchers(repo)
}

// sameAsked says whether two answers list the same questions since the
// same times.
func sameAsked(a, b []route.Question) bool {
	return slices.EqualFunc(a, b, func(x, y route.Question) bool { return x.Ref == y.Ref && x.At.Equal(y.At) })
}
