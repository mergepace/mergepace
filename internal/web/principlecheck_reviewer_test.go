package web

import (
	"context"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/principles"
)

// reviewerBlocks: a Block-merge and a Warn principle the reviewer checks.
func reviewerBlocks() []agentrules.Block {
	return []agentrules.Block{
		{Title: "Clean code", Text: "Clear names.", Principle: agentrules.Principle{ID: "p1", CheckedBy: agentrules.ByReviewer, WhenFails: agentrules.BlockMerge}},
		{Title: "Docs in step", Text: "No doc left wrong.", Principle: agentrules.Principle{ID: "p2", CheckedBy: agentrules.ByReviewer, WhenFails: agentrules.Warn}},
	}
}

// reviewerReport is checkPrinciples on #42 with comments.
func reviewerReport(t *testing.T, app *Server, h *prHost, comments string) principleReport {
	t.Helper()
	h.mu.Lock()
	h.comments = comments
	h.mu.Unlock()
	app.forgetMerge("acme/app")
	ans, err := app.decideMerge(context.Background(), "acme/app", 42)
	if err != nil {
		t.Fatal(err)
	}
	rep, err := app.checkPrinciples(context.Background(), ans)
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

func outcomes(rep principleReport) string {
	var out []string
	for _, l := range rep.Lines {
		out = append(out, l.Rule.ID+"="+string(l.Result.Outcome))
	}
	return strings.Join(out, " ")
}

// A review answers the principles it checks in its verdict comment, one
// line each. They count only from a verdict on the head by an account
// whose verdict counts: a pass, a fail, one left unanswered once another is
// answered, the pull request's author, an account without write access, an
// edited comment and a verdict on an older head all read as the design
// says.
func TestReviewerPrincipleLines(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		comments, want string
		holds          bool
	}{
		"no review":        {`[]`, "repo:p1=waiting_for_review repo:p2=waiting_for_review", true},
		"answers none":     {`[{"body":"Review on abc123: Approve","user":{"login":"rev"}}]`, "repo:p1=waiting_for_review repo:p2=waiting_for_review", true},
		"pass":             {`[{"body":"Review on abc123: Approve\nPrinciple repo:p1: Pass\nPrinciple repo:p2: Pass","user":{"login":"rev"}}]`, "repo:p1=pass repo:p2=pass", false},
		"fail":             {`[{"body":"Review on abc123: Request changes\nPrinciple repo:p1: Fail: dead code in web/app.go\nPrinciple repo:p2: Pass","user":{"login":"rev"}}]`, "repo:p1=fail repo:p2=pass", true},
		"warn fails":       {`[{"body":"Review on abc123: Approve\nPrinciple repo:p1: Pass\nPrinciple repo:p2: Fail: docs/x.md is wrong","user":{"login":"rev"}}]`, "repo:p1=pass repo:p2=fail", false},
		"unanswered":       {`[{"body":"Review on abc123: Approve\nPrinciple repo:p2: Pass","user":{"login":"rev"}}]`, "repo:p1=fail repo:p2=pass", true},
		"one fails":        {`[{"body":"Review on abc123: Approve\nPrinciple repo:p1: Pass\nPrinciple repo:p2: Pass","user":{"login":"rev"}},{"body":"Review on abc123: Approve\nPrinciple repo:p1: Fail\nPrinciple repo:p2: Pass","user":{"login":"lead"}}]`, "repo:p1=fail repo:p2=pass", true},
		"author":           {`[{"body":"Review on abc123: Approve\nPrinciple repo:p1: Pass\nPrinciple repo:p2: Pass","user":{"login":"octo"}}]`, "repo:p1=waiting_for_review repo:p2=waiting_for_review", true},
		"outsider":         {`[{"body":"Review on abc123: Approve\nPrinciple repo:p1: Pass\nPrinciple repo:p2: Pass","user":{"login":"rev"},"author_association":"NONE"}]`, "repo:p1=waiting_for_review repo:p2=waiting_for_review", true},
		"edited":           {`[{"body":"Review on abc123: Approve\nPrinciple repo:p1: Pass\nPrinciple repo:p2: Pass","user":{"login":"rev"},"created_at":"2026-10-31T10:00:00Z","updated_at":"2026-10-31T10:05:00Z"}]`, "repo:p1=waiting_for_review repo:p2=waiting_for_review", true},
		"older head":       {`[{"body":"Review on old999: Approve\nPrinciple repo:p1: Pass\nPrinciple repo:p2: Pass","user":{"login":"rev"}}]`, "repo:p1=waiting_for_review repo:p2=waiting_for_review", true},
		"no verdict":       {`[{"body":"Principle repo:p1: Pass\nPrinciple repo:p2: Pass","user":{"login":"rev"}}]`, "repo:p1=waiting_for_review repo:p2=waiting_for_review", true},
		"in a code block":  {"[{\"body\":\"Review on abc123: Approve\\n```\\nPrinciple repo:p1: Pass\\n```\\nPrinciple repo:p2: Pass\",\"user\":{\"login\":\"rev\"}}]", "repo:p1=fail repo:p2=pass", true},
		"pass then fail":   {`[{"body":"Review on abc123: Approve\nPrinciple repo:p1: Pass\nPrinciple repo:p1: Fail: on second look\nPrinciple repo:p2: Pass","user":{"login":"rev"}}]`, "repo:p1=fail repo:p2=pass", true},
		"other ids ignore": {`[{"body":"Review on abc123: Approve\nPrinciple repo:p9: Pass","user":{"login":"rev"}}]`, "repo:p1=waiting_for_review repo:p2=waiting_for_review", true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			app, h, _, _, _ := principleSite(t, reviewerBlocks())
			rep := reviewerReport(t, app, h, c.comments)
			if got := outcomes(rep); got != c.want || rep.holds() != c.holds {
				t.Fatalf("got %s (holds %v), want %s (holds %v)", got, rep.holds(), c.want, c.holds)
			}
		})
	}
}

