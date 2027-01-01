package web

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/mergerule"
)

// waitsForReviewer is a head of pull request 42 whose rule waits for a
// reviewer agent's approval, tests passed.
func reviewerWaitAnswer() mergeAnswer {
	return mergeAnswer{Repo: "acme/app", PR: 42, Head: "abc123", Checked: time.Now(), CI: "passing",
		Decision: mergerule.Decision{Outcome: mergerule.Outcome{Kind: mergerule.ReviewerAgent}, Needs: "a reviewer agent's approval"}}
}

// #1806: while a reviewer run holds the head (a start made for it, or a
// run handed it), the check says a reviewer agent is reading it instead of
// asking for one; a hand-out of another head or pull request doesn't
// count.
func TestCheckSaysReviewerIsReading(t *testing.T) {
	t.Parallel()
	app, _ := checkSite(t, "", "")
	ans := reviewerWaitAnswer()
	if run := app.checkRun(ans); strings.Contains(run.Output.Title, "reviewing it") {
		t.Fatalf("nobody reads it yet: %q", run.Output.Title)
	}
	now := app.Now()
	app.Events.Add(dispatch.HandoutEvent("acme/app", dispatch.Handout{PR: 42, Head: "def456", StartID: "s-00000000a0", At: now}))
	app.Events.Add(dispatch.HandoutEvent("acme/app", dispatch.Handout{PR: 41, Head: "abc123", StartID: "s-00000000a2", At: now}))
	if run := app.checkRun(ans); strings.Contains(run.Output.Title, "reviewing it") {
		t.Fatalf("another head's hand-out counted: %q", run.Output.Title)
	}
	app.Events.Add(dispatch.HandoutEvent("acme/app", dispatch.Handout{PR: 42, Head: "abc123", StartID: "s-00000000a1", At: now}))
	run := app.checkRun(ans)
	if run.Output.Title != "Waiting: a reviewer agent is reviewing it" || run.Status != "in_progress" || !strings.Contains(run.Output.Summary, "A reviewer agent is reading it.") {
		t.Fatalf("reading: %q %s %q", run.Output.Title, run.Status, run.Output.Summary)
	}
}

// queuedCheck says whether pull request pr of repo waits in the check
// queue.
func queuedCheck(app *Server, repo string, pr int) bool {
	q := app.queue()
	q.mu.Lock()
	defer q.mu.Unlock()
	_, ok := q.due[checkKey(repo, pr)]
	return ok
}

// #1806: a reviewer start's run calling in writes its pull request's check
// again, so the check says it is being read; a builder's start doesn't.
func TestReviewerStartQueuesItsCheck(t *testing.T) {
	t.Parallel()
	app, _ := checkSite(t, "", "")
	app.CheckDelay = time.Hour // queued, never run while the test looks
	withReviewerKey(t, app, "octo", 1)
	startInfoAs(t, app, "s-00000000b1")
	if queuedCheck(app, "acme/app", 42) {
		t.Fatal("a builder's start queued pull request 42's check")
	}
	startInfoAs(t, app, "s-00000000a1")
	if !queuedCheck(app, "acme/app", 42) {
		t.Fatal("the reviewer start didn't queue its pull request's check")
	}
}

// #1806: adding a reviewer that can start writes the repository's checks
// again (those asking a person to start one), which first drops the kept
// decisions; a builder, or a paused reviewer, changes nothing.
func TestReviewerAddedRewritesChecks(t *testing.T) {
	t.Parallel()
	app, _, _ := launcherServer(t)
	ctx := context.Background()
	for _, c := range []struct {
		l    launcher.Launcher
		want bool
	}{
		{launcher.Launcher{ID: "l-b", Repo: "acme/app", Role: launcher.RoleBuilder}, false},
		{launcher.Launcher{ID: "l-p", Repo: "acme/app", Role: launcher.RoleReviewer, Paused: true}, false},
		{launcher.Launcher{ID: "l-r", Repo: "acme/app", Role: launcher.RoleReviewer}, true},
	} {
		app.keepAnswer(reviewerWaitAnswer())
		if err := app.addNewLauncher(ctx, &c.l, "s3cret-value"); err != nil {
			t.Fatalf("%s: %v", c.l.ID, err)
		}
		_, _, kept := app.keptDecision("acme/app", 42)
		if dropped := !kept; dropped != c.want {
			t.Errorf("%s: checks written again %v, want %v", c.l.ID, dropped, c.want)
		}
	}
}
