package web

import (
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/stuck"
)

// When no agent can do a needed kind's review (no strong reviewer
// connection), Needs you says so for that pull request, with two ways on:
// connect one, or a person approves, which counts for the kind (#1234).
func TestNeedsYouKindWaits(t *testing.T) {
	t.Parallel()
	why := dispatch.KindNoStrongWhy("API compatibility", 42)
	r := liveData{Repo: "acme/app"}.stuckRow(0, stuckLine{Item: stuck.Item{Kind: stuck.StartBlocked, Ref: "acme/app", Why: why}})
	if r.Title != "API compatibility review of #42 waits" {
		t.Fatalf("title %q", r.Title)
	}
	if r.Action == nil || r.Action.Label != "Add a strong reviewer" || !strings.Contains(r.Action.Href, "role=reviewer&tier=strong") {
		t.Fatalf("action %+v", r.Action)
	}
	if len(r.Also) != 1 || r.Also[0].Href != whyPRPath("acme/app", 42) {
		t.Fatalf("also %+v", r.Also)
	}
	if len(r.Details) != 2 || r.Details[0] != why || !strings.Contains(r.Details[1], "a person's approval counts for the API compatibility review") {
		t.Fatalf("details %q", r.Details)
	}
	// Any other line that only looks like it is left as it was.
	for _, l := range []stuckLine{
		{Item: stuck.Item{Kind: stuck.StartBlocked, Why: "The Database review of #x needs a strong agent"}},
		{Item: stuck.Item{Kind: stuck.NeedsAnswer, Why: why}},
	} {
		if _, _, ok := kindWaits(l); ok {
			t.Errorf("read as a kind's wait: %+v", l)
		}
	}
}

// A decision that can't read the kinds of reviewers isn't allowed (fail
// closed); one whose needed kinds all approved, or that calls none, stays
// as the rules decided (#1234).
func TestKindsHold(t *testing.T) {
	t.Parallel()
	allowed := func() mergeAnswer {
		a := mergeAnswer{}
		a.Allowed = true
		return a
	}
	a := allowed()
	kindsHold(&a, &prWho{kindsErr: errStartUnread})
	if a.Allowed || !a.kindsHeld || !a.kindsUnread || !strings.Contains(a.Why, kindsUnreadWhy) {
		t.Fatalf("kinds unread: %+v", a)
	}
	a = allowed()
	kindsHold(&a, &prWho{})
	if !a.Allowed || a.kindsHeld {
		t.Fatalf("no kind called: %+v", a)
	}
	if got := KindsWaitWhy([]string{"Database", "Security"}); got != "It waits for the Database and Security reviews: those kinds of reviewers are needed on top of the rules. Mergepace starts those reviewers, or a person with write access approves it." {
		t.Fatalf("two kinds: %q", got)
	}
}

// The dispatcher's facts list a head whose rules allow it but whose needed
// kind waits among WaitingKinds, not WaitingReview, so only that kind's
// reviewer is started for it, never the general one again (#1234).
func TestKindsWaitingInFacts(t *testing.T) {
	t.Parallel()
	h := newDispatchHost(t)
	h.set(func() {
		h.pulls = []string{`{"number":1,"state":"open","updated_at":"` + dts(-time.Hour) + `","head":{"ref":"agent/1","sha":"h1","repo":{"full_name":"acme/app"}},"base":{"ref":"main","repo":{"full_name":"acme/app"}},"user":{"login":"alex"}}`}
	})
	ans := answer(1, "h1", github.ChecksPassing, mergerule.ReviewerAgent, false)
	ans.Needs, ans.kindsHeld = "", true
	h.app.keepAnswer(ans)
	h.app.Router.Invalidate("acme/app")
	f := h.facts(t)
	if len(f.WaitingKinds) != 1 || f.WaitingKinds[0].PR != 1 || f.WaitingKinds[0].Head != "h1" || len(f.WaitingReview)+len(f.StartApproved) != 0 {
		t.Fatalf("waiting kinds %+v, waiting review %+v, approved %+v", f.WaitingKinds, f.WaitingReview, f.StartApproved)
	}
}
