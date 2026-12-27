package web

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/approvals"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/message"
	"github.com/mergepace/mergepace/internal/reviewkinds"
	"github.com/mergepace/mergepace/internal/settings"
)

// kindKeySite is reviewerKeySite with the Database kind of reviewer in
// force for acme/app (needed unless advice), called by #42's file
// web/app.ts, and s-00000000e1 a Database reviewer start on #42's head
// abc123 through the same launcher as the general reviewer's s-00000000a1.
func kindKeySite(t *testing.T, advice bool) (*Server, *prHost, func(int) map[string]any) {
	t.Helper()
	srv, app, h := mergeSite(t)
	db := withReviewerKey(t, app, "octo", 1)
	db.mu.Lock()
	db.starts = append(db.starts, launcher.Start{ID: "s-00000000e1", Repo: "acme/app", LauncherID: "l-1", Role: launcher.RoleReviewer, Rule: "review_kind", Kind: "Database",
		PR: 42, Head: "abc123", At: time.Now().Add(-time.Minute), Result: launcher.ResultSent})
	db.mu.Unlock()
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) {
		st.Kinds = []reviewkinds.Kind{{Name: "Database", Files: []string{"web/**"}, Text: "Locks on large tables.", Size: reviewkinds.SizeStandard, Advice: advice}}
	}); err != nil {
		t.Fatal(err)
	}
	return app, h, func(pr int) map[string]any {
		t.Helper()
		app.forgetPR("acme/app", pr)
		_, out := canMerge(t, srv.URL, pr)
		return out
	}
}

// approveKindKey approves #42's head through start id's approval key, as
// its run does with approve_pr.
func approveKindKey(t *testing.T, app *Server, id string) (approvals.Approval, error) {
	t.Helper()
	key := startInfoAs(t, app, id).ApprovalKey
	if key == "" {
		t.Fatalf("start %s got no approval key", id)
	}
	return app.approveWithKey(connectorCtx("octo", 1), "octo/rev-"+id, key)
}

// A needed kind's run gets an approval key and approves; its approval
// carries the kind of its own start and counts for that kind only. The
// general reviewer's approval doesn't stand in for it: the pull request
// waits, and the check has a line for the kind, until the kind approves
// (#1234).
func TestNeededKindMustApprove(t *testing.T) {
	t.Parallel()
	app, _, can := kindKeySite(t, false)
	if _, err := approveKindKey(t, app, "s-00000000a1"); err != nil {
		t.Fatalf("general approval: %v", err)
	}
	out := can(42)
	if out["allowed"] != false || !strings.Contains(out["why"].(string), "It waits for the Database review") {
		t.Fatalf("with only the general approval: %v", out)
	}
	ans, err := app.decideMerge(context.Background(), "acme/app", 42)
	if err != nil {
		t.Fatal(err)
	}
	c := app.checkDraftOf(ans, false)
	if !hasFact(c.Message.Facts, '!', "Database: waiting for its review (1 of its files changed)") || c.Message.What != "waiting for the Database review" || c.Conclusion != "" {
		t.Fatalf("check while the kind waits: %+v", c)
	}

	a, err := approveKindKey(t, app, "s-00000000e1")
	if err != nil {
		t.Fatalf("the kind's approval: %v", err)
	}
	if a.Kind != "Database" {
		t.Fatalf("approval kind %q, want the start's Database", a.Kind)
	}
	if out := can(42); out["allowed"] != true {
		t.Fatalf("with both approvals: %v", out)
	}
	ans, err = app.decideMerge(context.Background(), "acme/app", 42)
	if err != nil {
		t.Fatal(err)
	}
	if c := app.checkDraftOf(ans, false); !hasFact(c.Message.Facts, '✓', "Database: approved") || c.Conclusion != "success" {
		t.Fatalf("check once the kind approved: %+v", c)
	}
}

// One kind's approval never counts as the general reviewer's, or toward
// the number of reviewers the rules ask for (#1234).
func TestKindApprovalNotGeneral(t *testing.T) {
	t.Parallel()
	app, _, can := kindKeySite(t, false)
	if _, err := approveKindKey(t, app, "s-00000000e1"); err != nil {
		t.Fatalf("the kind's approval: %v", err)
	}
	out := can(42)
	if out["allowed"] != false || strings.Contains(out["why"].(string), "It waits for the Database review") {
		t.Fatalf("the kind's approval alone: %v", out)
	}
	ans, err := app.decideMerge(context.Background(), "acme/app", 42)
	if err != nil {
		t.Fatal(err)
	}
	if ans.facts.ReviewerCount() != 0 || len(ans.kindLines) != 1 || !ans.kindLines[0].Approved() {
		t.Fatalf("reviewers %d, kinds %+v", ans.facts.ReviewerCount(), ans.kindLines)
	}
}

