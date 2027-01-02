package web

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/recovery"
	"github.com/mergepace/mergepace/internal/recovery/savedfacts"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/watchdog"
)

// #1996: a request for changes on an earlier head still holds on a head
// that only merged main in since, as carrySite's code host reads the move
// (clean), whether carry-over is on or not.

// askAt is a time before now the verdicts in these tests were given at.
func askAt(d time.Duration) string {
	return time.Now().Add(-d).UTC().Format(time.RFC3339)
}

func askReview(state, sha, login string, ago time.Duration) string {
	return `{"state":"` + state + `","commit_id":"` + sha + `","user":{"login":"` + login + `"},"submitted_at":"` + askAt(ago) + `"}`
}

func askComment(body, login string, ago time.Duration) string {
	at := askAt(ago)
	return `{"body":"` + body + `","user":{"login":"` + login + `"},"created_at":"` + at + `","updated_at":"` + at + `"}`
}

// askCarrySite is carrySite with reviews and comments (JSON lists) on #42.
func askCarrySite(t *testing.T, on bool, reviews, comments string) (*Server, *movingHost) {
	t.Helper()
	app, _, host, h := carrySiteWith(t, on)
	app.Router.Src = app.GitHub // the dispatcher reads the same full SHAs
	h.mu.Lock()
	h.reviews, h.comments = reviews, comments
	h.mu.Unlock()
	return app, host
}

func TestRequestHoldsOverMergeOfMain(t *testing.T) {
	t.Parallel()
	const clean = "They asked on aaaaaaa, and since then only `main` was merged in, so the request still holds."
	const unsure = "They asked on aaaaaaa, and Mergepace can't tell whether the commits since only merged `main` in, so the request still holds."
	asksOld := askReview("CHANGES_REQUESTED", carryApproved, "lead", 2*time.Hour)
	commentOld := askComment("Review on "+carryApproved+": Request changes", "lead", 2*time.Hour)
	for _, c := range []struct {
		name              string
		on                bool
		reviews, comments string
		edit              func(*movingHost)
		asked             bool
		// words is the line the hold's why adds after "lead asked for
		// changes: the builder pushes a fix first. ", or with onHead the
		// request on the head itself is the one named.
		words  string
		onHead bool
	}{
		{name: "a review, main merged in", reviews: "[" + asksOld + "]", asked: true, words: clean},
		{name: "a review, with carry-over on", on: true, reviews: "[" + asksOld + "]", asked: true, words: clean},
		{name: "a comment, main merged in", comments: "[" + commentOld + "]", asked: true, words: clean},
		{name: "a review, the move can't be read", reviews: "[" + asksOld + "]", edit: func(h *movingHost) { h.fail = errors.New("the host is down") }, asked: true, words: unsure},
		{name: "a comment, the move can't be read", comments: "[" + commentOld + "]", edit: func(h *movingHost) { h.fail = errors.New("the host is down") }, asked: true, words: unsure},
		{name: "a review, a resolved conflict lifts it", reviews: "[" + asksOld + "]", edit: func(h *movingHost) { h.clean = false }},
		{name: "a comment, a resolved conflict lifts it", comments: "[" + commentOld + "]", edit: func(h *movingHost) { h.clean = false }},
		{name: "the same account approves the new head", reviews: "[" + asksOld + "," + askReview("APPROVED", carryHead, "lead", time.Hour) + "]"},
		{name: "the review was dismissed", reviews: "[" + askReview("DISMISSED", carryApproved, "lead", 2*time.Hour) + "]"},
		{name: "the same account approves by comment", comments: "[" + commentOld + "," + askComment("Review on "+carryHead+": Approve", "lead", time.Hour) + "]"},
		{name: "the same account approved the earlier head", comments: "[" + commentOld + "," + askComment("Review on "+carryApproved+": Approve", "lead", time.Hour) + "]"},
		{name: "someone else's approval doesn't lift it", comments: "[" + commentOld + "," + askComment("Review on "+carryHead+": Approve", "rev", time.Hour) + "]", asked: true, words: clean},
		// An earlier head's approval only withdraws a request on that
		// head: it never lifts one made on the head itself.
		{name: "an earlier head's approval comment doesn't lift a request on the head", comments: "[" +
			askComment("Review on "+carryApproved+": Request changes", "rev", 3*time.Hour) + "," +
			askComment("Review on "+carryHead+": Request changes", "lead", 2*time.Hour) + "," +
			askComment("Review on "+carryApproved+": Approve", "lead", time.Hour) + "]", asked: true, onHead: true},
		{name: "an earlier head's approval review doesn't lift a request on the head", reviews: "[" +
			askReview("CHANGES_REQUESTED", carryApproved, "rev", 3*time.Hour) + "," +
			askReview("CHANGES_REQUESTED", carryHead, "lead", 2*time.Hour) + "," +
			askReview("APPROVED", carryApproved, "lead", time.Hour) + "]", asked: true, words: "rev asked for changes: the builder pushes a fix first. They asked on aaaaaaa, and since then only `main` was merged in, so the request still holds."},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			reviews, comments := c.reviews, c.comments
			if reviews == "" {
				reviews = "[]"
			}
			if comments == "" {
				comments = "[]"
			}
			app, host := askCarrySite(t, c.on, reviews, comments)
			if c.edit != nil {
				c.edit(host)
			}
			ctx := context.Background()
			ans, err := app.decideMerge(ctx, "acme/app", 42)
			if err != nil {
				t.Fatal(err)
			}
			if ans.changesAsked != c.asked {
				t.Fatalf("changes asked %v, want %v (%+v)", ans.changesAsked, c.asked, ans)
			}
			held := app.holdChanges(&ans)
			if held != c.asked || ans.Allowed && c.asked {
				t.Fatalf("held %v, allowed %v; want held %v", held, ans.Allowed, c.asked)
			}
			want := "lead asked for changes: the builder pushes a fix first. " + c.words
			switch {
			case c.onHead:
				want = "lead asked for changes on " + head12(carryHead) + ": the builder pushes a fix first."
			case strings.Contains(c.words, " asked for changes: "):
				want = c.words
			}
			if c.asked && !strings.Contains(ans.Why, want) {
				t.Errorf("why %q, want it to say %q", ans.Why, want)
			}
			// The dispatcher reads the same verdicts the same way, and
			// starts a builder for them.
			app.keepAnswer(ans)
			p := codehost.Change{Number: 42, HeadSHA: carryHead, Base: "main", AuthorLogin: "octo", Head: "feature/x", Updated: time.Now()}
			cr, _, err := app.changeRequest(ctx, "acme/app", p, newWriterChecks())
			if err != nil {
				t.Fatal(err)
			}
			if (cr != nil && cr.Writer) != c.asked {
				t.Fatalf("dispatcher: %+v, want held %v", cr, c.asked)
			}
		})
	}
}

