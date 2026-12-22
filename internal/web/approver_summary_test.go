package web

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/helperuse"
	"github.com/mergepace/mergepace/internal/recovery"
	"github.com/mergepace/mergepace/internal/recovery/askwho"
	"github.com/mergepace/mergepace/internal/route"
)

func approverFacts(head string) recovery.ApproverFacts {
	return recovery.ApproverFacts{PR: 7, Head: head, Rule: "needs_a_person", Risk: "normal", Rounds: 1,
		Files: []string{"internal/web/page.go"}, Added: 10, Deleted: 2,
		Checks: []recovery.ApproverCheck{{Name: "test", Passed: true}}}
}

func approverServer(t *testing.T, now *time.Time, asker askwho.Asker, helper string) (*Server, *fakeRecoveryStore) {
	t.Helper()
	s, db := recoveryServer(t, now, asker)
	s.Recovery.Uses = helperuse.Keeper{Store: &helperuse.Memory{}}
	s.Router = &route.Router{ConfigFor: func(string) (config.Config, error) {
		return config.Config{Recovery: config.Recovery{Helper: helper}}, nil
	}}
	return s, db
}

// A pull request waiting for a person gets one summary per head from the
// helper: the case holds the facts and no text of the pull request, the
// lines are cleaned and labelled, and a second ask for the same head, or a
// page reading it, spends no second check.
func TestApproverSummaryMadeOncePerHead(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	asker := &fakeAsker{answer: "- Small change: 12 lines in one file.\n2. All checks passed. [more](https://x.example/y)\nIt waits for a person."}
	s, db := approverServer(t, &now, asker, string(recovery.HelperHosted))
	ctx := context.Background()

	if _, ok := s.ApproverSummaryKept("acme/app", approverFacts("abc")); ok {
		t.Fatal("a summary was kept before one was made")
	}
	sum, ok := s.MakeApproverSummary(ctx, "acme/app", approverFacts("abc"))
	if !ok || sum.Label() != "Suggested by the test model" {
		t.Fatalf("summary %+v %v", sum, ok)
	}
	if got := strings.Join(sum.Lines, "|"); got != "Small change: 12 lines in one file.|All checks passed. more|It waits for a person." {
		t.Fatalf("lines %q", got)
	}
	if len(asker.asked) != 1 || !strings.Contains(asker.asked[0], "1 files, 10 lines added, 2 lines deleted") || !strings.Contains(asker.asked[0], recovery.ApproverInstructions) {
		t.Fatalf("asked %q", asker.asked)
	}
	again, ok := s.MakeApproverSummary(ctx, "acme/app", approverFacts("abc"))
	kept, keptOK := s.ApproverSummaryKept("ACME/app", approverFacts("abc"))
	if !ok || !keptOK || len(asker.asked) != 1 || len(db.counts) != 1 || again.By != sum.By || len(kept.Lines) != 3 {
		t.Fatalf("second make asked %d times, counted %v", len(asker.asked), db.counts)
	}
	// A new push is a new summary.
	if _, ok := s.MakeApproverSummary(ctx, "acme/app", approverFacts("def")); !ok || len(asker.asked) != 2 {
		t.Fatalf("new head: asked %d times", len(asker.asked))
	}
}

// With more pull requests waiting than a weekly use keeps suggestions, a
// copy that starts fresh still reads each summary back and asks nothing.
func TestApproverSummaryKeptForEveryWaitingPull(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	kept := helperuse.Keeper{Store: &helperuse.Memory{}}
	const pulls = helperuse.MaxWaiting + 5
	for i := range pulls {
		f := approverFacts("abc")
		f.PR = i + 1
		if _, err := kept.Keep(ctx, "acme/app", helperuse.ApproverSummary, []helperuse.Change{{Kind: helperuse.KindSummary, Target: approverTarget(f),
			Lines: []string{"Small change."}, Numbers: []helperuse.Number{{Label: suggestedByLabel + "a model"}, {Label: approverHeadLabel + f.Head}}}}, now); err != nil {
			t.Fatal(err)
		}
	}
	asker := &fakeAsker{answer: "Small change."}
	s, _ := approverServer(t, &now, asker, string(recovery.HelperHosted))
	s.Recovery.Uses = kept
	for i := range pulls {
		f := approverFacts("abc")
		f.PR = i + 1
		if _, ok := s.MakeApproverSummary(ctx, "acme/app", f); !ok {
			t.Fatalf("#%d: no summary", f.PR)
		}
	}
	if len(asker.asked) != 0 {
		t.Fatalf("asked again for %d pull requests", len(asker.asked))
	}
}

// With rules only nothing is asked or shown; a helper that fails is tried
// again after the retry wait, not before; an answer that can't be shown
// (too many lines) is never asked for again for that head.
func TestApproverSummaryNothingShownWhenNotAnswered(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

	rules := &fakeAsker{answer: "a"}
	s, _ := approverServer(t, &now, rules, string(recovery.HelperRules))
	s.Recovery.Hosted = rules
	if _, ok := s.MakeApproverSummary(ctx, "acme/app", approverFacts("abc")); ok || len(rules.asked) != 0 {
		t.Fatalf("rules only asked %d times", len(rules.asked))
	}

	bad := &fakeAsker{err: errors.New("down")}
	s, _ = approverServer(t, &now, bad, string(recovery.HelperHosted))
	s.MakeApproverSummary(ctx, "acme/app", approverFacts("abc"))
	s.MakeApproverSummary(ctx, "acme/app", approverFacts("abc"))
	if len(bad.asked) != 1 {
		t.Fatalf("asked %d times inside the retry wait", len(bad.asked))
	}
	now = now.Add(approverRetryAfter + time.Second)
	bad.err, bad.answer = nil, "Looks small."
	if sum, ok := s.MakeApproverSummary(ctx, "acme/app", approverFacts("abc")); !ok || sum.Lines[0] != "Looks small." {
		t.Fatalf("after the wait: %+v %v", sum, ok)
	}

	long := &fakeAsker{answer: "1\n2\n3\n4\n5\n6"}
	s, _ = approverServer(t, &now, long, string(recovery.HelperHosted))
	for range 2 {
		if _, ok := s.MakeApproverSummary(ctx, "acme/app", approverFacts("abc")); ok {
			t.Fatal("six lines were shown")
		}
	}
	if len(long.asked) != 1 {
		t.Fatalf("asked %d times for an answer that can't be shown", len(long.asked))
	}
}

// The month's checks bound it: with none left nothing is asked.
func TestApproverSummaryCountsAgainstTheMonth(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	asker := &fakeAsker{answer: "Small.", perMonth: 1}
	s, _ := approverServer(t, &now, asker, string(recovery.HelperHosted))
	ctx := context.Background()
	s.MakeApproverSummary(ctx, "acme/app", approverFacts("a"))
	if _, ok := s.MakeApproverSummary(ctx, "acme/app", approverFacts("b")); ok || len(asker.asked) != 1 {
		t.Fatalf("asked %d times past the month's checks", len(asker.asked))
	}
}
