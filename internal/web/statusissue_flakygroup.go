package web

import (
	"context"
	"strings"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/route"
)

// writeFlakyGroup writes the one issue for a job whose tests failed together
// (route.FlakyTogether or more in one event): it opens it the first time,
// and after that comments on it at most once a day, a closed one opening
// again with a comment (as writeFlakyIssue). A test that has its own open
// issue is not listed again. It only writes issues: it never quarantines a
// test, so a grouped issue makes no failure on main count as fine, and a
// name read from a log still never is quarantined. Names have gone through
// route.SafeFlakyName.
func (s *Server) writeFlakyGroup(ctx context.Context, w route.FlakyIssues, repo, owner, name string, tests []string, detail, run string, own bool) {
	_, job, _ := events.ParseFlaky(detail)
	title := route.FlakyGroupTitle(job, tests)
	defer s.statusIssue.lock(repo)()
	fail := func(err error) {
		if r := route.WriteRefusal(err); r != nil {
			s.statusIssue.flakyRefused(repo, s.Now())
			s.Log.Info("flaky tests: the code host refused to write the issue, so Stuck now only (Mergepace needs Issues: write, and issues turned on)", "repo", repo, "why", r)
		} else {
			s.Log.Warn("flaky tests: couldn't write the issue; the next flaky event tries again", "repo", repo, "err", err)
		}
	}
	if !s.statusIssue.flakyAllow(repo, s.Now(), false) {
		return
	}
	num, open, err := w.FindTitledIssue(ctx, owner, name, title)
	if err != nil {
		fail(err)
		return
	}
	if num == 0 {
		rest, total, err := s.flakyGroupRest(ctx, w, owner, name, tests)
		if err != nil {
			fail(err)
			return
		}
		if len(rest) == 0 {
			return
		}
		if !s.statusIssue.flakyAllow(repo, s.Now(), true) {
			return
		}
		body := route.FlakyGroupBody(job, rest, total, detail, run)
		n, err := w.OpenIssue(ctx, owner, name, title, body, s.flakyIssueLabels(ctx, repo))
		if err != nil {
			fail(err)
			return
		}
		s.Log.Info("flaky tests: opened one issue for the tests that failed together", "repo", repo, "issue", n)
		s.approveFlaky(ctx, repo, n, body, own)
		return
	}
	reopen := false
	if closer, ok := w.(route.FlakyCloser); ok && !open {
		if err := closer.ReopenIssue(ctx, owner, name, num); err != nil {
			fail(err)
			return
		}
		reopen = true
	} else {
		recent, err := w.ActiveSince(ctx, owner, name, num, s.Now().Add(-route.FlakyCommentEvery))
		if err != nil {
			fail(err)
			return
		}
		if recent {
			return
		}
	}
	rest, total, err := s.flakyGroupRest(ctx, w, owner, name, tests)
	if err != nil {
		fail(err)
		return
	}
	if len(rest) == 0 && !reopen {
		return // every test has its own issue
	}
	comment := route.FlakyGroupComment(job, rest, total, detail, run)
	if reopen {
		comment = "Mergepace opened this issue again: these tests are flaky again. " + comment
	}
	if err := w.AddComment(ctx, owner, name, num, comment); err != nil {
		fail(err)
	}
}

// flakyGroupRest is the tests a grouped issue lists: those without their own
// open issue, at most route.FlakyGroupListMax, and how many that is in all.
// Each look for an own issue is a search on the code host, so only the first
// flakyUnitsPerEvent tests are looked up (as one event of single tests does):
// the rest are listed as they are.
func (s *Server) flakyGroupRest(ctx context.Context, w route.FlakyIssues, owner, name string, tests []string) (rest []string, total int, err error) {
	skipped := 0
	for i, t := range tests {
		if i < flakyUnitsPerEvent {
			n, open, err := w.FindTitledIssue(ctx, owner, name, route.FlakyIssueTitle(t))
			if err != nil {
				return nil, 0, err
			}
			if n != 0 && open {
				skipped++
				continue
			}
		}
		if len(rest) < route.FlakyGroupListMax {
			rest = append(rest, t)
		}
	}
	return rest, len(tests) - skipped, nil
}

// flakyIssueLabels is the repository's task label as the code host spells
// it, when it exists (Mergepace never creates it here), else none.
func (s *Server) flakyIssueLabels(ctx context.Context, repo string) []string {
	cfg, err := s.repoConfigSaved(ctx, repo)
	if err != nil || cfg.Tasks.Label == "" {
		return nil
	}
	have, ok := s.pickerLabels(ctx, repo)
	if !ok {
		return nil
	}
	for _, l := range have {
		if strings.EqualFold(l, cfg.Tasks.Label) {
			return []string{l}
		}
	}
	return nil
}