// Nothing is read for a pull request with no request on an earlier head:
// a request on the head itself, or none.
func TestRequestOnHeadReadsNoMove(t *testing.T) {
	t.Parallel()
	for name, reviews := range map[string]string{
		"none":         "[]",
		"on the head":  "[" + askReview("CHANGES_REQUESTED", carryHead, "lead", time.Hour) + "]",
		"approved old": "[" + askReview("CHANGES_REQUESTED", carryApproved, "lead", 2*time.Hour) + "," + askReview("APPROVED", carryApproved, "lead", time.Hour) + "]",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			app, host := askCarrySite(t, false, reviews, "[]")
			if _, err := app.decideMerge(context.Background(), "acme/app", 42); err != nil {
				t.Fatal(err)
			}
			if host.readsMade() != 0 {
				t.Errorf("%d reads of how the head moved, want none", host.readsMade())
			}
		})
	}
}

// Without a kept decision, the dispatcher doesn't know the base branch's
// head: an earlier request holds (fail closed), with no read.
func TestRequestHoldsInDispatcherWithBaseUnknown(t *testing.T) {
	t.Parallel()
	app, host := askCarrySite(t, false, "["+askReview("CHANGES_REQUESTED", carryApproved, "lead", 2*time.Hour)+"]", "[]")
	host.clean = false
	p := codehost.Change{Number: 42, HeadSHA: carryHead, Base: "main", AuthorLogin: "octo", Head: "feature/x", Updated: time.Now()}
	cr, _, err := app.changeRequest(context.Background(), "acme/app", p, newWriterChecks())
	if err != nil || cr == nil || !cr.Writer {
		t.Fatalf("dispatcher: %+v (%v), want held", cr, err)
	}
	if host.readsMade() != 0 {
		t.Errorf("%d reads, want none with the base head unknown", host.readsMade())
	}
}

