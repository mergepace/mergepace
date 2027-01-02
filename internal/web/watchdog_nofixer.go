package web

import (
	"context"
	"strings"
)

// noFixerUpdateMax is how many failing pull requests with no fixer coming
// one watchdog run brings up to date in a repository: a few at a time,
// like mainGreenUpdateMax.
const noFixerUpdateMax = 3

// updateNoFixer merges the base branch into each failing agent pull
// request nobody is coming to fix (invariant 6, noFixerLine): every builder
// rule 6 started for its head stopped without a fix. Often the failure
// isn't the pull request's own (a flaky test, a slow runner's time budget)
// or a file clash kept the builders from fixing it and has cleared since;
// then a run on the latest base passes or gets a builder that can fix it,
// where before the pull request waited for a person. The new head runs CI
// as usual and gets its own builder tries.
//
// The same call, head check and tries as updateMovedBranch, so each head
// is updated at most once (GitHub refuses a branch already up to date: one
// try), and the same opt-out as branch updates (branch_updates and
// branchUpdatesAllowed); settings that can't be read update nothing (fail
// closed). A pull request with changes asked on its head is left alone
// (changesAskedKept, #1996).
func (s *Server) updateNoFixer(ctx context.Context, repo string, pulls []watchdogPull) {
	if len(pulls) == 0 {
		return
	}
	cfg, err := s.repoConfigChecked(ctx, repo)
	if settingsStop(err) || !cfg.BranchUpdatesOn() || !s.branchUpdatesAllowed(repo) {
		return
	}
	owner, name, ok := strings.Cut(repo, "/")
	if !ok {
		return
	}
	tried := 0
	for _, p := range pulls {
		if tried >= noFixerUpdateMax || ctx.Err() != nil {
			return
		}
		if _, given := s.branchGivenUp(repo, p.pr, p.head); given {
			continue
		}
		if changesAskedKept(s, repo, p.pr, p.head) {
			continue // its builder fixes what was asked first (#1996)
		}
		tried++
		if s.updateMovedBranch(ctx, repo, owner, name, p.pr, p.head) {
			s.Log.Info("watchdog: brought a failing pull request with no fixer coming up to date", "repo", repo, "pr", p.pr, "head", p.head)
		}
	}
}
