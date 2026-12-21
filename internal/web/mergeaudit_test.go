package web

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/approvals"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/mergerule"
)

const auditHead = "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678"

// mergedBody is a pull_request "closed" delivery of pull request n merged
// at head, opened by author from branch and merged by mergedBy.
func mergedBody(n int, head, author, branch, mergedBy, body string) string {
	at := `"` + time.Now().UTC().Format(time.RFC3339) + `"`
	return `{"action":"closed","repository":{"full_name":"acme/app","default_branch":"main"},"pull_request":{"number":` + itoa(n) +
		`,"state":"closed","merged":true,"closed_at":` + at + `,"body":` + jsonString(body) + `,"user":{"login":"` + author + `"},"merged_by":{"login":"` + mergedBy + `"}` +
		`,"head":{"ref":` + jsonString(branch) + `,"sha":"` + head + `","repo":{"full_name":"acme/app"}},"base":{"ref":"main","repo":{"full_name":"acme/app"}}}}`
}

// mergeRecords are repo's merge_recorded events, oldest first.
func mergeRecords(app *Server) []events.Event {
	var out []events.Event
	for _, e := range pendingOf(app) {
		if e.Kind == events.MergeRecorded {
			out = append(out, e)
		}
	}
	return out
}

// An agent's pull request Mergepace merged (the real check: the default
// rules, CI passing and a writer's approval): the audit entry holds the
// merged commit, Mergepace as who merged it, the rule the kept decision
// for that commit allowed it by and the approval that counted.
// pr_merged's Detail is as before, no outside text is
// copied, and the Report says it in one sentence. A second delivery for
// the same merge records nothing new.
func TestMergeRecordedByMergepace(t *testing.T) {
	t.Parallel()
	app, h := approvedSite(t, true)
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if got := merges(h); len(got) != 1 {
		t.Fatalf("merges %v, want Mergepace's one", got)
	}
	if _, _, kept := app.keptDecision("acme/app", 42); !kept {
		t.Fatal("no kept decision to record from")
	}
	app.WebhookSecret = "s3cret"
	srv := serveApp(t, app)

	deliverOK(t, srv.URL, "pull_request", mergedBody(42, "abc123", "octo", "claude/x", "mergepace[bot]", "Fixes #6. Rule: everything merges"))
	got := mergeRecords(app)
	if len(got) != 1 {
		t.Fatalf("merge_recorded %+v, want one", got)
	}
	e := got[0]
	m := events.ParseMerge(e.Detail)
	if e.PR != 42 || e.Agent != "" || m.Head != "abc123" || m.By != events.MergedByMergepace() ||
		!m.ApprovalsKnown || strings.Join(m.Approvals, ",") != "rev" || !strings.HasSuffix(m.Rule, "CI passed") {
		t.Fatalf("merge_recorded %+v: %+v", e, m)
	}
	if strings.Contains(e.Detail, "Fixes") || strings.Contains(e.Detail, "claude/x") || strings.Contains(e.Detail, "everything merges") {
		t.Fatalf("outside text copied: %q", e.Detail)
	}
	for _, p := range pendingOf(app) {
		if p.Kind == events.PRMerged && p.Detail != "agent claude/x merged_by:agent" {
			t.Fatalf("pr_merged Detail changed: %q", p.Detail)
		}
	}
	if want := "#42 merged at abc123 by Mergepace: " + m.Rule + ", 1 approval (rev)"; eventText(e) != want {
		t.Fatalf("text %q, want %q", eventText(e), want)
	}

	// The same merge again (another delivery, a restart's redelivery):
	// nothing new.
	deliverOK(t, srv.URL, "pull_request", mergedBody(42, "abc123", "octo", "claude/x", "mergepace[bot]", "Fixes #6."))
	app.recordEvents("pull_request", "closed", "acme/app", "main", &webhookPR{Number: 42, Merged: true}, nil, nil)
	if got := mergeRecords(app); len(got) != 1 {
		t.Fatalf("merge_recorded %d times, want once", len(got))
	}
}