func TestFullSHAsIn(t *testing.T) {
	t.Parallel()
	a, b := strings.Repeat("a", 40), strings.Repeat("b", 64)
	got := fullSHAsIn("Review on " + a + ": Request changes\nsee " + b + ", " + a + " and abc123 or " + a + "f")
	if len(got) != 2 || got[0] != a || got[1] != b {
		t.Fatalf("fullSHAsIn = %v, want [%s %s]", got, a, b)
	}
}

// keepChangesAsked keeps, for movedBranchHost's pull request 1 at h1, a
// decision that says changes are asked on that head.
func keepChangesAsked(t *testing.T, app *Server) {
	t.Helper()
	a, _, ok := app.keptDecision("acme/app", 1)
	if !ok {
		a = mergeAnswer{Repo: "acme/app", PR: 1, Head: "h1", base: "main"}
	}
	a.changesAsked, a.changesAskedAt, a.changesAskedBy = true, dispatchNow.Add(-time.Minute), "lead"
	app.keepAnswer(a)
}

// Mergepace's own branch updates leave a pull request with changes asked
// alone (#1996): the dispatcher's catch-up, main turning green, the
// watchdog's no-fixer update and recovery's update_branch.
func TestBranchUpdatesLeaveChangesAskedAlone(t *testing.T) {
	t.Parallel()
	full := func(st *settings.Settings) { st.Mode = settings.ModeFull }
	paths := map[string]func(h *dispatchHost){
		"catch up": func(h *dispatchHost) {
			a, _, _ := h.app.keptDecision("acme/app", 1)
			p := codehost.Change{Number: 1, HeadSHA: "h1", Base: "main"}
			h.app.catchUpMoved(context.Background(), "acme/app", "acme", "app", []movedPull{{p: p, ans: a}}, nil, nil, nil)
		},
		"no fixer": func(h *dispatchHost) {
			h.app.updateNoFixer(context.Background(), "acme/app", []watchdogPull{{pr: 1, head: "h1"}})
		},
	}
	for name, run := range paths {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := movedBranchHost(t, full)
			run(h)
			if h.updateCalls() != 1 {
				t.Fatalf("without changes asked: %v, want one update", h.updates)
			}
			h = movedBranchHost(t, full)
			keepChangesAsked(t, h.app)
			run(h)
			if h.updateCalls() != 0 {
				t.Fatalf("with changes asked: updated %v", h.updates)
			}
		})
	}
	t.Run("main green", func(t *testing.T) {
		t.Parallel()
		h, green := redGreenHost(t, nil, 1)
		keepChangesAsked(t, h.app)
		h.app.updateAfterMainGreen(context.Background(), "acme/app", green)
		if h.updateCalls() != 0 || h.reruns() != 0 {
			t.Fatalf("with changes asked: updated %v, %d reruns", h.updates, h.reruns())
		}
	})
}

func TestRecoveryUpdateBranchLeavesChangesAskedAlone(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	s, db := actionServer(t, &now, nil)
	s.KeepPostedChecks(func() PostedCheckStore {
		return &fakePosted{checks: map[int]store.PostedCheck{4: {PR: 4, Head: "old"}}}
	})
	a := mergeAnswer{Repo: "acme/app", PR: 4, Head: "old", base: "main"}
	a.changesAsked, a.changesAskedAt, a.changesAskedBy = true, now.Add(-time.Minute), "lead"
	s.keepAnswer(a)
	refs := savedfacts.Refs{Heads: map[string]string{"PR #4": "old"}}
	findings := []watchdog.Finding{{Invariant: watchdog.FailingNoFixer, PR: 4, Head: "old", NeedsYou: "x"}}
	c := recovery.Candidate{Action: recovery.UpdateBranch, Target: "PR #4"}
	did, ok := s.recoveryAct(context.Background(), db, "acme/app", c, recovery.Facts{Now: now}.Key(c), recoveryWho, 5, refs, s.recoveryStillFn("acme/app", findings))
	if ok || !strings.Contains(did, changesAskedSkip) {
		t.Fatalf("%q %v, want it left alone for its builder", did, ok)
	}
}
