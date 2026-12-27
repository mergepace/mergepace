package web

import (
	"net/url"
	"testing"

	"github.com/mergepace/mergepace/internal/config"
)

// Each row of "Who does what" says when its agent runs, a job with a choice
// says the choice once it is on, and a panel says what the agent can't hold.
func TestAgentsSayWhenEachRuns(t *testing.T) {
	t.Parallel()
	j := newJobSite(t, builderAgent("l-a"))
	agentSeen(t, j.app, "octo/builder")
	_, page := get(t, j.c, j.srv.URL+"/r/acme/app/agents")
	has(t, page, "Before a merge. Read each change", "When a task is free.", "After a merge. Updates the docs", "When an outsider opens an issue.",
		"Weekly, or after a risky merge.", "After a deploy, or daily.")
	has(t, j.open("security"), "Use the Reviewers panel")
	has(t, j.open("docs"), "rule check for docs on Knowledge")
	lacks(t, j.open("reviewers"), "never holds a merge")

	j.save("security", url.Values{"security": {config.SecurityRiskyMerges}})
	_, page = get(t, j.c, j.srv.URL+"/r/acme/app/agents")
	has(t, page, "After a risky merge. Looks for security problems")
	lacks(t, page, "Weekly, or after a risky merge.")
}
