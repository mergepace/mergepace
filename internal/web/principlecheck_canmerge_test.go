package web

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/principles"
	"github.com/mergepace/mergepace/internal/settings"
)

// can_merge carries the principles and applies them: a Block-merge
// principle waiting for review holds the merge, with what to do; a failing
// Warn shows but doesn't; Watch only only reports.
func TestCanMergePrinciples(t *testing.T) {
	t.Parallel()
	app, h, _, _, _ := principleSite(t, reviewerBlocks())
	ans, err := app.decideMerge(context.Background(), "acme/app", 42)
	if err != nil {
		t.Fatal(err)
	}
	ask := func(comments string) (mergeAnswer, principlesPart) {
		h.mu.Lock()
		h.comments = comments
		h.mu.Unlock()
		a := ans
		a.Decision.Allowed, a.MergeWith = true, "merge abc123"
		part := app.canMergePrinciples(context.Background(), &a)
		return a, part
	}
	a, part := ask(`[]`)
	if a.Allowed || a.MergeWith != "" || !strings.Contains(a.Why, "It doesn't merge until a review answers the principle Clean code") {
		t.Fatalf("waiting: allowed %v why %q", a.Allowed, a.Why)
	}
	if len(part.Principles) != 2 || part.Principles[0] != (principleOut{ID: "repo:p1", Title: "Clean code", From: "Rules from repository acme/app",
		CheckedBy: "reviewer", WhenFails: "block_merge", Result: "waiting_for_review"}) {
		t.Fatalf("principles %+v", part.Principles)
	}
	a, part = ask(`[{"body":"Review on abc123: Approve\nPrinciple repo:p1: Pass\nPrinciple repo:p2: Fail: docs/x.md","user":{"login":"rev"}}]`)
	if !a.Allowed || a.MergeWith == "" || part.Principles[1].Result != "fail" || part.Principles[1].Why != "the review by rev fails it: `docs/x.md`" {
		t.Fatalf("warn: allowed %v %+v", a.Allowed, part.Principles)
	}
	a, _ = ask(`[{"body":"Review on abc123: Approve\nPrinciple repo:p1: Fail: no\nPrinciple repo:p2: Pass","user":{"login":"rev"}}]`)
	if a.Allowed || !strings.Contains(a.Why, "It doesn't merge while the principle Clean code fails") {
		t.Fatalf("block merge: allowed %v why %q", a.Allowed, a.Why)
	}
	setModeForTest(t, app, "acme/app", settings.ModeWatch)
	if a, _ = ask(`[]`); !a.Allowed {
		t.Fatal("Watch only held the merge")
	}
}

// The API's can_merge answer has the principles field.
func TestCanMergeAPIPrinciples(t *testing.T) {
	t.Parallel()
	app, _, _, _, _ := principleSite(t, reviewerBlocks())
	srv := serveApp(t, app)
	code, out := canMerge(t, srv.URL, 42)
	list, _ := out["principles"].([]any)
	if code != http.StatusOK || len(list) != 2 || out["allowed"] == true {
		t.Fatalf("%d %v", code, out)
	}
	if p, _ := list[0].(map[string]any); p["id"] != "repo:p1" || p["result"] != "waiting_for_review" {
		t.Fatalf("first principle %v", list[0])
	}
}

