package web

import (
	"context"

	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/route"
)

// startRuleOf is the dispatcher rule that made agent's start ("new_work",
// "merge", ...), read from the saved start, so every server copy says the
// same; "" when agent isn't a start or it can't be read (#6453). It goes
// into the start_empty event only if it is a plain code.
func (s *Server) startRuleOf(ctx context.Context, repo, agent string) string {
	_, id, ok := launcher.StartIDFromAgent(agent)
	if !ok || id == "" || s.Launch.Store == nil {
		return ""
	}
	st, found, err := s.readStart(ctx, repo, id)
	if err != nil || !found || !ruleRe.MatchString(st.Rule) {
		return ""
	}
	return st.Rule
}

// takeNewWorkFor answers a builder start's "then take new work" from the
// queue and the open pull request limit Mergepace already has (no read of
// the code host): false, with why (dispatch.NoNewWork...), when no free
// task fits tier or the limit is reached. A new_work start always takes
// work: the dispatcher decided it. What can't be read counts as "take": one
// call is cheaper than work left undone.
func (s *Server) takeNewWorkFor(ctx context.Context, st launcher.Start, tier string) (bool, string) {
	if st.Rule == string(dispatch.RuleNewWork) || s.Router == nil {
		return true, ""
	}
	status, err := s.Router.Status(ctx, st.Repo)
	if err != nil {
		return true, ""
	}
	q, err := s.Router.Queue(ctx, st.Repo)
	if err != nil {
		return true, ""
	}
	return takeNewWorkOf(status, q, tier)
}

// takeNewWorkOf is the take-new-work answer from the router's saved status
// and queue for a run of the given tier.
func takeNewWorkOf(status route.Status, q route.Queue, tier string) (bool, string) {
	held := false
	for _, l := range status.Leases {
		held = held || l.Task == dispatch.FixMainTask
	}
	return dispatch.TakeNewWork(dispatch.NewWorkFacts{
		OpenLimitReached: status.OpenPulls().Reached(),
		MainToFix:        status.MainRed && status.MainRunnerLost == nil && !status.MainDeployOnly && !held,
		FreeReady:        q.Ready,
		FreeTier:         q.FreeTier,
		Max:              dispatch.ParseTier(tier),
	})
}
