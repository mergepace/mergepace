package web

// The questions waiting for an answer, as recovery reads them (#284). The
// dispatcher's runs read only the kept list (stuckLists, AskedSinceKept),
// never the task source, so a run on the dispatcher's pace makes no read
// of its own. The kept list follows events instead, and is never dropped
// by the clock:
//   - a delivery that may change it (the question label added or taken
//     off; an issue carrying it closed, reopened, deleted or transferred,
//     or commented on) reads it again at once;
//   - any other issues delivery, and a comment on an issue that is a
//     question or was one in the kept answer, reads it again when the kept
//     answer is a minute old or more (AskedDue), so a missed change is put
//     right by the repository's next issue activity. While the kept answer
//     is unread (none yet, or a source failed), a comment on any issue
//     does too, so a failing source is tried again as activity comes.
//     Pull request activity never reads, nor do comments on other issues
//     otherwise (#297): on a busy repository they made up to one read a
//     minute (one list and a few calls per question) for changes they
//     couldn't show.
//
// Each is webhook work under its own key, so in always mode a burst makes
// one read, plus at most one after it. In requests mode the work runs in
// each delivery's own batch, so a burst reads once per delivery (the reads
// ask with ETags, so an unchanged answer costs nothing), and the kept list
// is in this copy's memory: a delivery refreshes only the copy it reaches.
// An answer that changed runs the dispatcher, whose recovery then sees it.

import (
	"context"
	"slices"
	"strconv"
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
// after an issues or issue_comment delivery, when recovery reads them on
// this server (on, with a store). Only the payload's label names and
// issue number are read: never its text.
func (s *Server) noteAskedEvent(ctx context.Context, event, repo string, p *webhookPayload) {
	if event != "issues" && event != "issue_comment" {
		return
	}
	if s.Router == nil || s.Recovery.Store == nil || repo == "" || p.Issue == nil || p.Issue.Number <= 0 {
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
	if !askedChanges(event, p, label) {
		// Other activity on a question: read again only once the answer
		// is a minute old (askedFacts checks again when it runs).
		lists := questionsOf(s.Router)
		if askedConcerns(lists, event, repo, p, label) && lists.q.AskedDue(repo) {
			s.addHookWork(ctx, hookWork{Repo: repo, Key: "asked-due|" + strings.ToLower(repo), Kind: "asked", Facts: &askedFacts{IfDue: true}})
		}
		return
	}
	s.addHookWork(ctx, hookWork{Repo: repo, Key: "asked|" + strings.ToLower(repo), Kind: "asked", Again: true, Facts: &askedFacts{}})
}

// askedChanges says whether the delivery may change the questions waiting
// for an answer labelled label.
func askedChanges(event string, p *webhookPayload, label string) bool {
	if p.Issue.PullRequest != nil {
		return false
	}
	carries := slices.ContainsFunc(p.Issue.Labels, func(l webhookLabel) bool { return strings.EqualFold(l.Name, label) })
	switch {
	case event == "issues" && (p.Action == "labeled" || p.Action == "unlabeled"):
		return p.Label != nil && strings.EqualFold(p.Label.Name, label)
	case event == "issues":
		switch p.Action {
		case "closed", "reopened", "deleted", "transferred":
			return carries
		}
		return false
	}
	return event == "issue_comment" && p.fits(event) && carries
}

// askedConcerns says whether other activity may put right a missed change
// to the questions waiting for an answer: any issues delivery; a comment
// while the kept answer is unread (none yet, or a source failed: tried
// again); or a comment on an open issue carrying label, or on one in the
// kept answer. Never a pull request: they aren't listed. It reads
// nothing.
func askedConcerns(lists *plannerLists, event, repo string, p *webhookPayload, label string) bool {
	if p.Issue.PullRequest != nil {
		return false
	}
	if event == "issues" {
		return true // rare next to comments: a missed settle is put right
	}
	kept, unread := lists.AskedKept(repo)
	if unread {
		return true
	}
	ref := "#" + strconv.Itoa(p.Issue.Number)
	if slices.ContainsFunc(kept, func(q route.Question) bool { return q.Ref == ref }) {
		return true
	}
	return p.Issue.State != "closed" && slices.ContainsFunc(p.Issue.Labels, func(l webhookLabel) bool { return strings.EqualFold(l.Name, label) })
}

// askedFacts is a read of the questions waiting for an answer after a
// delivery (noteAskedEvent): it reads nothing but its repository. IfDue:
// only when the kept answer is a minute old or more by then.
type askedFacts struct {
	IfDue bool `json:"if_due,omitempty"`
}

func (f *askedFacts) run(ctx context.Context, s *Server, repo string) {
	if s.Router == nil {
		return
	}
	lists := questionsOf(s.Router)
	if f.IfDue && !lists.q.AskedDue(repo) {
		return
	}
	// Taken before any read under way ends, so the answer of a read that
	// started before this event counts as a change too.
	before, wasUnread := lists.AskedKept(repo)
	after, unread := lists.RefreshAsked(ctx, repo)
	if unread && len(after) == 0 || !wasUnread && sameAsked(before, after) {
		return
	}
	// Changed: the dispatcher's next run, now, sees it (recoveryNote).
	s.Launch.kickIfLaunchers(repo)
}

// sameAsked says whether two answers list the same questions since the
// same times, settled alike.
func sameAsked(a, b []route.Question) bool {
	return slices.EqualFunc(a, b, func(x, y route.Question) bool {
		return x.Ref == y.Ref && x.At.Equal(y.At) && x.Settled == y.Settled
	})
}