// #4559: on a public repository, a caller with live code host write (a
// connector account, or the maker of the access key it calls with, by
// account ID) gets the ids and text of the organization's and project's
// principles in can_merge, and passes them through approve_pr; a reader,
// someone with no write, a key whose maker's account isn't known, a
// worker key, and a caller naming nobody (the shared API token, a grant)
// get only the count.
func TestCanMergeOrgPrinciplesForWriters(t *testing.T) {
	t.Parallel()
	app, h, _, _, _ := principleSite(t, nil)
	app.App = ghapp.New(99, testAppKey(t), app.GitHub.BaseURL) // access is checked through the GitHub App
	app.App.HTTP = app.GitHub.HTTP
	app.AgentClaimed = func(context.Context, string, string) (bool, error) { return false, nil }
	h.mu.Lock()
	h.octo = "read"
	h.mu.Unlock()
	org := agentrules.Rule{Title: "Org", Text: "Org text.", Principle: agentrules.Principle{ID: "org:p1", CheckedBy: agentrules.ByReviewer, WhenFails: agentrules.BlockMerge},
		From: agentrules.From{Level: agentrules.LevelOrganization, Name: "acme", Label: "Rules from organization acme"}}
	repo := agentrules.Rule{Title: "Repo", Principle: agentrules.Principle{ID: "repo:p1", CheckedBy: agentrules.ByRule, WhenFails: agentrules.Warn},
		From: agentrules.From{Level: agentrules.LevelRepository}}
	rep := principleReport{Public: true, Lines: []principleResult{
		{Rule: org, Result: principles.Result{Outcome: waitingForReview}},
		{Rule: repo, Result: principles.Result{Outcome: principles.Pass}},
	}}
	key := func(c agenttoken.Claims) context.Context {
		return context.WithValue(context.Background(), keyClaimsKey{}, c)
	}
	for name, c := range map[string]struct {
		ctx    context.Context
		writes bool
	}{
		"connector writer":   {ctx: connectorCtx("rev", 5), writes: true},
		"key of a writer":    {ctx: key(agenttoken.Claims{Repo: "acme/app", By: "rev", ID: 5}), writes: true},
		"connector reader":   {ctx: connectorCtx("octo", 1)},
		"no access":          {ctx: connectorCtx("rando", 3)},
		"another account":    {ctx: connectorCtx("rev", 6)},
		"key, maker unknown": {ctx: key(agenttoken.Claims{Repo: "acme/app", By: "rev"})},
		"worker key":         {ctx: key(agenttoken.Claims{Kind: agenttoken.KindWorker, By: "rev", ID: 5})},
		"names nobody":       {ctx: context.Background()},
	} {
		part, got, only := app.principlesFor(c.ctx, "acme/app", rep)
		why := principlesWhy(got, only)
		if !c.writes {
			if only || !got.Public || len(part.Principles) != 1 || part.Principles[0].ID != "repo:p1" ||
				len(part.PrinciplesCounted) != 1 || part.PrinciplesCounted[0] != "1 principle from organization acme: 0 pass, 0 fail, 1 waits for review" ||
				strings.Contains(why, "Org") {
				t.Fatalf("%s: %+v %q", name, part, why)
			}
			continue
		}
		if !only || got.Public || len(part.PrinciplesCounted) != 0 || len(part.Principles) != 2 ||
			part.Principles[0] != (principleOut{ID: "org:p1", Title: "Org", Text: "Org text.", From: "Rules from organization acme", CheckedBy: "reviewer",
				WhenFails: "block_merge", Result: "waiting_for_review", ApprovePROnly: true}) || part.Principles[1].Text != "" || part.Principles[1].ApprovePROnly {
			t.Fatalf("%s: %+v", name, part)
		}
		if !strings.Contains(why, "the principle Org: the reviewer answers it with approve_pr's principles") || strings.Contains(why, "verdict line") {
			t.Fatalf("%s: why %q", name, why)
		}
	}
	// The ids it was given pass through approve_pr.
	part, _, _ := app.principlesFor(connectorCtx("rev", 5), "acme/app", rep)
	approveAnswering(t, app, "rev", 7, pass(part.Principles[0].ID))
	ans, err := app.decideMerge(context.Background(), "acme/app", 42)
	if err != nil {
		t.Fatal(err)
	}
	res, err := app.reviewerResults(context.Background(), ans, []agentrules.Rule{org}, true)
	if err != nil || res["org:p1"].Outcome != principles.Pass {
		t.Fatalf("through approve_pr: %+v %v", res, err)
	}
}
