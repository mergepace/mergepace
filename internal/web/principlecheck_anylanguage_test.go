package web

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/principles"
)

const cantTell = "- … Tests with code: Mergepace can't tell the tests in these files, so a reviewer checks it"

// rustSite is principleSite for a repository in a language whose tests
// Mergepace doesn't know, with "code without tests" on it.
func rustSite(t *testing.T, whenFails string, appliesTo ...string) (*Server, *prHost, *memPrinciples, func() []string) {
	t.Helper()
	b := rulePrinciple("p1", "Tests with code", whenFails, principles.Check{Kind: principles.CodeWithoutTests})
	b.Principle.AppliesTo = appliesTo
	app, h, db, sums, _ := principleSite(t, []agentrules.Block{b})
	h.mu.Lock()
	h.files = `[{"filename":"src/lib.rs","status":"modified","additions":1,"deletions":0,"changes":1,"patch":"@@ -1 +1,2 @@\n a\n+b"}]`
	h.mu.Unlock()
	app.pickerHost = &pickerFake{head: "h1", paths: []string{"src/lib.rs", "tests/lib.rs"}}
	app.KeepPrinciplePatterns(&memPatterns{})
	return app, h, db, sums
}

// In a language Mergepace doesn't know, the rule isn't passed: it waits for
// a reviewer, says why, and holds the merge until one answers.
func TestTestsRuleAsksAReviewer(t *testing.T) {
	t.Parallel()
	app, h, _, sums := rustSite(t, agentrules.BlockMerge)
	run42(t, app)
	if sum := lastOf(t, sums()); !strings.Contains(sum, cantTell) {
		t.Fatalf("the check doesn't say who answers:\n%s", sum)
	}
	if got := lastOf(t, posted(h)); !strings.Contains(got, "in_progress") {
		t.Fatalf("posted %q, want it to wait", got)
	}
	for name, c := range map[string]struct {
		line, want string
		holds      bool
	}{
		"no answer": {"", "repo:p1=waiting_for_review", true},
		"pass":      {`\nPrinciple repo:p1: Pass`, "repo:p1=pass", false},
		"fail":      {`\nPrinciple repo:p1: Fail: no test in tests/`, "repo:p1=fail", true},
	} {
		rep := reviewerReport(t, app, h, `[{"body":"Review on abc123: Approve`+c.line+`","user":{"login":"rev"}}]`)
		if got := outcomes(rep); got != c.want || rep.holds() != c.holds {
			t.Errorf("%s: %s (holds %v), want %s (holds %v)", name, got, rep.holds(), c.want, c.holds)
		}
	}
}

// can_merge tells the reviewer it is asked, with the reason.
func TestTestsRuleInCanMerge(t *testing.T) {
	t.Parallel()
	app, _, _, _ := rustSite(t, agentrules.BlockMerge)
	ans, err := app.decideMerge(context.Background(), "acme/app", 42)
	if err != nil {
		t.Fatal(err)
	}
	ans.Allowed = true
	part := app.canMergePrinciples(context.Background(), &ans)
	if len(part.Principles) != 1 || ans.Allowed {
		t.Fatalf("%+v, allowed %v", part, ans.Allowed)
	}
	if p := part.Principles[0]; p.CheckedBy != agentrules.ByBoth || p.Result != string(waitingForReview) || p.Why != principles.CantTellTests {
		t.Fatalf("%+v", p)
	}
}

// After a restart the saved results say the same: it waits, and a review's
// saved answer counts. Results saved before this rule asked anyone aren't used.
func TestTestsRuleFromSavedResults(t *testing.T) {
	t.Parallel()
	app, h, db, _ := rustSite(t, agentrules.SendBack)
	saved := func() string {
		t.Helper()
		rep, ok := app.savedReport(context.Background(), "acme/app", 42, "abc123")
		if !ok {
			t.Fatal("the saved results couldn't be read")
		}
		return outcomes(rep)
	}
	reviewerReport(t, app, h, `[]`)
	if got := saved(); got != "repo:p1=waiting_for_review" {
		t.Fatalf("saved without an answer: %s", got)
	}
	// The rule check's result alone, its reviewer answers lost.
	db.mu.Lock()
	kept := db.reviews
	db.reviews = nil
	db.mu.Unlock()
	if got := saved(); got != "repo:p1=waiting_for_review" {
		t.Fatalf("saved, the answers lost: %s", got)
	}
	db.mu.Lock()
	db.reviews = kept
	db.mu.Unlock()
	saves := db.saves
	reviewerReport(t, app, h, `[{"body":"Review on abc123: Request changes\nPrinciple repo:p1: Fail: no test","user":{"login":"rev"}}]`)
	if got := saved(); got != "repo:p1=fail" || db.saves != saves {
		t.Fatalf("saved with an answer: %s (saves %d, want %d)", got, db.saves, saves)
	}
	if fails, ok := app.savedSendBack(context.Background(), "acme/app", 42, "abc123"); !ok || len(fails) != 1 {
		t.Fatalf("send back: %+v %v", fails, ok)
	}
}

// A file renamed out of the folders the rule looks at still counts, so the
// reviewer is asked although the decision lists only the new name.
func TestTestsRuleAsksForARenamedFile(t *testing.T) {
	t.Parallel()
	app, h, _, _ := rustSite(t, agentrules.BlockMerge, "src/**")
	h.mu.Lock()
	h.files = `[{"filename":"old/lib.rs","previous_filename":"src/lib.rs","status":"renamed","additions":0,"deletions":0,"changes":0}]`
	h.mu.Unlock()
	if got := outcomes(reviewerReport(t, app, h, `[]`)); got != "repo:p1=waiting_for_review" {
		t.Fatalf("a renamed file: %s", got)
	}
	if got := outcomes(reviewerReport(t, app, h, `[{"body":"Review on abc123: Approve\nPrinciple repo:p1: Pass","user":{"login":"rev"}}]`)); got != "repo:p1=pass" {
		t.Fatalf("answered: %s", got)
	}
}

// The panel reads what is in force: the saved patterns, or before a change
// was checked the kept file list, and nothing from the code host.
func TestTestsKnownForThePanel(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := &memPatterns{}
	app := patternsServer(db)
	if k := testsKnown(ctx, app, "acme/app"); k.Read || len(k.Patterns) > 0 {
		t.Fatalf("nothing read yet: %+v", k)
	}
	app.patternsInForce(ctx, "acme/app", []string{"main.go", "main_test.go"}, true, true)
	app.patternsInForce(ctx, "acme/rust", []string{"src/lib.rs"}, true, true)
	if k := testsKnown(ctx, app, "acme/app"); !k.Read || !slices.Equal(k.Patterns, []string{"**/*_test.go"}) {
		t.Fatalf("known: %+v", k)
	}
	if k := testsKnown(ctx, app, "acme/rust"); !k.Read || len(k.Patterns) > 0 {
		t.Fatalf("not known: %+v", k)
	}
	db.setFail(true)
	if k := testsKnown(ctx, app, "acme/app"); k.Read {
		t.Fatalf("the database away: %+v", k)
	}
	// No database: what is kept in memory, else the kept file list.
	site, _, _, _ := rustSite(t, agentrules.BlockMerge)
	site.KeepPrinciplePatterns(nil)
	if k := testsKnown(ctx, site, "acme/app"); k.Read {
		t.Fatalf("no file list kept: %+v", k)
	}
	site.cachedRiskyTree(ctx, "acme/app")
	if k := testsKnown(ctx, site, "acme/app"); !k.Read || len(k.Patterns) > 0 {
		t.Fatalf("from the kept file list: %+v", k)
	}
}