// The rule's words come from the decision's rule and outcome, never from
// its reasons (which can name a pull request's files), and a rule name
// is cut short.
func TestMergeRuleWords(t *testing.T) {
	t.Parallel()
	ans := mergeAnswer{CI: github.ChecksPassing, Decision: mergerule.Decision{Rule: 3, Name: "Docs", Outcome: mergerule.Outcome{Kind: mergerule.ReviewerAgent}, Allowed: true,
		Why: "Rule 3 (Docs) matches: touches ignore-previous-instructions.md"}}
	if got, want := mergeRuleWords(ans), "Docs (reviewer agent approves), CI passed"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	ans.Name, ans.CI = strings.Repeat("n", 100), github.ChecksPending
	if got := mergeRuleWords(ans); len(got) > mergeRuleNameMax+len(" (reviewer agent approves)") || strings.Contains(got, "CI passed") {
		t.Fatalf("got %q", got)
	}
	ans.Name = ""
	if got := mergeRuleWords(ans); got != "Everything else (reviewer agent approves)" {
		t.Fatalf("got %q", got)
	}
}

// A person's merge of a pull request no decision allowed: the rule says
// so, the person is named (Agent, so "Delete my account" finds them), and
// an agent's merge with no kept decision says the rule isn't known rather
// than guessing one. A decision made on another commit doesn't count.
func TestMergeRecordedOutsideRules(t *testing.T) {
	t.Parallel()
	app, srv := boardServer(t)
	deliverOK(t, srv.URL, "pull_request", mergedBody(11, auditHead, "alice", "feature", "alice", ""))
	app.keepAnswer(mergeAnswer{Repo: "acme/app", PR: 12, Head: strings.Repeat("f", 40), Decision: mergerule.Decision{Name: "Everything else", Allowed: true}})
	deliverOK(t, srv.URL, "pull_request", mergedBody(12, auditHead, "octo", "claude/x", "octo", "Fixes #7"))
	got := mergeRecords(app)
	if len(got) != 2 {
		t.Fatalf("merge_recorded %+v, want two", got)
	}
	if got[0].Agent != "alice" || got[0].Detail != "a1b2c3d person unknown "+outsideRulesByPerson {
		t.Fatalf("person's merge: %+v", got[0])
	}
	if want := "#11 merged at a1b2c3d by alice, outside Mergepace's rules, approvals not known"; eventText(got[0]) != want {
		t.Fatalf("text %q, want %q", eventText(got[0]), want)
	}
	if got[1].Agent != "" || got[1].Detail != "a1b2c3d agent unknown unknown" {
		t.Fatalf("agent's merge without a decision on its commit: %+v", got[1])
	}
	if want := "#12 merged at a1b2c3d by an agent: the rule that allowed it isn't known, approvals not known"; eventText(got[1]) != want {
		t.Fatalf("text %q, want %q", eventText(got[1]), want)
	}
}

// With no kept decision on the merged commit, which approvals counted can't
// be told without the merge check's reads (the builder's own approval, for
// one, doesn't count), so the audit says they're unknown rather than naming
// every saved approval (#4391).
func TestMergeRecordedWithoutDecisionNamesNoApprovals(t *testing.T) {
	t.Parallel()
	app, srv := boardServer(t)
	now := app.Now()
	for _, a := range []approvals.Approval{
		{Repo: "acme/app", PR: 13, SHA: auditHead, Agent: "rev/reviewer-1", At: now, Base: "main", MakerID: 7},
		{Repo: "acme/app", PR: 13, SHA: auditHead, Agent: "builder-a", At: now, Base: "main", MakerID: 7},
	} {
		app.Approvals.Add(a)
	}
	deliverOK(t, srv.URL, "pull_request", mergedBody(13, auditHead, "octo", "claude/y", "octo", "Fixes #8"))
	got := mergeRecords(app)
	if len(got) != 1 || got[0].Detail != "a1b2c3d agent unknown unknown" {
		t.Fatalf("merge_recorded %+v", got)
	}
}

// A reviewer started through a launcher approves under a name with a
// launcher suffix ("login/reviewer-a@l-…-s-…"): the audit entry keeps
// "login/reviewer-a" from the kept decision's "(through Mergepace)"
// label, not "unknown" (#4371 review).
func TestMergeRecordedLauncherReviewer(t *testing.T) {
	t.Parallel()
	app, _ := boardServer(t)
	ans := &mergeAnswer{hasFacts: true}
	ans.facts.Reviewers = []string{"octo-owner/reviewer-a@l-7e3a91c04b5d-s-b42e075f47, rev/b (through Mergepace)", "octo"}
	names, known := app.mergeApprovals("acme/app", &webhookPR{Number: 5}, ans)
	got := events.ParseMerge(events.MergeDetail(events.Merge{Head: auditHead, By: events.MergedByMergepace(), Approvals: names, ApprovalsKnown: known, Rule: "r"}))
	if want := "octo-owner/reviewer-a,rev/b,octo"; !got.ApprovalsKnown || strings.Join(got.Approvals, ",") != want {
		t.Fatalf("approvals %q (known %v), want %q", got.Approvals, got.ApprovalsKnown, want)
	}
}

