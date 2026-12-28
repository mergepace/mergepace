package web

import (
	"context"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/principles"
	"github.com/mergepace/mergepace/internal/settings"
)

// ruleOutcomes is each thing the merge rules can ask of a pull request.
var ruleOutcomes = map[string]mergerule.Outcome{
	"a person approves":  {Kind: mergerule.People, People: 1},
	"the builder merges": {Kind: mergerule.AgentMerges},
	"a reviewer agent":   {Kind: mergerule.ReviewerAgent},
}

// A pull request whose tests passed and that waits for an answer to a rule
// the reviewer checks is handed to a reviewer whatever the merge rules ask,
// once for the commit (#1520). Never a draft, one whose tests didn't pass or
// one from a fork.
func TestRuleHandsOutWhateverTheMergeRule(t *testing.T) {
	t.Parallel()
	for name, out := range ruleOutcomes {
		app, _ := handoutApp(t)
		ans := waitingAnswer(8, "bbb111")
		ans.Outcome, ans.rulesWait = out, true
		if !waitsForReviewer(ans) || !app.reviewWaits(ans) || reviewIsIn(ans) {
			t.Errorf("%s: doesn't wait for a reviewer", name)
		}
		if got := handOutAs(context.Background(), app, "octo/reviewer-s-00000000a1", false, ans); got == nil {
			t.Errorf("%s: not handed out", name)
		}
		// One reviewer for each commit: another run isn't given it too.
		handOutAs(context.Background(), app, "octo/reviewer-s-00000000a2", false, ans)
		if got := handouts(app); len(got) != 1 {
			t.Errorf("%s: handed out %d times: %+v", name, len(got), got)
		}
		for why, change := range map[string]func(*mergeAnswer){
			"a draft":       func(a *mergeAnswer) { a.Draft = true },
			"tests running": func(a *mergeAnswer) { a.CI = github.ChecksPending },
			"tests failed":  func(a *mergeAnswer) { a.CI = github.ChecksFailing },
			"answered":      func(a *mergeAnswer) { a.rulesWait, a.Allowed = false, true },
			"it comes from a fork": func(a *mergeAnswer) {
				a.fork, a.Allowed = true, true
				noteRulesWait(a, principleReport{Lines: []principleResult{{Rule: agentrules.Rule{Principle: agentrules.Principle{ID: "p1", WhenFails: agentrules.BlockMerge}}, Result: principles.Result{Outcome: waitingForReview}}}})
			},
		} {
			a := ans
			change(&a)
			if waitsForReviewer(a) {
				t.Errorf("%s, %s: waits for a reviewer", name, why)
			}
		}
	}
}

// kept42 is the decision the check last kept for #42.
func kept42(t *testing.T, app *Server) mergeAnswer {
	t.Helper()
	ans, _, ok := app.keptDecision("acme/app", 42)
	if !ok {
		t.Fatal("nothing kept for #42")
	}
	return ans
}

// The check notes that a rule waits for a reviewer until one answers it. The
// reviewer's approval answers the rule and is never a person's: a merge rule
// that asks for a person still does.
func TestRuleWaitsUntilAReviewerAnswers(t *testing.T) {
	t.Parallel()
	app, _, _, summaries, _ := principleSite(t, reviewerBlocks())
	app.AgentClaimed = func(context.Context, string, string) (bool, error) { return false, nil }
	run42(t, app)
	before := kept42(t, app)
	if !before.rulesWait || !waitsForReviewer(before) {
		t.Fatalf("the rule doesn't ask for a reviewer: %+v", before.Decision)
	}
	if got := lastOf(t, summaries()); !strings.Contains(got, "waiting for review") {
		t.Errorf("the check doesn't show the rule:\n%s", got)
	}
	// Read again after a restart, from what the check saved.
	again := before
	again.rulesWait = false
	if app.savedRulesWait(context.Background(), &again); !again.rulesWait {
		t.Error("the saved results don't say that the rule waits")
	}

	approveAnswering(t, app, "rev", 7, pass("repo:p1"), pass("repo:p2"))
	run42(t, app)
	after := kept42(t, app)
	if after.rulesWait {
		t.Error("an answered rule still waits for a reviewer")
	}
	if before.Outcome.Kind == mergerule.People && after.Allowed {
		t.Error("a reviewer agent's approval counted as a person's")
	}
}

// A rule that needs a person's approval too: the reviewer's answer leaves
// the person's approval to come.
func TestRuleAnswerIsNoPersonsApproval(t *testing.T) {
	t.Parallel()
	app, _, _, _, _ := principleSite(t, reviewerBlocks())
	app.AgentClaimed = func(context.Context, string, string) (bool, error) { return false, nil }
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) {
		st.Merge = &mergerule.Policy{Default: mergerule.Outcome{Kind: mergerule.People, People: 1}}
	}); err != nil {
		t.Fatal(err)
	}
	app.forgetMerge("acme/app")
	run42(t, app)
	if ans := kept42(t, app); ans.Outcome.Kind != mergerule.People || !waitsForReviewer(ans) {
		t.Fatalf("a rule that waits under “a person approves”: %+v", ans.Decision)
	}
	approveAnswering(t, app, "rev", 7, pass("repo:p1"), pass("repo:p2"))
	run42(t, app)
	if ans := kept42(t, app); ans.Allowed || ans.rulesWait || ans.Needs == "" || waitsForReviewer(ans) {
		t.Errorf("after the reviewer's answer: allowed %v, waits %v, needs %q", ans.Allowed, ans.rulesWait, ans.Needs)
	}
}

// A rule that only warns or advises starts nobody by itself.
func TestWarnRuleStartsNobody(t *testing.T) {
	t.Parallel()
	blocks := reviewerBlocks()
	blocks[0].Principle.WhenFails = agentrules.Advise
	app, _, _, _, _ := principleSite(t, blocks)
	run42(t, app)
	if ans := kept42(t, app); ans.rulesWait {
		t.Error("a rule that only warns or advises asks for a reviewer")
	}
}

// can_merge notes it too, so a reviewer that asks is handed the pull request.
func TestCanMergeNotesARuleThatWaits(t *testing.T) {
	t.Parallel()
	app, _, _, _, _ := principleSite(t, reviewerBlocks())
	ans, err := app.decideMerge(context.Background(), "acme/app", 42)
	if err != nil {
		t.Fatal(err)
	}
	if ans.rulesWait {
		t.Fatal("the merge rules alone don't know the rule's answers")
	}
	app.canMergePrinciples(context.Background(), &ans)
	if !ans.rulesWait {
		t.Error("can_merge doesn't note that a rule waits for a reviewer")
	}
}
