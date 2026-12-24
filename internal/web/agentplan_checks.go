package web

import (
	"context"

	"github.com/mergepace/mergepace/internal/github"
)

// planChecksWaiting counts the agents' pull requests in open whose tests
// pass on their head and that wait only for an agent to report the checks
// (checksNotReported), from the kept merge decisions alone: no read of the
// git host (#6458). The agent plan counts each as a builder needed, so it
// never says "nothing to build" while one waits. At most dispatchMaxPulls
// are looked at, as the dispatcher does.
func (s *Server) planChecksWaiting(ctx context.Context, repo string, open []github.PullRequest) int {
	cfg, err := s.Router.ConfigOf(repo)
	if err != nil {
		return 0 // no settings to tell agents' pull requests by
	}
	n, looked := 0, 0
	for _, p := range open {
		if looked == dispatchMaxPulls {
			break
		}
		if p.Draft || p.FromFork() || p.Head.SHA == "" {
			continue
		}
		looked++
		// The kept decision first: whose pull request it is is asked only
		// of one that waits for its checks.
		ans, _, ok := s.keptDecision(repo, p.Number)
		if ok && ans.Head == p.Head.SHA && !ans.Draft && ans.testsPass() && checksNotReported(ans) && s.agentPull(ctx, repo, p, cfg) {
			n++
		}
	}
	return n
}