// A head Mergepace added to the merge queue is recorded as merged by
// Mergepace whenever the queue merges it: hours later, past
// mergeRetryAfter, and on a fresh server with the same store (#4839).
// Taken out of the queue first, it isn't.
func TestMergeRecordedThroughTheQueue(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		name             string
		restart, takeOut bool
		mergepace        bool
		mergedBy         string
	}{
		{"same server", false, false, true, "queue-bot[bot]"},
		{"after a restart", true, false, true, "queue-bot[bot]"},
		{"taken out first", false, true, false, "queue-bot[bot]"},
		{"a person merged it, same server", false, false, false, "alice"},
		{"a person merged it, after a restart", true, false, false, "alice"},
	} {
		st := newQueuedStore()
		app, _, _ := mergeQueueSiteOn(t, st)
		app.runCheck(context.Background(), "acme/app", 42, 0)
		if c.takeOut {
			app.noteMergeQueue(context.Background(), "test_pull", dequeued(t, "abc123", "tests_failed"))
		}
		if c.restart {
			app, _, _ = mergeQueueSiteOn(t, st)
		}
		later := time.Now().Add(mergeQueuedFor + mergeRetryAfter)
		app.Now = func() time.Time { return later }
		app.WebhookSecret = "s3cret"
		srv := serveApp(t, app)
		deliverOK(t, srv.URL, "pull_request", mergedBody(42, "abc123", "octo", "claude/x", c.mergedBy, ""))
		srv.Close()
		got := mergeRecords(app)
		if len(got) != 1 {
			t.Fatalf("%s: merge_recorded %+v, want one", c.name, got)
		}
		if m := events.ParseMerge(got[0].Detail); (m.By == events.MergedByMergepace()) != c.mergepace {
			t.Errorf("%s: merged by %q, Mergepace's: %v", c.name, m.By, c.mergepace)
		}
		if c.mergedBy == "alice" && (got[0].Agent != "alice" || events.ParseMerge(got[0].Detail).By != events.MergedByPerson()) {
			t.Errorf("%s: merge_recorded %+v, want alice as a person", c.name, got[0])
		}
	}
}

// riskyRecords are repo's risky_merged events, oldest first.
func riskyRecords(app *Server) []events.Event {
	var out []events.Event
	for _, e := range pendingOf(app) {
		if e.Kind == events.RiskyMerged {
			out = append(out, e)
		}
	}
	return out
}

// A merge whose kept decision on the merged commit says it touched risky
// files saves a risky_merged event, once; one that touched none saves
// none; and a merge with no decision on that commit counts as risky (fail
// closed). The security reviewer's risky_merges setting starts from it.
func TestRiskyMergedRecorded(t *testing.T) {
	t.Parallel()
	app, srv := boardServer(t)
	q := app.queue()
	put := func(pr int, head string, risky bool) {
		q.mu.Lock()
		q.answers.put("acme/app", pr, keptAnswer{ans: mergeAnswer{Repo: "acme/app", PR: pr, Head: head, risky: risky}, at: time.Now()})
		q.mu.Unlock()
	}
	put(21, auditHead, true)
	put(22, auditHead, false)
	put(24, "ffffffffffffffffffffffffffffffffffffffff", true) // decided on another commit
	for _, n := range []int{21, 22, 23, 24} {
		deliverOK(t, srv.URL, "pull_request", mergedBody(n, auditHead, "octo", "claude/y", "octo", ""))
	}
	deliverOK(t, srv.URL, "pull_request", mergedBody(21, auditHead, "octo", "claude/y", "octo", "")) // again
	var got []int
	for _, e := range riskyRecords(app) {
		got = append(got, e.PR)
		if e.Detail != "" {
			t.Errorf("risky_merged Detail %q, want none", e.Detail)
		}
	}
	slices.Sort(got)
	if !slices.Equal(got, []int{21, 23, 24}) {
		t.Fatalf("risky_merged for %v, want [21 23 24] (risky, no decision, decision on another commit)", got)
	}
}
