package web

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/store"
)

// endSite is checkSite whose code host records the checks posted, with a
// public address so the checks carry their links.
func endSite(t *testing.T) (*Server, *reporterHost) {
	t.Helper()
	app, _ := checkSite(t, "", "")
	withPublicURL(t, app)
	h := &reporterHost{}
	app.RevertHost = h
	return app, h
}

func (h *reporterHost) checks() []codehost.Check {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]codehost.Check(nil), h.posted...)
}

// A merged or closed pull request's check ends once, in one write that
// reads nothing first, linking to its page: "Merged" passes only where the
// last result on that same head already let it merge; every other end
// fails, so it never lets another pull request on the commit through (#366).
func TestEndCheckSaysMergedOrClosed(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		name         string
		head, status string // what was posted last
		merged       bool
		title        string
		state        codehost.CheckState
	}{
		{"merged on its yes", "abc123", "success", true, checkMergedTitle, codehost.CheckPass},
		{"merged while waiting", "abc123", "in_progress", true, checkMergedTitle, codehost.CheckFail},
		{"merged on a failure", "abc123", "failure", true, checkMergedTitle, codehost.CheckFail},
		{"merged, yes on another head", "old999", "success", true, checkMergedTitle, codehost.CheckFail},
		{"closed on a yes", "abc123", "success", false, checkClosedTitle, codehost.CheckFail},
		{"closed while waiting", "abc123", "in_progress", false, checkClosedTitle, codehost.CheckFail},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			app, h := endSite(t)
			yes := &fakeYes{}
			app.KeepMergeYes(func() MergeYesStore { return yes })
			if c.status == "success" {
				if err := yes.SaveMergeYes(context.Background(), "acme/app", 42, c.head, "s1"); err != nil {
					t.Fatal(err)
				}
			}
			decidedHere(app, "acme/app", 42, c.head, c.status, app.Now())
			app.endCheck(context.Background(), "acme/app", 42, "abc123", c.merged)
			got := h.checks()
			if len(got) != 1 {
				t.Fatalf("posted %d checks, want 1: %+v", len(got), got)
			}
			if got[0].Title != c.title || got[0].State != c.state || !got[0].Fresh || h.headSHA[0] != "abc123" {
				t.Errorf("posted %+v on %s, want %q %s, fresh, on abc123", got[0], h.headSHA[0], c.title, c.state)
			}
			if got[0].URL != "https://merge.example/r/acme/app/pr/42" || !strings.Contains(got[0].Summary, "**Next:** nothing to do.") {
				t.Errorf("link %q, summary %q", got[0].URL, got[0].Summary)
			}
			if h.repos != 1 {
				t.Errorf("read the repository %d times, want once (its ID)", h.repos)
			}
			if rows := yes.list("acme/app"); len(rows) != 0 {
				t.Errorf("the saved yes was kept: %+v", rows)
			}
			// The same delivery again posts nothing more.
			app.endCheck(context.Background(), "acme/app", 42, "abc123", c.merged)
			if n := len(h.checks()); n != 1 {
				t.Errorf("ended again: %d posts", n)
			}
		})
	}
}

// Ended once is ended for every server copy: what was posted is saved, so
// another copy (or a restart) given the same delivery posts nothing.
func TestEndCheckOnceAcrossCopies(t *testing.T) {
	t.Parallel()

	app, h := endSite(t)
	db := &memPosted{rows: map[string]store.PostedCheck{}}
	app.KeepPostedChecks(func() PostedCheckStore { return db })
	decidedHere(app, "acme/app", 42, "abc123", "in_progress", app.Now())
	app.endCheck(context.Background(), "acme/app", 42, "abc123", false)
	restartChecks(app)
	app.endCheck(context.Background(), "acme/app", 42, "abc123", false)
	if got := h.checks(); len(got) != 1 || got[0].Title != checkClosedTitle {
		t.Errorf("posted %+v, want one %q", got, checkClosedTitle)
	}
}

