package web

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/principles"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
)

// After a restart (or on another server copy) the saved results are shown
// without deciding them again: here the head's files change under the same
// head, and the saved lines still show. A principle change decides again.
func TestPrinciplesReuseSavedResults(t *testing.T) {
	t.Parallel()
	app, h, db, sums, _ := principleSite(t, principleBlocks())
	run42(t, app)
	h.mu.Lock()
	h.files = `[{"filename":"web/app.go","status":"modified","additions":1,"deletions":0,"changes":1,"patch":"@@ -1 +1,2 @@\n a\n+b"}]`
	h.mu.Unlock()
	// A copy that just started: nothing posted in memory, the saved
	// results in the database.
	q := app.queue()
	q.mu.Lock()
	q.last = map[string]postedCheck{}
	q.mu.Unlock()
	app.forgetMerge("acme/app")
	run42(t, app)
	if sum := lastOf(t, sums()); !strings.Contains(sum, "`net/http` added in web/app.go:2") || db.saves != 1 {
		t.Fatalf("saved results not reused (saves %d):\n%s", db.saves, sum)
	}
	// The Block merge principle goes: decided again from the head as it is.
	blocks := principleBlocks()
	blocks = append(blocks[:2:2], blocks[3:]...)
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.AgentRules = blocks }); err != nil {
		t.Fatal(err)
	}
	app.forgetMerge("acme/app")
	run42(t, app)
	sum := lastOf(t, sums())
	if db.saves != 2 || strings.Contains(sum, "net/http") || !strings.Contains(sum, "- ✓ No secrets") || !strings.Contains(sum, "- ✓ Small pull requests") {
		t.Fatalf("not decided again (saves %d):\n%s", db.saves, sum)
	}
	if got := lastOf(t, posted(h)); got != "PATCH in_progress  Needs a person: start a reviewer" && got != "POST in_progress  Needs a person: start a reviewer" {
		t.Fatalf("posted %q", got)
	}
}

// A read of the head's changes that fails posts nothing (fail closed): the
// check tries again later.
func TestPrinciplesReadFailsPostsNothing(t *testing.T) {
	t.Parallel()
	app, h, _, _, _ := principleSite(t, principleBlocks())
	if _, err := app.decideMerge(context.Background(), "acme/app", 42); err != nil {
		t.Fatal(err) // the decision itself reads (and keeps) the files
	}
	h.mu.Lock()
	h.files = `not json`
	h.mu.Unlock()
	if wait := app.runCheck(context.Background(), "acme/app", 42, 0); wait == 0 {
		t.Fatal("posted without reading the changes")
	}
	if got := posted(h); len(got) != 0 {
		t.Fatalf("posted %v", got)
	}
}

// Saved results count only for the same principles, in the same order,
// with results that can be read.
func TestSavedPrincipleLines(t *testing.T) {
	t.Parallel()
	rules := []agentrules.Rule{{Principle: agentrules.Principle{ID: "repo:p1"}}, {Principle: agentrules.Principle{ID: "repo:p2"}}}
	if _, ok := savedLines(rules, []store.PrincipleResult{{ID: "repo:p1", Result: "pass"}, {ID: "repo:p2", Result: "fail"}}); !ok {
		t.Fatal("matching results not used")
	}
	if _, ok := savedLines(rules, []store.PrincipleResult{{ID: "repo:p2", Result: "pass"}, {ID: "repo:p1", Result: "fail"}}); ok {
		t.Fatal("results of other principles used")
	}
	if _, ok := savedLines(rules, []store.PrincipleResult{{ID: "repo:p1", Result: "pass"}, {ID: "repo:p2", Result: "maybe"}}); ok {
		t.Fatal("a result that can't be read used")
	}
}

