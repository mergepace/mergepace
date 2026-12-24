package web

import "github.com/mergepace/mergepace/internal/github"

// collectAfterText adds p's After lines to m (by number) when it has any.
// The lines are outside text: they only name the tasks it waits for
// (route.ParseAfter), and only for a pull request an agent the repository
// names wrote (listedAgentPull). The caller's loop is already bounded
// (dispatchMaxPulls), and a ref that can't be read counts as waiting.
func collectAfterText(m map[int]string, p github.PullRequest) map[int]string {
	if p.AfterText == "" {
		return m
	}
	if m == nil {
		m = map[int]string{}
	}
	m[p.Number] = p.AfterText
	return m
}
