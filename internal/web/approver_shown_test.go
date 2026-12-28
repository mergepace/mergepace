package web

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/helperuse"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/recovery"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/store"
)

// oneRound is a TaskRoundStore where every task had one review round.
type oneRound struct{ TaskRoundStore }

func (oneRound) TaskRounds(_ context.Context, _ string, tasks []string) (map[string]store.TaskRoundState, error) {
	out := map[string]store.TaskRoundState{}
	for _, t := range tasks {
		out[t] = store.TaskRoundState{Task: t, Rounds: 1}
	}
	return out, nil
}

// approverSite is a server with pull request 20 (for task #12) waiting for
// a person at head h, and asker as the hosted helper.
func approverSite(t *testing.T, asker *fakeAsker, use string) *Server {
	t.Helper()
	s := overviewServer(t)
	s.Router = &route.Router{ConfigFor: func(string) (config.Config, error) {
		return config.Config{Recovery: config.Recovery{Helper: string(recovery.HelperHosted)}, HelperUses: config.HelperUses{ApproverSummary: use}}, nil
	}}
	s.Recovery = Recovery{Store: &fakeRecoveryStore{}, Hosted: asker, Uses: helperuse.Keeper{Store: &helperuse.Memory{}}}
	s.TaskRounds = oneRound{}
	return s
}

func approverOverview(t *testing.T, s *Server, head string) overview {
	t.Helper()
	f := mergerule.Facts{CI: mergerule.Passing, CIState: "passing", Files: []string{"migrations/7.sql"}, Lines: 12, Added: 10, Task: "#12",
		AgentChecks: []mergerule.AgentCheck{{Name: "lint", Passed: true}, {Name: "e2e", Skipped: true}}}
	seedDecision(s, 20, f, mergerule.Decision{Outcome: mergerule.Outcome{Kind: mergerule.People, People: 1}}, nil)
	seedDecision(s, 21, f, mergerule.Decision{Outcome: mergerule.Outcome{Kind: mergerule.ReviewerAgent}}, nil)
	s.mu.Lock()
	for _, e := range s.merges {
		e.ans.Head = head
	}
	s.mu.Unlock()
	o := s.overviewOf(context.Background(), overviewRepo, neutral([]github.PullRequest{pull(20, "SECRET TITLE"), pull(21, "other")}), false, nil)
	s.waitBackground()
	return o
}

// A pull request that waits for a person gets the helper's lines, made in
// the background once per head from the kept decision (no title), read back
// by another copy, and shown escaped on its Needs-you row; one that waits
// for a reviewer agent gets none (#161).
func TestApproverSummaryShownToThePerson(t *testing.T) {
	t.Parallel()
	asker := &fakeAsker{answer: "It changes a <b>migration</b>.\nTests pass."}
	s := approverSite(t, asker, "")
	if o := approverOverview(t, s, "h1"); len(o.ForYou) != 1 || o.ForYou[0].Summary != nil {
		t.Fatalf("the first read waited for the helper: %+v", o.ForYou)
	}
	if len(asker.asked) != 1 {
		t.Fatalf("asked %d times", len(asker.asked))
	}
	for _, want := range []string{"Pull request #20", "1 files, 10 lines added, 2 lines deleted", "- migrations/7.sql\n", "- CI: passed\n", "- lint: passed\n", "2 passed, 0 failed", "Review rounds: 1"} {
		if !strings.Contains(asker.asked[0], want) {
			t.Errorf("the case lacks %q:\n%s", want, asker.asked[0])
		}
	}
	if strings.Contains(asker.asked[0], "SECRET") || strings.Contains(asker.asked[0], "e2e") {
		t.Errorf("the case holds the title or a check that didn't run:\n%s", asker.asked[0])
	}

	s.recoveryMem = nil // another copy, the same database
	approverOverview(t, s, "h1")
	o := approverOverview(t, s, "h1")
	sum := o.ForYou[0].Summary
	if sum == nil || sum.Label() != "Suggested by the test model" || len(sum.Lines) != 2 || len(asker.asked) != 1 {
		t.Fatalf("read back %+v, asked %d times", sum, len(asker.asked))
	}
	row := liveData{Repo: overviewRepo}.pullNeedRow(o.ForYou[0])
	if row.Fold == nil || row.Fold.Summary != "What to look at · Suggested by the test model" ||
		row.Fold.Extra != "<ul><li>It changes a &lt;b&gt;migration&lt;/b&gt;.</li><li>Tests pass.</li></ul>" {
		t.Fatalf("the row's fold: %+v", row.Fold)
	}
	if row.Action == nil || row.Action.Label != "Approve on GitHub ↗" {
		t.Fatalf("the summary changed the row's action: %+v", row.Action)
	}

	if o := approverOverview(t, s, "h2"); o.ForYou[0].Summary != nil || len(asker.asked) != 2 {
		t.Fatalf("a new push shows the old lines, or wasn't asked about: %+v, %d", o.ForYou[0].Summary, len(asker.asked))
	}
}

