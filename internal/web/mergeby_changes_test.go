package web

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/route"
)

// Mergepace never merges a head can_merge holds for asked changes (#1110):
// a writer's "Request changes" after the approval holds it, whatever the
// rules say; withdrawn on the same head (the same writer approves after),
// the next check merges it.
func TestMergepaceMergesNothingWhileChangesAsked(t *testing.T) {
	t.Parallel()

	app, h := approvedSite(t, true)
	approve := `{"body":"Review on abc123: Approve","user":{"login":"rev"},"created_at":"2026-11-01T10:00:00Z","updated_at":"2026-11-01T10:00:00Z"}`
	asks := `{"body":"Review on abc123: Request changes","user":{"login":"lead"},"created_at":"2026-11-01T11:00:00Z","updated_at":"2026-11-01T11:00:00Z"}`
	withdraws := `{"body":"Review on abc123: Approve","user":{"login":"lead"},"created_at":"2026-11-01T12:00:00Z","updated_at":"2026-11-01T12:00:00Z"}`
	h.mu.Lock()
	h.comments = "[" + approve + "," + asks + "]"
	h.mu.Unlock()
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if got := merges(h); len(got) != 0 {
		t.Fatalf("merged while changes are asked: %v", got)
	}
	h.mu.Lock()
	h.comments = "[" + approve + "," + asks + "," + withdraws + "]"
	h.mu.Unlock()
	app.forgetPR("acme/app", 42)
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if got := merges(h); !reflect.DeepEqual(got, []string{"PUT squash abc123"}) {
		t.Fatalf("withdrawn on the same head: merges %v", got)
	}
}

// mergeAllowed holds a head while changes are asked on it (changesHeld),
// from the merge check's reading or the dispatcher's, and fails closed: the
// dispatcher's hold lifts only when the merge check read the same head after
// it and could tell nothing asks any more. A new head isn't held.
func TestMergeAllowedHoldsChangesAsked(t *testing.T) {
	t.Parallel()

	now := time.Now()
	ok := mergeAnswer{Repo: "acme/app", PR: 42, Head: "abc123", Checked: now, CI: "passing", Decision: mergeAnswerAllowed(), byAgent: true, tasks: []string{"claude/x"}, changesKnown: true}
	asked := &dispatch.ChangeRequest{PR: 42, ReviewAt: now.Add(-2 * time.Minute), Writer: true}
	for _, c := range []struct {
		name   string
		change func(a *mergeAnswer)
		seen   *reviewSeen
		merges bool
	}{
		{"nothing asked", func(*mergeAnswer) {}, nil, true},
		{"the merge check's reading", func(a *mergeAnswer) { a.changesAsked, a.changesAskedAt = true, now.Add(-time.Minute) }, nil, false},
		{"the dispatcher's reading", func(*mergeAnswer) {}, &reviewSeen{head: "abc123", read: now, change: asked}, false},
		{"the dispatcher's, read after the check", func(*mergeAnswer) {}, &reviewSeen{head: "abc123", read: now.Add(time.Second), change: asked}, false},
		{"the dispatcher's, the check couldn't tell", func(a *mergeAnswer) { a.changesKnown = false }, &reviewSeen{head: "abc123", read: now.Add(-time.Minute), change: asked}, false},
		{"withdrawn on the same head", func(*mergeAnswer) {}, &reviewSeen{head: "abc123", read: now.Add(-time.Minute), change: asked}, true},
		{"a new head", func(a *mergeAnswer) { a.Head = "def456" }, &reviewSeen{head: "abc123", read: now, change: asked}, true},
		{"no write access", func(*mergeAnswer) {}, &reviewSeen{head: "abc123", read: now, change: &dispatch.ChangeRequest{PR: 42, ReviewAt: now, Writer: false}}, true},
	} {
		app, h := approvedSite(t, true)
		a := ok
		c.change(&a)
		if c.seen != nil {
			q := app.queue()
			q.mu.Lock()
			q.dispatch.seen.put(checkKey("acme/app", 42), *c.seen)
			q.mu.Unlock()
		}
		app.mergeAllowed(context.Background(), a)
		if got := merges(h); (len(got) == 1) != c.merges {
			t.Errorf("%s: merges %v, want merged %v", c.name, got, c.merges)
		}
	}
}