// A newer head starts again: answers on the earlier head don't count for
// it.
func TestReviewerPrinciplesNewerHead(t *testing.T) {
	t.Parallel()
	app, h, _, _, _ := principleSite(t, reviewerBlocks())
	pass := `[{"body":"Review on abc123: Approve\nPrinciple repo:p1: Pass\nPrinciple repo:p2: Pass","user":{"login":"rev"}}]`
	ans, err := app.decideMerge(context.Background(), "acme/app", 42)
	if err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	h.comments = pass
	h.mu.Unlock()
	if rep, err := app.checkPrinciples(context.Background(), ans); err != nil || outcomes(rep) != "repo:p1=pass repo:p2=pass" {
		t.Fatalf("on abc123: %s %v", outcomes(rep), err)
	}
	ans.Head = "def456"
	if rep, err := app.checkPrinciples(context.Background(), ans); err != nil || outcomes(rep) != "repo:p1=waiting_for_review repo:p2=waiting_for_review" {
		t.Fatalf("on a newer head: %s %v", outcomes(rep), err)
	}
}

// On the check: a reviewer's failing Block-merge principle makes it a
// failure, with the reason shown as outside text (in a code span, one
// line); a failing Warn only adds its line.
func TestReviewerPrinciplesOnTheCheck(t *testing.T) {
	t.Parallel()
	app, h, _, sums, _ := principleSite(t, reviewerBlocks())
	h.mu.Lock()
	h.comments = `[{"body":"Review on abc123: Request changes\nPrinciple repo:p1: Fail: dead ` + "`code`" + ` @someone\nPrinciple repo:p2: Fail","user":{"login":"rev"}}]`
	h.mu.Unlock()
	run42(t, app)
	if got := lastOf(t, posted(h)); got != "POST completed failure Blocked: fails “Clean code”" {
		t.Fatalf("posted %q", got)
	}
	sum := lastOf(t, sums())
	for _, want := range []string{
		"- ✗ Clean code: the review by rev fails it: `dead 'code' @someone`",
		"- ⚠ Docs in step: the review by rev fails it",
	} {
		if !strings.Contains(sum, want) {
			t.Errorf("summary misses %q:\n%s", want, sum)
		}
	}
}