// Switched off, or with nowhere to keep it, nothing is asked.
func TestApproverSummaryOffAsksNothing(t *testing.T) {
	t.Parallel()
	asker := &fakeAsker{answer: "Small."}
	approverOverview(t, approverSite(t, asker, "off"), "h1")
	s := approverSite(t, asker, "")
	s.Recovery.Uses = helperuse.Keeper{}
	approverOverview(t, s, "h1")
	if len(asker.asked) != 0 {
		t.Fatalf("asked %d times", len(asker.asked))
	}
}

// The task page shows the same lines in the card that asks for the person.
func TestApproverSummaryOnTheTaskPage(t *testing.T) {
	t.Parallel()
	srv, app, _, browser := signedInMergeSite(t)
	app.Why = fakeWhy{}
	p := overviewPull{Number: 7, Title: "A change", Link: "https://github.com/acme/app/pull/7", Phase: "review_people", State: "Needs a person", People: 1, Needs: "needs 1 person",
		Summary: &ApproverSummary{Lines: []string{"It changes CI."}, By: "the test model"}}
	seedCards(app, liveData{Repo: "acme/app", Over: overview{Pulls: []overviewPull{p}, ForYou: []overviewPull{p}}})
	code, body := whyPage(t, browser, srv.URL, "/r/acme/app/pr/7")
	if code != http.StatusOK {
		t.Fatalf("code %d", code)
	}
	inOrder(t, body, "Needs 1 person.", `<details class="ui-fold"><summary>What to look at · Suggested by the test model</summary><ul><li>It changes CI.</li></ul></details>`, "Approve on GitHub")
}

// A pull request's page names who may approve it, but not who opened it, with
// a button to the pull request on its code host.
func TestPullPageNamesWhoMayApprove(t *testing.T) {
	t.Parallel()
	srv, app, _, browser := signedInMergeSite(t)
	app.Why = fakeWhy{}
	app.approversFn = func(context.Context, string, string) ([]string, error) {
		return []string{"ana", "octo-opener", "bo"}, nil
	}
	app.approverLogins(context.Background(), "acme/app", nil)
	p := overviewPull{Number: 7, Title: "A change", Link: "https://github.com/acme/app/pull/7", Phase: "review_agent", State: "Waiting for the reviewer", Opener: "octo-opener"}
	seedCards(app, liveData{Repo: "acme/app", Over: overview{Pulls: []overviewPull{p}}})
	_, body := whyPage(t, browser, srv.URL, "/r/acme/app/pr/7")
	inOrder(t, body, "It needs an approval.", "A reviewer agent, ana or bo can approve it.", `href="https://github.com/acme/app/pull/7"`, "Approve on GitHub")
	if strings.Contains(strings.ToLower(body), "waiting for the reviewer") {
		i := strings.Index(strings.ToLower(body), "waiting for the reviewer")
		t.Errorf("it still says it waits for the reviewer: %s", body[max(i-200, 0):i+60])
	}
}