// A person's approval on the code host counts for a kind (#1234).
func TestPersonApprovalCountsForKind(t *testing.T) {
	t.Parallel()
	app, h, _ := kindKeySite(t, false)
	h.reviews = `[{"state":"APPROVED","commit_id":"abc123","user":{"login":"lead"}}]`
	ans, err := app.decideMerge(context.Background(), "acme/app", 42)
	if err != nil {
		t.Fatal(err)
	}
	if len(ans.kindLines) != 1 || ans.kindLines[0].State != approvals.KindPerson || ans.kindsHeld {
		t.Fatalf("kinds %+v, held %v", ans.kindLines, ans.kindsHeld)
	}
}

// An advice-only kind holds nothing, its run gets no approval key, its
// text says it can't approve, and approve_pr refuses it (#1234).
func TestAdviceKindHoldsNothing(t *testing.T) {
	t.Parallel()
	app, _, can := kindKeySite(t, true)
	ans := startInfoAs(t, app, "s-00000000e1")
	if ans.ApprovalKey != "" || !strings.Contains(ans.RoleText, "Never call approve_pr") {
		t.Fatalf("advice kind: key given %v\n%s", ans.ApprovalKey != "", ans.RoleText)
	}
	if why, err := app.roleRefusal(context.Background(), "acme/app", "octo/rev-s-00000000e1", "", "", useApprove); err != nil || why != KindCantApprove("Database", "s-00000000e1") {
		t.Fatalf("advice kind's approval: %q %v", why, err)
	}
	if _, err := approveKindKey(t, app, "s-00000000a1"); err != nil {
		t.Fatalf("general approval: %v", err)
	}
	if out := can(42); out["allowed"] != true {
		t.Fatalf("an advice-only kind held it: %v", out)
	}
}

// A kind's approvals don't carry over to a new commit yet (#1235): after a
// push, the new head waits for the kind again.
func TestKindApprovalNotCarried(t *testing.T) {
	t.Parallel()
	app, h, can := kindKeySite(t, false)
	for _, id := range []string{"s-00000000a1", "s-00000000e1"} {
		if _, err := approveKindKey(t, app, id); err != nil {
			t.Fatalf("approval %s: %v", id, err)
		}
	}
	if out := can(42); out["allowed"] != true {
		t.Fatalf("both approved: %v", out)
	}
	// The kind's approval read for another head is none, even with
	// carry-over on.
	if list, _, err := app.headApprovals(context.Background(), "acme/app", 42, "def456", carryFrom{on: true, kind: "Database", base: "main", baseSHA: strings.Repeat("b", 40)}); err != nil || len(list) != 0 {
		t.Fatalf("a kind's approvals on a new head: %+v %v", list, err)
	}
	_ = h
}

// Approving one's own work is refused for each kind, as for the general
// reviewer: a kind's run whose name claimed a task can't approve (#1234).
func TestKindOwnWorkRefused(t *testing.T) {
	t.Parallel()
	app, _, _ := kindKeySite(t, false)
	app.AgentClaimed = func(_ context.Context, _, agent string) (bool, error) {
		return strings.Contains(agent, "s-00000000e1"), nil
	}
	if _, err := approveKindKey(t, app, "s-00000000e1"); err == nil {
		t.Fatal("a kind's run that claimed a task approved")
	}
	if got := app.Approvals.For("acme/app", 42, "abc123"); len(got) != 0 {
		t.Fatalf("saved: %+v", got)
	}
}

// The kind comes from the run's own start, never from what the agent
// sends (#1234): a start key's start wins over the start ID a name ends
// with, and a name without a start is the general reviewer.
func TestApprovalKindFromStart(t *testing.T) {
	t.Parallel()
	app, _, _ := kindKeySite(t, false)
	ctx := context.Background()
	for _, c := range []struct {
		name  string
		b     binding
		agent string
		want  string
	}{
		{"named kind start", binding{connector: true, maker: 1}, "octo/rev-s-00000000e1", "Database"},
		{"named general start", binding{connector: true, maker: 1}, "octo/rev-s-00000000a1", ""},
		{"no start", binding{connector: true, maker: 1}, "octo/rev", ""},
		{"key's start wins", binding{start: "s-00000000a1", nonce: "n"}, "octo/rev-s-00000000e1", ""},
		{"key of the kind", binding{start: "s-00000000e1", nonce: "n"}, "octo/rev", "Database"},
	} {
		got, err := app.approvalKind(ctx, "acme/app", c.b, newNamedStart(c.agent))
		if err != nil || got != c.want {
			t.Errorf("%s: %q %v, want %q", c.name, got, err, c.want)
		}
	}
}

// hasFact reports whether facts hold text with mark.
func hasFact(facts []message.Fact, mark rune, text string) bool {
	for _, f := range facts {
		if f.Mark == mark && f.Text == text {
			return true
		}
	}
	return false
}

