package web

import (
	"context"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/settings"
)

// approvedSite is unclaimedSite with #42's task (its branch, claude/x)
// claimed by an agent through Mergepace.
func approvedSite(t *testing.T, on bool) (*Server, *prHost) {
	t.Helper()
	app, h := unclaimedSite(t, on)
	app.Events.Add(events.Event{At: time.Now(), Repo: "acme/app", Kind: events.ClaimGranted, Agent: "builder-1", Task: "claude/x"})
	return app, h
}

// unclaimedSite is checkSite with #42 approved by a writer (rev), so the
// default rules allow it, and Mergepace merging turned on for the server
// when on is true. Nobody claimed its task, and the saved claim history
// is readable and empty.
func unclaimedSite(t *testing.T, on bool) (*Server, *prHost) {
	t.Helper()
	app, h := checkSite(t, "", "")
	h.mu.Lock()
	h.comments = `[{"body":"Review on abc123: Approve","user":{"login":"rev"}}]`
	h.mu.Unlock()
	app.Settings.Base.Merging.Enabled = on
	app.TaskClaims = func(context.Context, string, []string) ([]events.Event, error) { return nil, nil }
	return app, h
}

func merges(h *prHost) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.merges...)
}

// With merging on, an agent's pull request the rules allow is merged at
// exactly the decided commit, once: a repeated check doesn't try again.
func TestMergepaceMergesWhatTheRulesAllow(t *testing.T) {
	t.Parallel()

	app, h := approvedSite(t, true)
	app.runCheck(context.Background(), "acme/app", 42, 0)
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if got := merges(h); !reflect.DeepEqual(got, []string{"PUT squash abc123"}) {
		t.Fatalf("merges: %v", got)
	}
}

// Never when it's off, for what the rules don't allow, for a person's
// pull request, or when the repository's settings turn it off.
func TestMergepaceMergesOnlyWhenItShould(t *testing.T) {
	t.Parallel()

	app, h := approvedSite(t, false)
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if got := merges(h); len(got) != 0 {
		t.Errorf("off: merged %v", got)
	}

	app, h = approvedSite(t, true)
	h.mu.Lock()
	h.comments = `[]` // waits for a reviewer agent
	h.mu.Unlock()
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if got := merges(h); len(got) != 0 {
		t.Errorf("not allowed: merged %v", got)
	}

	app, h = approvedSite(t, true)
	h.mu.Lock()
	h.ci = "cancelled" // CI was stopped: run again, never merged
	h.mu.Unlock()
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if got := merges(h); len(got) != 0 {
		t.Errorf("CI stopped: merged %v", got)
	}

	app, h = approvedSite(t, true)
	app.Settings.Base.Agents.BranchPrefixes = []string{"bot/"} // claude/x is a person's branch now
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if got := merges(h); len(got) != 0 {
		t.Errorf("a person's pull request: merged %v", got)
	}

	app, h = approvedSite(t, true)
	off := false
	st := settings.From("acme/app", app.Settings.Base)
	st.MergepaceMerges = &off
	if err := app.Settings.Set(st); err != nil {
		t.Fatal(err)
	}
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if got := merges(h); len(got) != 0 {
		t.Errorf("turned off for the repository: merged %v", got)
	}
}

// The safety gates: never a draft, never without passing CI, never a
// fork's pull request (a person's, whatever its branch).
func TestMergepaceMergesGates(t *testing.T) {
	t.Parallel()

	for name, set := range map[string]func(h *prHost){
		"draft":       func(h *prHost) { h.draft = true },
		"CI failing":  func(h *prHost) { h.ci = "failure" },
		"CI pending":  func(h *prHost) { h.ci = "" },
		"from a fork": func(h *prHost) { h.headRepo, h.baseRepo = `{"full_name":"mallory/app"}`, `{"full_name":"acme/app"}` },
		// The rules count other apps' bots as agents, but Mergepace merges
		// only agents the repository names.
		"another app's bot": func(h *prHost) { h.author, h.ref = "renovate[bot]", "renovate/x" },
	} {
		app, h := approvedSite(t, true)
		h.mu.Lock()
		set(h)
		h.mu.Unlock()
		app.runCheck(context.Background(), "acme/app", 42, 0)
		if got := merges(h); len(got) != 0 {
			t.Errorf("%s: merged %v", name, got)
		}
	}
}