// A rule check and a review together: a principle checked both ways fails
// if either fails.
func TestJoinResults(t *testing.T) {
	t.Parallel()
	both := agentrules.Rule{Principle: agentrules.Principle{ID: "repo:p1", CheckedBy: agentrules.ByBoth, WhenFails: agentrules.BlockMerge}}
	rule := func(o principles.Outcome) []principleResult {
		return []principleResult{{Rule: both, Result: principles.Result{Outcome: o}}}
	}
	review := func(o principles.Outcome) map[string]principles.Result {
		return map[string]principles.Result{"repo:p1": {Outcome: o}}
	}
	for _, c := range []struct {
		rule   principles.Outcome
		review map[string]principles.Result
		want   principles.Outcome
	}{
		{principles.Pass, review(principles.Pass), principles.Pass},
		{principles.Fail, review(principles.Pass), principles.Fail},
		{principles.Pass, review(principles.Fail), principles.Fail},
		{principles.Pass, nil, waitingForReview},
		{principles.Fail, nil, principles.Fail},
		{principles.NotTouched, review(principles.NotTouched), principles.NotTouched},
		{principles.NotTouched, review(principles.Pass), principles.Pass},
		{principles.AskReviewer, nil, waitingForReview},
		{principles.AskReviewer, review(principles.NotTouched), waitingForReview},
		{principles.AskReviewer, review(principles.Pass), principles.Pass},
		{principles.AskReviewer, review(principles.Fail), principles.Fail},
	} {
		if got, _ := joinResults(both, rule(c.rule), c.review); got.Outcome != c.want {
			t.Errorf("rule %s, review %v: %s, want %s", c.rule, c.review, got.Outcome, c.want)
		}
	}
	// A rule-checked part missing from the results fails (fail closed).
	if got, _ := joinResults(both, nil, review(principles.Pass)); got.Outcome != principles.Fail {
		t.Errorf("missing rule result: %s", got.Outcome)
	}
}

// On a public repository a comment's lines for organization and project
// principles are ignored: they stay waiting (approve_pr answers them),
// while the repository's own count. A principle whose applies to matches
// no changed file isn't asked about.
func TestReviewerPrinciplesPublicAndNotTouched(t *testing.T) {
	t.Parallel()
	app, h, _, _, _ := principleSite(t, nil)
	h.mu.Lock()
	h.comments = `[{"body":"Review on abc123: Approve\nPrinciple org:p1: Pass\nPrinciple repo:p1: Pass","user":{"login":"rev"}}]`
	h.mu.Unlock()
	ans, err := app.decideMerge(context.Background(), "acme/app", 42)
	if err != nil {
		t.Fatal(err)
	}
	org := agentrules.Rule{Title: "Org", Principle: agentrules.Principle{ID: "org:p1", CheckedBy: agentrules.ByReviewer, WhenFails: agentrules.BlockMerge},
		From: agentrules.From{Level: agentrules.LevelOrganization, Name: "acme"}}
	repo := agentrules.Rule{Title: "Repo", Principle: agentrules.Principle{ID: "repo:p1", CheckedBy: agentrules.ByReviewer, WhenFails: agentrules.Warn},
		From: agentrules.From{Level: agentrules.LevelRepository}}
	docs := agentrules.Rule{Title: "Docs", Principle: agentrules.Principle{ID: "repo:p2", CheckedBy: agentrules.ByReviewer, WhenFails: agentrules.BlockMerge, AppliesTo: []string{"docs/**"}},
		From: agentrules.From{Level: agentrules.LevelRepository}}
	got, err := app.reviewerResults(context.Background(), ans, []agentrules.Rule{org, repo, docs}, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, answered := got["org:p1"]; answered || got["repo:p1"].Outcome != principles.Pass || got["repo:p2"].Outcome != principles.NotTouched {
		t.Fatalf("public: %+v", got)
	}
	if got, _ := app.reviewerResults(context.Background(), ans, []agentrules.Rule{org, repo}, false); got["org:p1"].Outcome != principles.Pass {
		t.Fatalf("private: %+v", got)
	}
}