// A pull request whose check was never posted (an old one) is left as it
// is, and so is a commit another open pull request has as its head: its
// own result stays there.
func TestEndCheckLeavesOthersAsTheyAre(t *testing.T) {
	t.Parallel()

	app, h := endSite(t)
	app.endCheck(context.Background(), "acme/app", 42, "abc123", true)
	decidedHere(app, "acme/app", 42, "abc123", "in_progress", app.Now())
	decidedHere(app, "acme/app", 43, "abc123", "in_progress", app.Now())
	app.endCheck(context.Background(), "acme/app", 42, "abc123", false)
	if got := h.checks(); len(got) != 0 {
		t.Errorf("posted %+v, want nothing", got)
	}
	// The other pull request's check ended too: the commit is free.
	decidedHere(app, "acme/app", 43, "abc123", checkEndedClosed, app.Now())
	app.endCheck(context.Background(), "acme/app", 42, "abc123", false)
	if got := h.checks(); len(got) != 1 {
		t.Errorf("posted %+v, want one end", got)
	}
}

// A closed pull request opened again is decided again, and that result is
// posted over "Closed without merging"; until then the closed one fails.
func TestReopenedPullIsDecidedAgain(t *testing.T) {
	t.Parallel()

	app, h := endSite(t)
	decidedHere(app, "acme/app", 42, "abc123", "success", app.Now())
	app.endCheck(context.Background(), "acme/app", 42, "abc123", false)
	if got := h.checks(); len(got) != 1 || got[0].State != codehost.CheckFail {
		t.Fatalf("closed: %+v", got)
	}
	if wait, res := app.postCheck(context.Background(), "acme/app", 42, 0, false); wait != 0 || res != checkPostOK {
		t.Fatalf("reopened: postCheck = %v, %v; want posted", wait, res)
	}
	got := h.checks()
	if len(got) != 2 || got[1].Title == checkClosedTitle {
		t.Errorf("reopened: %+v, want its new decision", got)
	}
}

// No hold after a settings change posts "The rules changed" on a pull
// request whose check ended, whether this copy remembers it or only the
// database does; its saved yes is forgotten.
func TestEndedCheckIsNotHeld(t *testing.T) {
	t.Parallel()

	for _, restart := range []bool{false, true} {
		app, h := endSite(t)
		yes := &fakeYes{}
		app.KeepMergeYes(func() MergeYesStore { return yes })
		db := &memPosted{rows: map[string]store.PostedCheck{}}
		app.KeepPostedChecks(func() PostedCheckStore { return db })
		decidedHere(app, "acme/app", 42, "abc123", "success", app.Now())
		app.endCheck(context.Background(), "acme/app", 42, "abc123", true)
		// A yes saved meanwhile by a decision read just before the merge.
		if err := yes.SaveMergeYes(context.Background(), "acme/app", 42, "abc123", "s1"); err != nil {
			t.Fatal(err)
		}
		if restart {
			restartChecks(app)
		}
		held, err := app.holdPosted(context.Background(), "acme/app")
		if err != nil || len(held) != 0 {
			t.Errorf("restart %v: held %v, %v; want none", restart, held, err)
		}
		if got := h.checks(); len(got) != 1 || got[0].Title != checkMergedTitle {
			t.Errorf("restart %v: posted %+v, want only %q", restart, got, checkMergedTitle)
		}
		if rows := yes.list("acme/app"); len(rows) != 0 {
			t.Errorf("restart %v: the saved yes was kept: %+v", restart, rows)
		}
	}
}

// "Waiting: rules changed, checking again" links to the pull request's page, as
// every other result does.
func TestHoldLinksToThePullRequest(t *testing.T) {
	t.Parallel()

	app, h := endSite(t)
	if err := app.holdOne(context.Background(), postedCheck{repo: "acme/app", pr: 42, head: "abc123"}, false, time.Time{}); err != nil {
		t.Fatal(err)
	}
	got := h.checks()
	if len(got) != 1 || got[0].Title != rulesChangedTitle || got[0].URL != "https://merge.example/r/acme/app/pr/42" ||
		!strings.Contains(got[0].Summary, "[Why it waits](https://merge.example/r/acme/app/pr/42)") {
		t.Errorf("posted %+v", got)
	}
}