// A commit GitHub refuses (the head moved on: 409) isn't tried again at
// once; a missing permission (403) pauses the repository's merges.
func TestMergepaceMergesRefusals(t *testing.T) {
	t.Parallel()

	app, h := approvedSite(t, true)
	h.mu.Lock()
	h.mergeErr = http.StatusConflict
	h.mu.Unlock()
	app.runCheck(context.Background(), "acme/app", 42, 0)
	app.forgetPosted("acme/app", 42)
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if got := merges(h); len(got) != 1 {
		t.Fatalf("head moved on: %v", got)
	}

	app, h = approvedSite(t, true)
	h.mu.Lock()
	h.mergeErr = http.StatusForbidden
	h.mu.Unlock()
	app.runCheck(context.Background(), "acme/app", 42, 0)
	// Another commit of the same repository waits too.
	app.mergeAllowed(context.Background(), mergeAnswer{Repo: "acme/app", PR: 42, Head: "def456", CI: "passing",
		Decision: mergeAnswerAllowed(), byAgent: true, changesKnown: true, tasks: []string{"claude/x"}})
	if got := merges(h); len(got) != 1 {
		t.Fatalf("missing permission, tried again: %v", got)
	}
}

func mergeAnswerAllowed() mergerule.Decision { return mergerule.Decision{Allowed: true} }

// mergeAllowed's own gates, apart from the rules (which refuse most of
// these first): an allowed answer that is a draft, without passing CI, by
// a person or without a head is never merged.
func TestMergeAllowedOwnGates(t *testing.T) {
	t.Parallel()

	app, h := approvedSite(t, true)
	ok := mergeAnswer{Repo: "acme/app", PR: 42, Head: "abc123", CI: "passing", Decision: mergeAnswerAllowed(), byAgent: true, changesKnown: true, tasks: []string{"claude/x"}}
	for name, change := range map[string]func(a *mergeAnswer){
		"draft":       func(a *mergeAnswer) { a.Draft = true },
		"CI pending":  func(a *mergeAnswer) { a.CI = "pending" },
		"CI failing":  func(a *mergeAnswer) { a.CI = "failing" },
		"CI stopped":  func(a *mergeAnswer) { a.CI = "stopped" },
		"a person's":  func(a *mergeAnswer) { a.byAgent = false },
		"no head":     func(a *mergeAnswer) { a.Head = "" },
		"not allowed": func(a *mergeAnswer) { a.Allowed = false },
	} {
		a := ok
		change(&a)
		app.mergeAllowed(context.Background(), a)
		if got := merges(h); len(got) != 0 {
			t.Fatalf("%s: merged %v", name, got)
		}
	}
	app.mergeAllowed(context.Background(), ok)
	if got := merges(h); len(got) != 1 {
		t.Fatalf("allowed: %v", got)
	}
}

// The revert Mergepace itself opened to undo a merge names no task, and merges
// once the rules allow it like any change. Only Mergepace's own record of
// opening it counts, never a title, a label or an older repository's record
// (#1616).
func TestMergesItsOwnUndo(t *testing.T) {
	t.Parallel()
	undid := func(kind, revert string, ago time.Duration) func(*testing.T, *Server, *prHost) {
		return func(_ *testing.T, app *Server, _ *prHost) {
			app.Events.Add(events.Event{At: app.Now().Add(-ago), Repo: "acme/app", Kind: kind, PR: 41, Detail: revert})
		}
	}
	and := func(set func(h *prHost)) func(*testing.T, *Server, *prHost) {
		return func(t *testing.T, app *Server, h *prHost) {
			undid(events.MergeUndone, "42", time.Hour)(t, app, h)
			h.mu.Lock()
			defer h.mu.Unlock()
			set(h)
		}
	}
	for name, tc := range map[string]struct {
		change func(*testing.T, *Server, *prHost)
		merges bool
	}{
		"a person pressed Undo":     {undid(events.MergeUndone, "42", time.Hour), true},
		"Mergepace undid it itself": {undid(events.AutoReverted, "42", time.Hour), true},
		"only looks like one":       {func(*testing.T, *Server, *prHost) {}, false},
		"another one's record":      {undid(events.MergeUndone, "43", time.Hour), false},
		"an older repository's record": {func(t *testing.T, app *Server, h *prHost) {
			app.RepoIDs = createdAt(t, app.Now().Add(-time.Minute))
			undid(events.MergeUndone, "42", time.Hour)(t, app, h)
		}, false},
		"tests failing": {and(func(h *prHost) { h.ci = "failure" }), false},
		"no review yet": {and(func(h *prHost) { h.comments = `[]` }), false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			app, h := landSite(t, "")
			app.Settings.Base.Merging.LandLabel = ""
			h.mu.Lock()
			h.ref, h.labels = "revert-41-main", []string{undoLabel}
			h.mu.Unlock()
			tc.change(t, app, h)
			app.runCheck(context.Background(), "acme/app", 42, 0)
			if got := len(merges(h)) == 1; got != tc.merges {
				ans, _, _ := app.keptDecision("acme/app", 42)
				t.Errorf("merged %v, want %v (%s %s)", got, tc.merges, ans.Why, ans.mergeHeld)
			}
		})
	}
}