// The merge check's "nothing asked" is known only when it could tell: the
// comments read, no lookup failed or capped, the list not full, and no
// review it leaves out (an agent's, the author's, a bot's) asking.
func TestChangesAskedKnown(t *testing.T) {
	t.Parallel()

	asks := map[string]codehost.Review{"agent": {Verdict: codehost.RequestChanges, SHA: "abc123"}}
	older := map[string]codehost.Review{"agent": {Verdict: codehost.RequestChanges, SHA: "old999"}}
	full := make([]codehost.Note, commentsMax)
	for _, c := range []struct {
		name     string
		ok       bool
		comments []codehost.Note
		others   map[string]codehost.Review
		want     bool
	}{
		{"all read", true, nil, nil, true},
		{"a read or lookup failed", false, nil, nil, false},
		{"full list", true, full, nil, false},
		{"a left-out review asks", true, nil, asks, false},
		{"a left-out review asked on an older head", true, nil, older, true},
	} {
		if got := changesAskedKnown(c.ok, c.comments, c.others, "abc123"); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

// The dispatcher's writer hold stays when the change request comes from an
// account the rules leave out (here the head's author, who can write): the
// merge check's newer reading doesn't count that review, so it can't tell
// the request was withdrawn, and Mergepace doesn't merge (#1110).
func TestMergeAllowedHoldsExcludedChangeRequest(t *testing.T) {
	t.Parallel()

	app, h := approvedSite(t, true)
	h.mu.Lock()
	h.headBy = "lead"
	h.reviews = `[{"state":"CHANGES_REQUESTED","commit_id":"abc123","user":{"login":"lead"}}]`
	h.mu.Unlock()
	now := app.Now()
	q := app.queue()
	q.mu.Lock()
	q.dispatch.seen.put(checkKey("acme/app", 42), reviewSeen{head: "abc123", read: now.Add(-time.Minute),
		change: &dispatch.ChangeRequest{PR: 42, ReviewAt: now.Add(-2 * time.Minute), Writer: true}})
	q.mu.Unlock()
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if got := merges(h); len(got) != 0 {
		t.Fatalf("merged while the head's author asks for changes: %v", got)
	}
}

// With no dispatcher reading and a merge check that couldn't tell whether
// changes are asked (the comment list can't be read), Mergepace doesn't
// merge: it fails closed (#1110).
func TestMergeAllowedFailsClosedWhenChangesUnknown(t *testing.T) {
	t.Parallel()

	app, h := approvedSite(t, true)
	h.mu.Lock()
	h.reviews = `[{"state":"APPROVED","commit_id":"abc123","user":{"login":"rev"}},{"state":"CHANGES_REQUESTED","commit_id":"abc123","user":{"login":"lead"}}]`
	h.badList = true
	h.mu.Unlock()
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if got := merges(h); len(got) != 0 {
		t.Fatalf("merged while the hold couldn't be read: %v", got)
	}
}

// A pull request labelled as the fix for main stays held by the stop after
// a bad merge while the fix-main claim is another pull request's: only
// the claim's own branch counts, never a label (#1338).
func TestFixMainLabelHeldWhileTheClaimIsAnothers(t *testing.T) {
	t.Parallel()

	app, h := approvedSite(t, true)
	app.Router.Leases.OnEvent = app.ClaimEvent
	app.Router.Events = app.Events
	breakAfter(app, true, 10*time.Minute, 0)
	redMain(app)
	fixMainClaimed(t, app, h)
	h.mu.Lock()
	h.ref = "claude/another-branch" // #42 isn't on the claim's branch
	h.labels = []string{route.FixMainRef, "fix-main", "fix main"}
	h.mu.Unlock()
	app.Router.Invalidate("acme/app")
	if st, _ := app.Router.MainState(context.Background(), "acme/app"); !st.Red || len(st.FixPulls) != 0 {
		t.Fatalf("main state: %+v, want red with no fix", st)
	}
	p, _ := app.policyChecked(context.Background(), "acme/app")
	if why, _ := app.mergeBrakeWhy(context.Background(), "acme/app", 42, p); !strings.HasPrefix(why, "Mergepace stopped merging here") {
		t.Fatalf("the stop for a labelled pull request: %q", why)
	}
	if ans, held := canMergeNow(t, app); ans.Allowed || !held {
		t.Fatalf("labelled, the claim another's: %+v (held %v)", ans, held)
	}
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if got := merges(h); len(got) != 0 {
		t.Fatalf("merged on a label: %v", got)
	}
}
