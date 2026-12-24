package web

import (
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/mergerule"
)

// #6458: a green agent pull request that waits only for its checks counts
// as a builder needed in the agent plan, from the kept decision alone.
func TestPlanChecksWaiting(t *testing.T) {
	t.Parallel()
	app, _ := boardServer(t)
	waits := "Waiting for the agent to report the checks it ran on this commit (report_checks): these rules need agent checks to pass."
	pull := func(n int, head, login string) github.PullRequest {
		var p github.PullRequest
		p.Number, p.Head.SHA, p.User.Login = n, head, login
		p.Head.Repo, p.Base.Repo = &github.Repo{FullName: "acme/app"}, &github.Repo{FullName: "acme/app"}
		return p
	}
	keep := func(n int, head, needs string) {
		app.keepAnswer(mergeAnswer{Repo: "acme/app", PR: n, Head: head, Checked: time.Now(), CI: "passing",
			Decision: mergerule.Decision{Outcome: mergerule.Outcome{Kind: mergerule.AgentMerges}, Needs: needs, ChecksOnly: true}})
	}
	keep(2, "aaa", waits)
	keep(3, "bbb", waits)                                      // its head moved since: not counted
	keep(4, "ccc", "Waiting for 1 reviewer agent to approve.") // waits for a review, not checks
	keep(5, "ddd", waits)                                      // a person's pull request
	open := []github.PullRequest{pull(2, "aaa", "agent[bot]"), pull(3, "new", "agent[bot]"), pull(4, "ccc", "agent[bot]"), pull(5, "ddd", "octo")}
	if got := app.planChecksWaiting(t.Context(), "acme/app", neutral(open)); got != 1 {
		t.Fatalf("planChecksWaiting = %d, want 1 (#2 only)", got)
	}
}
