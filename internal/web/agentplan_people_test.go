package web

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/mergerule"
)

// #4044: in the agent plan, as in the dispatcher, people's pull requests
// have their own cap: many of them never push an older agent pull request
// past it, and the plan counts the same pull requests the dispatcher does.
func TestPlanWaitingPeopleHaveTheirOwnCap(t *testing.T) {
	t.Parallel()

	app, _ := tokenServer(t)
	app.Config.Merge = mergerule.Policy{Default: mergerule.Outcome{Kind: mergerule.ReviewerAgent}}
	wants := func(pr int, head string) {
		app.keepAnswer(mergeAnswer{Repo: "acme/app", PR: pr, Head: head, CI: github.ChecksPassing, Checked: time.Now(),
			Decision: mergerule.Decision{Outcome: mergerule.Outcome{Kind: mergerule.ReviewerAgent, Reviewers: 1}, Needs: "Waiting for a review."}})
	}
	pull := func(n int, head, branch string) github.PullRequest {
		var p github.PullRequest
		p.Number, p.Head.SHA, p.Head.Ref, p.User.Login = n, head, branch, "octo"
		p.Base.Repo, p.Head.Repo = &github.Repo{FullName: "acme/app"}, &github.Repo{FullName: "acme/app"}
		return p
	}
	var open []github.PullRequest
	for i := 0; i < dispatchMaxPulls+5; i++ {
		n, head := 100+i, fmt.Sprintf("p%d", 100+i)
		wants(n, head)
		open = append(open, pull(n, head, fmt.Sprintf("people/%d", n)))
	}
	wants(1, "aaa")
	open = append(open, pull(1, "aaa", "claude/one")) // older than all of them
	got, _, _ := app.planWaiting(context.Background(), "acme/app", neutral(open), nil)
	if want := dispatchMaxPulls + 1; len(got) != want {
		t.Fatalf("waiting: %d, want %d (the people's cap and the older agent pull request)", len(got), want)
	}
}