// The reviewers' answers a check reads are saved per head (#5528): a Fail
// with who gave it, a principle nobody answered yet as waiting. The same
// answers aren't written again; savedReport reads them back with no code
// host read, joined with the rule checks, and answers saved under other
// principles or for another head count for nothing.
func TestReviewerAnswersSaved(t *testing.T) {
	t.Parallel()
	app, h, db, _, _ := principleSite(t, reviewerBlocks())
	fail := `[{"body":"Review on abc123: Request changes\nPrinciple repo:p1: Fail: dead code\nPrinciple repo:p2: Pass","user":{"login":"rev"}}]`
	reviewerReport(t, app, h, fail)
	row, saves := db.reviewed("acme/app", 42, "abc123")
	want := []store.PrincipleResult{{ID: "repo:p1", Result: "fail", Reason: "the review by rev fails it: `dead code`"}, {ID: "repo:p2", Result: "pass"}}
	if saves != 1 || !slices.Equal(row.results, want) || row.version == "" {
		t.Fatalf("saved %+v (%d saves), want %+v", row, saves, want)
	}
	reviewerReport(t, app, h, fail)
	if _, saves := db.reviewed("acme/app", 42, "abc123"); saves != 1 {
		t.Fatalf("the same answers were written again: %d saves", saves)
	}
	h.mu.Lock()
	h.comments = `garbage that fails any read`
	h.mu.Unlock()
	ctx := context.Background()
	rep, ok := app.savedReport(ctx, "acme/app", 42, "abc123")
	if !ok || outcomes(rep) != "repo:p1=fail repo:p2=pass" || !rep.holds() || !rep.Lines[0].Reviewer {
		t.Fatalf("savedReport = %s %v (holds %v), want p1 failing from the review", outcomes(rep), ok, rep.holds())
	}
	if rep, ok := app.savedReport(ctx, "acme/app", 42, "def456"); !ok || len(rep.Lines) != 0 {
		t.Fatalf("another head: %s %v, want nothing", outcomes(rep), ok)
	}
	// Nobody answered yet: saved as waiting, which offers nothing.
	reviewerReport(t, app, h, `[]`)
	if row, _ := db.reviewed("acme/app", 42, "abc123"); row.results[0].Result != string(waitingForReview) {
		t.Fatalf("saved %+v, want waiting for review", row.results)
	}
	reviewerReport(t, app, h, fail)
	// The principle's text changed: what the reviewer answered was about
	// another text, so it counts for nothing.
	blocks := reviewerBlocks()
	blocks[0].Text = "Clear names and short functions."
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.AgentRules = blocks }); err != nil {
		t.Fatal(err)
	}
	app.forgetMerge("acme/app")
	if rep, ok := app.savedReport(ctx, "acme/app", 42, "abc123"); !ok || len(rep.Lines) != 0 {
		t.Fatalf("under a changed principle: %s %v, want nothing", outcomes(rep), ok)
	}
}

// A principle checked both ways, after a restart: the rule check's saved
// Fail shows even with no review answer saved (as before reviewer answers
// were kept), a review's saved Fail shows even when the rule check's
// results aren't saved, and a passing half alone shows nothing.
func TestSavedReportBothHalves(t *testing.T) {
	t.Parallel()
	both := func(check principles.Check) []agentrules.Block {
		return []agentrules.Block{{Title: "Outside calls", Text: "Through integration.", Principle: agentrules.Principle{ID: "p1", CheckedBy: agentrules.ByBoth,
			WhenFails: agentrules.BlockMerge, Check: &check}}}
	}
	fails, passes := principles.Check{Kind: principles.AddsPattern, Pattern: "net/http"}, principles.Check{Kind: principles.AddsPattern, Pattern: "nothing-like-this"}
	ctx := context.Background()
	for _, c := range []struct {
		name     string
		check    principles.Check
		comments string
		dropRule bool
		want     string
	}{
		{"rule fails, no review", fails, `[]`, false, "repo:p1=fail"},
		{"rule passes, no review", passes, `[]`, false, "repo:p1=waiting_for_review"},
		{"review fails, rule unsaved", passes, `[{"body":"Review on abc123: Request changes\nPrinciple repo:p1: Fail","user":{"login":"rev"}}]`, true, "repo:p1=fail"},
		{"review passes, rule unsaved", passes, `[{"body":"Review on abc123: Approve\nPrinciple repo:p1: Pass","user":{"login":"rev"}}]`, true, ""},
	} {
		app, h, db, _, _ := principleSite(t, both(c.check))
		reviewerReport(t, app, h, c.comments)
		if c.dropRule {
			db.mu.Lock()
			db.rows = nil
			db.mu.Unlock()
		}
		if c.name == "rule fails, no review" {
			db.mu.Lock()
			db.reviews = nil
			db.mu.Unlock()
		}
		if rep, ok := app.savedReport(ctx, "acme/app", 42, "abc123"); !ok || outcomes(rep) != c.want {
			t.Errorf("%s: %q %v, want %q", c.name, outcomes(rep), ok, c.want)
		}
	}
}
