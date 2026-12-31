package web

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/stuck"
)

func TestRepoFactsWaitingReviewAndReadyToMerge(t *testing.T) {
	t.Parallel()

	h := newDispatchHost(t)
	h.set(func() {
		h.pulls = []string{
			agentPull(1, "h1", -time.Hour), agentPull(2, "h2", -time.Hour), agentPull(3, "h3", -time.Hour),
			agentPull(4, "h4", -time.Hour), agentPull(5, "h5", -time.Hour),
			// A person's pull request whose rule doesn't ask for a reviewer agent (below) starts nothing.
			`{"number":6,"state":"open","updated_at":"` + dts(-time.Hour) + `","head":{"ref":"feature/x","sha":"h6","repo":{"full_name":"acme/app"}},"base":{"ref":"main","repo":{"full_name":"acme/app"}},"user":{"login":"alex"}}`,
		}
	})
	h.app.keepAnswer(answer(1, "h1", github.ChecksPassing, mergerule.ReviewerAgent, false)) // waits for a reviewer
	h.app.keepAnswer(answer(2, "h2", github.ChecksPassing, mergerule.AgentMerges, true))    // ready to merge
	h.app.keepAnswer(answer(3, "h3", github.ChecksPending, mergerule.ReviewerAgent, false)) // CI not done
	h.app.keepAnswer(answer(4, "old", github.ChecksPassing, mergerule.ReviewerAgent, false))
	h.app.keepAnswer(answer(5, "h5", github.ChecksPassing, mergerule.People, false)) // people, not agents
	h.app.keepAnswer(answer(6, "h6", github.ChecksPassing, mergerule.People, false))

	f := h.facts(t)
	if len(f.WaitingReview) != 1 || f.WaitingReview[0] != (dispatch.PRHead{PR: 1, Head: "h1"}) {
		t.Fatalf("waiting review: %+v", f.WaitingReview)
	}
	if len(f.ReadyToMerge) != 1 || f.ReadyToMerge[0] != (dispatch.PRHead{PR: 2, Head: "h2"}) {
		t.Fatalf("ready to merge: %+v", f.ReadyToMerge)
	}

	// A reviewer approves #1's head: no longer waiting.
	h.app.keepAnswer(answer(1, "h1", github.ChecksPassing, mergerule.ReviewerAgent, true))
	if f = h.facts(t); len(f.WaitingReview) != 0 {
		t.Fatalf("approved, still waiting: %+v", f.WaitingReview)
	}
	// #1 isn't ready for the agent to merge either: its rule needs a reviewer, who merges. #2 still is.
	if len(f.ReadyToMerge) != 1 || f.ReadyToMerge[0].PR != 2 {
		t.Fatalf("ready to merge after the approval: %+v", f.ReadyToMerge)
	}

	// A new push to #1 drops its kept decision (webhook → queueCheck).
	h.app.keepAnswer(answer(1, "h1", github.ChecksPassing, mergerule.ReviewerAgent, false))
	h.app.queueCheck("acme/app", 1)
	if f = h.facts(t); len(f.WaitingReview) != 0 {
		t.Fatalf("a dropped decision still counts: %+v", f.WaitingReview)
	}

	// A kept decision older than dispatchFreshFor isn't used.
	h.app.keepAnswer(answer(1, "h1", github.ChecksPassing, mergerule.ReviewerAgent, false))
	h.app.Now = func() time.Time { return dispatchNow.Add(dispatchFreshFor + time.Minute) }
	if f, _ = h.app.RepoFacts(context.Background(), "acme/app"); len(f.WaitingReview) != 0 {
		t.Fatalf("an old decision still counts: %+v", f.WaitingReview)
	}
}

func TestRepoFactsReviewsReadError(t *testing.T) {
	t.Parallel()

	h := newDispatchHost(t)
	h.set(func() {
		h.pulls = []string{agentPull(1, "h1", -time.Hour)}
		h.reviews[1] = `[{"state":"CHANGES_REQUESTED","commit_id":"h1","user":{"login":"rev"},"submitted_at":"` + dts(-time.Hour) + `"}]`
		h.bodies[1] = "No issue here."
		h.failing["reviews"] = true
	})
	if f := h.facts(t); len(f.ChangesRequested) != 0 {
		t.Fatalf("changes requested without reading the reviews: %+v", f.ChangesRequested)
	}
	h.set(func() { h.failing["reviews"] = false })
	if f := h.facts(t); len(f.ChangesRequested) != 1 || f.ChangesRequested[0].Task != "claude/1-x" {
		t.Fatalf("after the read works: %+v", f.ChangesRequested)
	}
}

// When the lookups run out before a newer comment is checked, the answer
// isn't decided from the review alone: nothing is kept, and the next run
// finishes it. Another writer's newer "Approve" comment doesn't lift the
// review's request then (#2400): only its author's own would.
func TestRepoFactsUncheckedCommentDoesntLeaveReviewAlone(t *testing.T) {
	t.Parallel()

	h := newDispatchHost(t)
	h.set(func() {
		// #1–#10 use up the lookups, each with its own reviewer.
		for n := 1; n <= 10; n++ {
			login := fmt.Sprintf("rev%d", n)
			h.pulls = append(h.pulls, agentPull(n, fmt.Sprintf("h%d", n), -time.Hour))
			h.bodies[n] = fmt.Sprintf("Closes #%d", 100+n)
			h.perms[login] = "write"
			h.notes[n] = "[" + note(login, verdictNote(fmt.Sprintf("h%d", n), "Request changes"), -30*time.Minute, false) + "]"
		}
		// #11: changes asked by review, then approved by another writer's
		// comment past the lookups.
		h.pulls = append(h.pulls, agentPull(11, "h11", -time.Hour))
		h.bodies[11] = "Closes #111"
		h.perms["late"] = "write"
		h.reviews[11] = `[{"state":"CHANGES_REQUESTED","commit_id":"h11","user":{"login":"rev1"},"submitted_at":"` + dts(-2*time.Hour) + `"}]`
		h.notes[11] = "[" + note("late", verdictNote("h11", "Approve"), -time.Hour, false) + "]"
	})
	for run := 1; run <= 2; run++ {
		f := h.facts(t)
		var got *dispatch.ChangeRequest
		for _, c := range f.ChangesRequested {
			if c.PR == 11 {
				got = &c
			}
		}
		// Only rev1 can withdraw rev1's request, and rev1 is known (#1),
		// so the comment that couldn't be looked up in run 1 can't lift
		// it: held from run 1 (fail closed), as on main.
		if got == nil || !got.Writer || got.ReviewID != "rev1@"+dts(-2*time.Hour) || len(f.ChangesRequested) != 11 {
			t.Fatalf("run %d: #11's review request, held, among 11: %+v (%d)", run, got, len(f.ChangesRequested))
		}
	}
	if got := h.read("permission"); got != 10 {
		t.Fatalf("%d permission lookups, want 10 (rev1–rev10 once; run 1's held reading of #11 is kept, briefly)", got)
	}
}

// When the lookups run out on the very review that held the head last run
// (#1–#10 use them up first) and it isn't the newest review, that request
// isn't known this run: the last answer stands, so its builder keeps being
// sent.
func TestRepoFactsRanOutKeepsHeldReview(t *testing.T) {
	t.Parallel()

	h := newDispatchHost(t)
	h.set(func() {
		h.pulls = []string{agentPull(11, "h11", -3*time.Hour)}
		h.bodies[11] = "Closes #111"
		h.perms["asker"] = "write"
		h.reviews[11] = `[{"state":"CHANGES_REQUESTED","commit_id":"h11","user":{"login":"asker"},"submitted_at":"` + dts(-4*time.Hour) + `"}]`
	})
	want := "asker@" + dts(-4*time.Hour)
	held := func(f dispatch.RepoFacts) *dispatch.ChangeRequest {
		for _, c := range f.ChangesRequested {
			if c.PR == 11 {
				return &c
			}
		}
		return nil
	}
	if got := held(h.facts(t)); got == nil || !got.Writer || got.ReviewID != want {
		t.Fatalf("run 1: #11's review request, held: %+v", got)
	}
	h.set(func() {
		var pulls []string
		for n := 1; n <= 10; n++ {
			login := fmt.Sprintf("rev%d", n)
			pulls = append(pulls, agentPull(n, fmt.Sprintf("h%d", n), -time.Hour))
			h.bodies[n] = fmt.Sprintf("Closes #%d", 100+n)
			h.perms[login] = "write"
			h.notes[n] = "[" + note(login, verdictNote(fmt.Sprintf("h%d", n), "Request changes"), -30*time.Minute, false) + "]"
		}
		// #11 is updated, so it is read again, but still checked after
		// the others: someone else approved, which doesn't lift the
		// request (#2400) but makes it no longer the newest review.
		h.pulls = append(pulls, agentPull(11, "h11", -2*time.Hour))
		h.perms["other"] = "write"
		h.reviews[11] = `[{"state":"CHANGES_REQUESTED","commit_id":"h11","user":{"login":"asker"},"submitted_at":"` + dts(-4*time.Hour) + `"},
			{"state":"APPROVED","commit_id":"h11","user":{"login":"other"},"submitted_at":"` + dts(-3*time.Hour) + `"}]`
	})
	if got := held(h.facts(t)); got == nil || !got.Writer || got.ReviewID != want {
		t.Fatalf("run 2: #11's request dropped when its lookup ran out: %+v", got)
	}
}

// A pull request waiting for a review whose task an agent still holds is
// marked TaskHeld (reviewers skip it, so none is started for it); without
// claims its task isn't read at all.
func TestRepoFactsWaitingReviewTaskHeld(t *testing.T) {
	t.Parallel()

	h := newDispatchHost(t)
	h.set(func() {
		h.pulls = []string{agentPull(1, "h1", -time.Hour), agentPull(2, "h2", -time.Hour)}
		h.bodies[1], h.bodies[2] = "Closes #148", "Closes #149"
	})
	h.app.keepAnswer(answer(1, "h1", github.ChecksPassing, mergerule.ReviewerAgent, false))
	h.app.keepAnswer(answer(2, "h2", github.ChecksPassing, mergerule.ReviewerAgent, false))
	f := h.facts(t)
	if len(f.WaitingReview) != 2 || f.WaitingReview[0].TaskHeld || f.WaitingReview[1].TaskHeld {
		t.Fatalf("no claims: %+v", f.WaitingReview)
	}
	pulls := h.read("pull")
	if _, err := h.leases.Grant("acme/app", "builder-1", "#148", []string{"a.go"}, time.Hour, dispatchNow); err != nil {
		t.Fatal(err)
	}
	f = h.facts(t)
	if len(f.WaitingReview) != 2 || !f.WaitingReview[0].TaskHeld || f.WaitingReview[1].TaskHeld {
		t.Fatalf("#148 claimed: %+v", f.WaitingReview)
	}
	if h.read("pull") == pulls {
		t.Fatal("the tasks weren't read once claims existed")
	}
}

// A pull request waiting for a review whose task can't be read is left out
// of WaitingReview for that run but named in UnreadTask (a hold line), and
// the next run reads its task again (#787).
func TestRepoFactsWaitingReviewUnreadTask(t *testing.T) {
	t.Parallel()

	h := newDispatchHost(t)
	h.set(func() {
		h.pulls = []string{agentPull(1, "h1", -time.Hour), agentPull(2, "h2", -time.Hour)}
		h.bodies[1], h.bodies[2] = "Closes #148", "Closes #149"
		h.failing["pull"] = true
	})
	h.app.keepAnswer(answer(1, "h1", github.ChecksPassing, mergerule.ReviewerAgent, false))
	h.app.keepAnswer(answer(2, "h2", github.ChecksPassing, mergerule.ReviewerAgent, false))
	if _, err := h.leases.Grant("acme/app", "builder-1", "#7", []string{"a.go"}, time.Hour, dispatchNow); err != nil {
		t.Fatal(err)
	}
	f := h.facts(t)
	if len(f.WaitingReview) != 0 || !slices.Equal(f.UnreadTask, []dispatch.UnreadPR{{PR: 1}, {PR: 2}}) {
		t.Fatalf("tasks unreadable: waiting %+v, unread %v", f.WaitingReview, f.UnreadTask)
	}
	d := dispatch.Decide(dispatch.Facts{Now: dispatchNow, RepoFacts: f, StartFacts: dispatch.StartFacts{Budget: 10}})
	var held []string
	for _, x := range d.Held {
		held = append(held, x.Why)
	}
	want := "#1 waits for a review, but its task couldn't be read; Mergepace reads it again next run."
	if !slices.Contains(held, want) {
		t.Fatalf("held %q; want %q", held, want)
	}
	h.set(func() { h.failing["pull"] = false })
	f = h.facts(t)
	if len(f.WaitingReview) != 2 || len(f.UnreadTask) != 0 {
		t.Fatalf("next run: waiting %+v, unread %v", f.WaitingReview, f.UnreadTask)
	}
}

// The dispatcher lists the open pull requests once per run: the router's
// snapshot answers both its status and its pull requests (#573 step 6).
func TestRepoFactsListsOpenPullsOnce(t *testing.T) {
	t.Parallel()

	h := newDispatchHost(t)
	h.set(func() { h.pulls = []string{agentPull(5, "a1", -time.Hour)} })
	h.facts(t)
	if n := h.read("open"); n != 1 {
		t.Fatalf("one dispatcher run listed the open pull requests %d times, want 1", n)
	}
}

// The facts carry "Reviewers at once" and the open review hand-outs (#664).
func TestRepoFactsReviewParallelAndHandouts(t *testing.T) {
	t.Parallel()

	h := newDispatchHost(t)
	h.app.Now = func() time.Time { return dispatchNow }
	h.app.Settings = &settings.Store{Base: h.app.Config}
	if f := h.facts(t); f.ReviewParallel != settings.DefaultReviewParallel || len(f.Handouts) != 0 {
		t.Fatalf("defaults: %d reviewers, hand-outs %+v", f.ReviewParallel, f.Handouts)
	}
	st := settings.From("acme/app", h.app.Settings.Base)
	st.ReviewParallel, st.UpdatedAt = 4, dispatchNow
	if err := h.app.Settings.Set(st); err != nil {
		t.Fatal(err)
	}
	h.app.Events.Add(dispatch.HandoutEvent("acme/app", dispatch.Handout{PR: 3, Head: "h3", Agent: "octo/rev", At: dispatchNow.Add(-5 * time.Minute)}))
	h.app.Events.Add(dispatch.HandoutEvent("acme/app", dispatch.Handout{PR: 4, Head: "h4", Agent: "octo/rev-2", At: dispatchNow.Add(-dispatch.HandoutIdle)}))
	f := h.facts(t)
	if f.ReviewParallel != 4 || len(f.Handouts) != 1 || f.Handouts[0].PR != 3 {
		t.Fatalf("saved setting and one open hand-out: %d reviewers, hand-outs %+v", f.ReviewParallel, f.Handouts)
	}
	// A review from an account whose write access isn't confirmed doesn't
	// free the head for rule 3 (#761, item 4).
	h.app.Events.Add(events.Event{At: dispatchNow.Add(-time.Minute), Repo: "acme/app", Kind: events.Review, PR: 3, Agent: "passer-by", Detail: "approved h3"})
	if f := h.facts(t); len(f.Handouts) != 1 || f.Handouts[0].PR != 3 {
		t.Fatalf("a drive-by review ended the hand-out: %+v", f.Handouts)
	}
}

// A head that a review that counts asks changes on is marked ChangesAsked,
// so rule 3 starts no reviewer for it, and Stuck now shows it as
// changes_not_fixed, not review_not_started (#664). A request for changes
// from an account without write access (the merge check's trusted reading
// finds none) holds nothing, and a later approval releases the head.
func TestRepoFactsChangesAskedHoldsReviewers(t *testing.T) {
	t.Parallel()

	h := newDispatchHost(t)
	asked := dispatchNow.Add(-3 * time.Hour)
	h.set(func() {
		h.pulls = []string{agentPull(1, "h1", -time.Hour), agentPull(2, "h2", -time.Hour)}
		// #1: a writer asks for changes on its head.
		h.reviews[1] = `[{"state":"CHANGES_REQUESTED","commit_id":"h1","user":{"login":"rev"},"submitted_at":"` + asked.Format(time.RFC3339) + `"}]`
		h.bodies[1] = "Closes #12"
		// #2: an account that can only read the repository asks.
		h.reviews[2] = `[{"state":"CHANGES_REQUESTED","commit_id":"h2","user":{"login":"reader"},"submitted_at":"` + asked.Format(time.RFC3339) + `"}]`
		h.bodies[2] = "Closes #13"
		h.perms["rev"], h.perms["reader"] = "write", "read"
	})
	// The merge check's trusted reading: rev's request counts on #1;
	// reader's on #2 doesn't.
	a1 := answer(1, "h1", github.ChecksPassing, mergerule.ReviewerAgent, false)
	a1.changesAsked, a1.changesAskedAt = true, asked
	h.app.keepAnswer(a1)
	h.app.keepAnswer(answer(2, "h2", github.ChecksPassing, mergerule.ReviewerAgent, false))

	f := h.facts(t)
	if len(f.WaitingReview) != 2 || !f.WaitingReview[0].ChangesAsked || f.WaitingReview[1].ChangesAsked {
		t.Fatalf("waiting review: %+v, want #1 held by the writer's request, #2 not", f.WaitingReview)
	}
	starts := dispatch.Decide(dispatch.Facts{Now: dispatchNow, RepoFacts: f, StartFacts: dispatch.StartFacts{Budget: 24,
		Launchers: map[dispatch.Role]int{dispatch.RoleBuilder: 1, dispatch.RoleReviewer: 1}}})
	for _, st := range starts.Starts {
		if st.Rule == dispatch.RuleReview && st.PR != 2 {
			t.Fatalf("starts: %+v, want a reviewer for #2 only", starts)
		}
	}
	if len(starts.Starts) == 0 || starts.Starts[0].Rule != dispatch.RuleReview {
		t.Fatalf("starts: %+v, want a reviewer for #2", starts)
	}

	// Stuck now says why #1 waits: changes asked, not "no reviewer started".
	items := h.app.stuckNow(context.Background(), "acme/app", route.Status{InFlight: []route.InFlight{{Source: "PR #1", PR: 1}}}, nil)
	var kinds []string
	for _, it := range items {
		if it.Ref == "PR #1" {
			kinds = append(kinds, it.Kind)
		}
	}
	if len(kinds) != 1 || kinds[0] != stuck.ChangesNotFixed {
		t.Fatalf("stuck for #1: %v, want changes_not_fixed", kinds)
	}

	// rev approves the same head later: the request no longer stands (the
	// merge check reads again, and so does the dispatcher), and #1 waits for
	// a reviewer again.
	h.set(func() {
		h.pulls[0] = agentPull(1, "h1", -time.Minute)
		h.reviews[1] = `[{"state":"CHANGES_REQUESTED","commit_id":"h1","user":{"login":"rev"},"submitted_at":"` + asked.Format(time.RFC3339) + `"},
			{"state":"APPROVED","commit_id":"h1","user":{"login":"rev"},"submitted_at":"` + dts(-time.Minute) + `"}]`
	})
	h.app.keepAnswer(answer(1, "h1", github.ChecksPassing, mergerule.ReviewerAgent, false))
	if f = h.facts(t); len(f.WaitingReview) != 2 || f.WaitingReview[0].ChangesAsked {
		t.Fatalf("after the approval: %+v, want #1 no longer held", f.WaitingReview)
	}

	// Even a kept reading that still says asked doesn't hold the head once
	// the dispatcher's newer reading finds the request withdrawn (Stuck now
	// would show nothing asked either).
	a1.Checked = dispatchNow.Add(-time.Second)
	h.app.keepAnswer(a1)
	if f = h.facts(t); f.WaitingReview[0].ChangesAsked {
		t.Fatalf("stale reading held the head: %+v", f.WaitingReview)
	}
}

// #845: the merge check's kept reading can miss a request for changes (it
// is best-effort, and a comment doesn't make the check run again). The
// dispatcher's own reading still holds the head: here the pull request's
// author, who has write access, asked for changes twice in comments, as on
// #768. No reviewer starts, a builder is started for the changes, and Stuck
// now shows changes_not_fixed.
func TestRepoFactsDispatcherReadingHoldsReviewers(t *testing.T) {
	t.Parallel()

	h := newDispatchHost(t)
	h.set(func() {
		h.pulls = []string{agentPull(1, "h1", -time.Hour)}
		h.bodies[1] = "Closes #12"
		h.perms["alex"] = "admin"
		h.notes[1] = "[" + noteAs("alex", "OWNER", verdictNote("h1", "Request changes"), -3*time.Hour, false) + "," +
			noteAs("alex", "OWNER", verdictNote("h1", "Request changes"), -3*time.Hour+time.Second, false) + "]"
	})
	// The kept decision says nothing about changes asked.
	h.app.keepAnswer(answer(1, "h1", github.ChecksPassing, mergerule.ReviewerAgent, false))

	f := h.facts(t)
	if len(f.WaitingReview) != 1 || !f.WaitingReview[0].ChangesAsked {
		t.Fatalf("waiting review: %+v, want #1 held by the author's request", f.WaitingReview)
	}
	if len(f.ChangesRequested) != 1 || f.ChangesRequested[0].PR != 1 {
		t.Fatalf("changes requested: %+v, want #1", f.ChangesRequested)
	}
	d := dispatch.Decide(dispatch.Facts{Now: dispatchNow, RepoFacts: f, StartFacts: dispatch.StartFacts{Budget: 24,
		Launchers: map[dispatch.Role]int{dispatch.RoleBuilder: 1, dispatch.RoleReviewer: 1}}})
	if len(d.Starts) != 1 || d.Starts[0].Rule != dispatch.RuleChanges || d.Starts[0].PR != 1 {
		t.Fatalf("starts: %+v, want only a builder for #1's requested changes", d.Starts)
	}

	items := h.app.stuckNow(context.Background(), "acme/app", route.Status{InFlight: []route.InFlight{{Source: "PR #1", PR: 1}}}, nil)
	var kinds []string
	for _, it := range items {
		if it.Ref == "PR #1" {
			kinds = append(kinds, it.Kind)
		}
	}
	if len(kinds) != 1 || kinds[0] != stuck.ChangesNotFixed {
		t.Fatalf("stuck for #1: %v, want changes_not_fixed", kinds)
	}
}

// #2703: "Review on <head>: Approve" then "Second review on <head>:
// Request changes" holds the head and starts a builder at once, not
// another reviewer.
func TestRepoFactsSecondReviewRequestChangesStartsBuilder(t *testing.T) {
	t.Parallel()

	h := newDispatchHost(t)
	h.set(func() {
		h.pulls = []string{agentPull(1, "h1", -time.Hour)}
		h.bodies[1] = "Closes #12"
		h.perms["rev"] = "write"
		h.notes[1] = "[" + note("rev", verdictNote("h1", "Approve"), -40*time.Minute, false) + "," +
			note("rev", secondNote("Second", "h1", "Request changes"), -39*time.Minute, false) + "]"
	})
	// The kept decision says nothing about changes asked.
	h.app.keepAnswer(answer(1, "h1", github.ChecksPassing, mergerule.ReviewerAgent, false))
	f := h.facts(t)
	if len(f.ChangesRequested) != 1 || f.ChangesRequested[0].PR != 1 || !f.ChangesRequested[0].Writer {
		t.Fatalf("changes requested: %+v, want #1", f.ChangesRequested)
	}
	if len(f.WaitingReview) != 1 || !f.WaitingReview[0].ChangesAsked {
		t.Fatalf("waiting review: %+v, want #1 held by the second review", f.WaitingReview)
	}
	d := dispatch.Decide(dispatch.Facts{Now: dispatchNow, RepoFacts: f, StartFacts: dispatch.StartFacts{Budget: 24,
		Launchers: map[dispatch.Role]int{dispatch.RoleBuilder: 1, dispatch.RoleReviewer: 1}}})
	if len(d.Starts) != 1 || d.Starts[0].Rule != dispatch.RuleChanges || d.Starts[0].PR != 1 {
		t.Fatalf("starts: %+v, want only a builder for #1's requested changes", d.Starts)
	}
}

// #2703: only a request for changes is read with a word before "review":
// "Second review on <head>: Approve" counts for nothing, and an edited
// "Second review …" line, one in a code block, one with two words before
// "review" or one on another head asks for nothing, and an edited one
// lifts no older request.
func TestRepoFactsSecondReviewOnlyRequestChanges(t *testing.T) {
	t.Parallel()

	h := newDispatchHost(t)
	h.set(func() {
		for n := 1; n <= 7; n++ {
			h.pulls = append(h.pulls, agentPull(n, fmt.Sprintf("h%d", n), -time.Hour))
			h.bodies[n] = fmt.Sprintf("Closes #%d", 10+n)
		}
		h.perms["rev"], h.perms["rev2"] = "write", "write"
		// #1: changes asked, then "Second review …: Approve": it doesn't lift them.
		h.notes[1] = "[" + note("rev", verdictNote("h1", "Request changes"), -2*time.Hour, false) + "," +
			note("rev2", secondNote("Second", "h1", "Approve"), -time.Hour, false) + "]"
		// #2: an edited second review asks for nothing.
		h.notes[2] = "[" + note("rev", secondNote("Second", "h2", "Request changes"), -time.Hour, true) + "]"
		// #3: in a code block.
		h.notes[3] = "[" + note("rev", "```\nSecond review on h3: Request changes\n```", -time.Hour, false) + "]"
		// #4: two words before "review".
		h.notes[4] = "[" + note("rev", secondNote("A second", "h4", "Request changes"), -time.Hour, false) + "]"
		// #5: on another head.
		h.notes[5] = "[" + note("rev", secondNote("Second", "h0", "Request changes"), -time.Hour, false) + "]"
		// #6: "Third review", by a writer: asks.
		h.notes[6] = "[" + note("rev2", secondNote("Third", "h6", "Request changes"), -time.Hour, false) + "]"
		// #7: changes asked, then a newer edited second review: it is no
		// verdict, so it doesn't lift the request (an edited verdict would).
		h.notes[7] = "[" + note("rev", verdictNote("h7", "Request changes"), -2*time.Hour, false) + "," +
			note("rev2", secondNote("Second", "h7", "Request changes"), -time.Hour, true) + "]"
	})
	f := h.facts(t)
	if len(f.ChangesRequested) != 3 || f.ChangesRequested[0].PR != 1 || f.ChangesRequested[1].PR != 6 || f.ChangesRequested[2].PR != 7 {
		t.Fatalf("changes requested: %+v, want #1 (its first request), #6 and #7", f.ChangesRequested)
	}
}

// #1117: a dispatcher reading made after the merge check's that found
// nothing only because its comment list was full can't tell, so the merge
// check's request stands (fail closed); a reading from a list that isn't
// full and found nothing lifts it, as before.
func TestChangesStandFullCommentList(t *testing.T) {
	t.Parallel()

	app := &Server{}
	now := time.Now()
	ans := mergeAnswer{Repo: "acme/app", PR: 7, Head: "abc123", Checked: now, changesAsked: true, changesAskedAt: now.Add(-time.Minute)}
	for _, c := range []struct {
		name string
		seen reviewSeen
		want bool
	}{
		{"a newer reading found nothing", reviewSeen{head: "abc123", read: now.Add(time.Minute)}, false},
		{"a newer reading from a full list", reviewSeen{head: "abc123", read: now.Add(time.Minute), full: true}, true},
		{"an older reading from a full list", reviewSeen{head: "abc123", read: now.Add(-time.Hour), full: true}, true},
		{"a full list on another head", reviewSeen{head: "old", read: now.Add(time.Minute), full: true}, true},
	} {
		q := app.queue()
		q.mu.Lock()
		q.dispatch.seen.put(checkKey("acme/app", 7), c.seen)
		q.mu.Unlock()
		if got := app.changesStand(ans); got != c.want {
			t.Errorf("%s: changesStand = %v, want %v", c.name, got, c.want)
		}
	}
	// The merge check found nothing: a full list adds no request.
	ans.changesAsked = false
	if app.changesStand(ans) {
		t.Error("a full list made up a request the merge check didn't find")
	}
}

// #1484: a head a reviewer Mergepace started already approved gets no
// second reviewer start. Its runs all take one stable name
// ("reviewer-s-…"), which counts as one reviewer, so a second run would add
// nothing. An approval by a session without a start ID holds nothing, and a
// new head waits again.
func TestRepoFactsStartedReviewerApprovedHoldsReviewers(t *testing.T) {
	t.Parallel()

	h := newDispatchHost(t)
	h.set(func() {
		h.pulls = []string{agentPull(1, "h1", -time.Hour), agentPull(2, "h2", -time.Hour)}
	})
	h.app.keepAnswer(answer(1, "h1", github.ChecksPassing, mergerule.ReviewerAgent, false))
	h.app.keepAnswer(answer(2, "h2", github.ChecksPassing, mergerule.ReviewerAgent, false))
	at := dispatchNow.Add(-10 * time.Minute)
	// The first reviewer run approved #1's head; a session without a start
	// ID approved #2's.
	h.app.Events.Add(events.Event{Repo: "acme/app", Kind: events.Approved, PR: 1, Agent: "octo/reviewer-s-1111aa", Detail: "h1", At: at})
	h.app.Events.Add(events.Event{Repo: "acme/app", Kind: events.Approved, PR: 2, Agent: "octo/reviewer", Detail: "h2", At: at})
	// Older head of #2 approved by a start: holds nothing on h2.
	h.app.Events.Add(events.Event{Repo: "acme/app", Kind: events.Approved, PR: 2, Agent: "octo/reviewer-s-2222bb", Detail: "h0", At: at})

	f := h.facts(t)
	if len(f.WaitingReview) != 1 || f.WaitingReview[0].PR != 2 {
		t.Fatalf("waiting review: %+v, want #2 only", f.WaitingReview)
	}
	// #1494: #1 is named, so the board's hold says why and what to do.
	if len(f.StartApproved) != 1 || f.StartApproved[0].PR != 1 || f.StartApproved[0].Head != "h1" {
		t.Fatalf("start approved: %+v, want #1 at h1", f.StartApproved)
	}
	d := dispatch.Decide(dispatch.Facts{Now: dispatchNow, RepoFacts: f, StartFacts: dispatch.StartFacts{Budget: 24,
		Launchers: map[dispatch.Role]int{dispatch.RoleReviewer: 1}}})
	for _, st := range d.Starts {
		if st.Rule == dispatch.RuleReview && st.PR == 1 {
			t.Fatalf("a second reviewer run started for #1's head: %+v", d.Starts)
		}
	}
	found := false
	for _, hd := range d.Held {
		if hd.Reason == dispatch.HeldStartApproved && hd.PR == 1 {
			found = hd.Why == dispatch.StartApprovedWhy(1, false)
		}
	}
	if !found {
		t.Fatalf("held %+v, want the start-approved hold naming #1", d.Held)
	}
}

// #1841: a started reviewer's approval given at or before the pull
// request's base branch last changed was about another diff: it no longer
// holds the head, so another reviewer can be started. A change up to
// baseChangeSkew before the approval counts as after it. A timeline that
// can't be read keeps the hold, and none is read when no approval holds.
func TestRepoFactsStartApprovedBeforeBaseChangeHoldsNothing(t *testing.T) {
	t.Parallel()

	at := dispatchNow.Add(-10 * time.Minute)
	timeline := func(d time.Duration) string {
		return `[{"event":"base_ref_changed","created_at":"` + at.Add(d).Format(time.RFC3339) + `"}]`
	}
	for _, c := range []struct {
		name     string
		timeline string // "" : can't be read
		held     bool
	}{
		{"changed after the approval", timeline(time.Minute), false},
		{"changed in its second", timeline(0), false},
		{"changed just before it (clock skew)", timeline(-baseChangeSkew + time.Second), false},
		{"changed well before it", timeline(-time.Hour), true},
		{"never changed", `[]`, true},
		{"timeline can't be read", "", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			h := newDispatchHost(t)
			h.set(func() {
				h.pulls = []string{agentPull(1, "h1", -time.Hour), agentPull(2, "h2", -time.Hour)}
				if c.timeline != "" {
					h.extra["/repos/acme/app/issues/1/timeline"] = c.timeline
				}
			})
			h.app.keepAnswer(answer(1, "h1", github.ChecksPassing, mergerule.ReviewerAgent, false))
			h.app.keepAnswer(answer(2, "h2", github.ChecksPassing, mergerule.ReviewerAgent, false))
			h.app.Events.Add(events.Event{Repo: "acme/app", Kind: events.Approved, PR: 1, Agent: "octo/reviewer-s-1111aa", Detail: "h1", At: at})
			f := h.facts(t)
			// Only the pull request with an approval reads its timeline:
			// #2 has none that would hold it.
			// (An unreadable timeline is tried again by the client.)
			if got := h.read("timeline"); got != 1 && c.timeline != "" {
				t.Fatalf("timeline read %d times, want once (for #1)", got)
			}
			held := len(f.StartApproved) == 1 && f.StartApproved[0].PR == 1
			waits := false
			for _, w := range f.WaitingReview {
				waits = waits || w.PR == 1
			}
			if held != c.held || waits == c.held {
				t.Fatalf("held %v (%+v), waiting %+v; want held %v", held, f.StartApproved, f.WaitingReview, c.held)
			}
		})
	}
}

// A writer's review request holds even when the comment lookups run out
// first: only its own author's approval lifts it (approvedLater, no lookup
// needed), so comments that can't be looked up can't change the answer
// (#2400, as on main, where older comments weren't looked up at all).
func TestRepoFactsUncheckedOlderCommentKeepsReviewHeld(t *testing.T) {
	t.Parallel()

	h := newDispatchHost(t)
	h.set(func() {
		for n := 1; n <= 10; n++ {
			login := fmt.Sprintf("rev%d", n)
			h.pulls = append(h.pulls, agentPull(n, fmt.Sprintf("h%d", n), -time.Hour))
			h.bodies[n] = fmt.Sprintf("Closes #%d", 100+n)
			h.perms[login] = "write"
			h.notes[n] = "[" + note(login, verdictNote(fmt.Sprintf("h%d", n), "Request changes"), -30*time.Minute, false) + "]"
		}
		// #11: another writer approves by comment, then rev1 (known from
		// #1) asks for changes by review.
		h.pulls = append(h.pulls, agentPull(11, "h11", -time.Hour))
		h.bodies[11] = "Closes #111"
		h.perms["late"] = "write"
		h.notes[11] = "[" + note("late", verdictNote("h11", "Approve"), -3*time.Hour, false) + "]"
		h.reviews[11] = `[{"state":"CHANGES_REQUESTED","commit_id":"h11","user":{"login":"rev1"},"submitted_at":"` + dts(-2*time.Hour) + `"}]`
	})
	if got := changeFor(h.facts(t), 11); got == nil || !got.Writer || got.ReviewID != "rev1@"+dts(-2*time.Hour) {
		t.Fatalf("run 1: #11's review request, held: %+v", got)
	}
}

// When the lookup for a newer asking review runs out, the older ones are
// still read, as the merge decision does: an older writer already known
// this run holds the head.
func TestRepoFactsRanOutReadsOlderAskers(t *testing.T) {
	t.Parallel()

	h := newDispatchHost(t)
	h.set(func() {
		for n := 1; n <= 10; n++ {
			login := fmt.Sprintf("rev%d", n)
			h.pulls = append(h.pulls, agentPull(n, fmt.Sprintf("h%d", n), -time.Hour))
			h.bodies[n] = fmt.Sprintf("Closes #%d", 100+n)
			h.perms[login] = "write"
			h.notes[n] = "[" + note(login, verdictNote(fmt.Sprintf("h%d", n), "Request changes"), -30*time.Minute, false) + "]"
		}
		h.pulls = append(h.pulls, agentPull(11, "h11", -time.Hour))
		h.bodies[11] = "Closes #111"
		h.reviews[11] = `[{"state":"CHANGES_REQUESTED","commit_id":"h11","user":{"login":"rev1"},"submitted_at":"` + dts(-3*time.Hour) + `"},` +
			`{"state":"CHANGES_REQUESTED","commit_id":"h11","user":{"login":"someone"},"submitted_at":"` + dts(-2*time.Hour) + `"}]`
	})
	if got := changeFor(h.facts(t), 11); got == nil || !got.Writer || got.ReviewID != "rev1@"+dts(-3*time.Hour) {
		t.Fatalf("#11: rev1's older review request, held: %+v", got)
	}
}

// A pull request on a branch without an agent's prefix still gets a
// reviewer when an agent claimed its task through Mergepace (#2514), and
// counts as an agent's pull request; one whose task nobody claimed stays a
// person's.
func TestRepoFactsWaitingReviewClaimedTaskOnOtherBranch(t *testing.T) {
	t.Parallel()

	h := newDispatchHost(t)
	other := func(n int, head string) string {
		return fmt.Sprintf(`{"number":%d,"state":"open","created_at":"%s","updated_at":"%s","head":{"ref":"fix/x-%d","sha":"%s","repo":{"full_name":"acme/app"}},"base":{"ref":"main","repo":{"full_name":"acme/app"}},"user":{"login":"owner"}}`,
			n, dts(-48*time.Hour), dts(-time.Hour), n, head)
	}
	h.set(func() { h.pulls = []string{other(7, "h7"), other(8, "h8")} })
	h.app.keepAnswer(answer(7, "h7", github.ChecksPassing, mergerule.ReviewerAgent, false))
	h.app.keepAnswer(answer(8, "h8", github.ChecksPassing, mergerule.ReviewerAgent, false))

	// Nobody claimed fix/x-7 (or fix/x-8): a person's pull request. It
	// still waits for a reviewer (#1553), but isn't counted as an agent's.
	h.app.TaskClaims = func(context.Context, string, []string) ([]events.Event, error) { return nil, nil }
	if f := h.facts(t); len(f.WaitingReview) != 2 || f.AgentPulls != 0 {
		t.Fatalf("unclaimed: waiting %+v, agent pulls %d", f.WaitingReview, f.AgentPulls)
	}

	// An agent claimed fix/x-7 through Mergepace.
	h.app.TaskClaims = func(_ context.Context, _ string, tasks []string) ([]events.Event, error) {
		var out []events.Event
		for _, task := range tasks {
			if task == "fix/x-7" {
				out = append(out, events.Event{Kind: events.ClaimGranted, Task: task})
			}
		}
		return out, nil
	}
	f := h.facts(t)
	if len(f.WaitingReview) != 2 || f.WaitingReview[0] != (dispatch.PRHead{PR: 7, Head: "h7"}) || f.AgentPulls != 1 {
		t.Fatalf("claimed: waiting %+v, agent pulls %d", f.WaitingReview, f.AgentPulls)
	}
}

// #2289 item 2: one dispatcher run reads each pull request's timeline once,
// though both its own decision and the agent plan it notes need it. A
// timeline that can't be read still holds the head (nothing looser).
func TestRepoFactsReadsEachTimelineOnce(t *testing.T) {
	t.Parallel()

	h := newDispatchHost(t)
	at := dispatchNow.Add(-10 * time.Minute)
	h.set(func() {
		h.pulls = []string{agentPull(1, "h1", -time.Hour), agentPull(2, "h2", -time.Hour)}
		h.extra["/repos/acme/app/issues/1/timeline"] = `[]`
		h.extra["/repos/acme/app/issues/2/timeline"] = `[]`
	})
	h.app.keepAnswer(answer(1, "h1", github.ChecksPassing, mergerule.ReviewerAgent, false))
	h.app.keepAnswer(answer(2, "h2", github.ChecksPassing, mergerule.ReviewerAgent, false))
	h.app.Events.Add(events.Event{Repo: "acme/app", Kind: events.Approved, PR: 1, Agent: "octo/reviewer-s-1111aa", Detail: "h1", At: at})
	h.app.Events.Add(events.Event{Repo: "acme/app", Kind: events.Approved, PR: 2, Agent: "octo/reviewer-s-2222bb", Detail: "h2", At: at})
	// The plan asks for a reviewer only when the rules do.
	h.app.Config.Merge = mergerule.Policy{Default: mergerule.Outcome{Kind: mergerule.ReviewerAgent}}

	f := h.facts(t)
	if len(f.StartApproved) != 2 {
		t.Fatalf("start approved: %+v, want both held", f.StartApproved)
	}
	if n := h.read("timeline"); n != 2 {
		t.Fatalf("one run read %d timelines, want 2 (one for each pull request)", n)
	}
}

// When the code host wants branches up to date and the last 7 days' merges
// show CI is the limit, the pace target is capped, RepoFacts carries the
// rate, and the held builder says merging is the limit.
func TestRepoFactsMergeLimitHoldsNewBuilders(t *testing.T) {
	t.Parallel()

	h := newDispatchHost(t)
	h.extra["/repos/acme/app/branches/main/protection/required_status_checks"] = `{"strict":true}`
	var rows []stats.Pull
	for i := 0; i < 30; i++ { // 5 min of tests a run, 2 hours to ready: 12 an hour, 24 agents
		rows = append(rows, stats.Pull{Outcome: stats.OutcomeMerged, Ended: dispatchNow.Add(-time.Duration(i+1) * time.Hour),
			Seconds: map[string]float64{stats.PartTests: 300, stats.PartWorking: 7200 - 300}, Started: map[string]int{stats.PartTests: 1}})
	}
	h.app.Router.MergedPulls = func(context.Context, string, time.Time, time.Time) ([]stats.Pull, error) { return rows, nil }
	h.app.Router.Config.Pace.MaxAgents = 100
	for i := 0; i < 30; i++ {
		if _, err := h.leases.Grant("acme/app", fmt.Sprintf("builder-%d", i), fmt.Sprintf("#%d", 100+i), []string{fmt.Sprintf("d%d/**", i)}, time.Hour, dispatchNow); err != nil {
			t.Fatal(err)
		}
	}
	h.set(func() {})
	f := h.facts(t)
	if f.MergesPerHour != 12 || f.PaceTarget != 24 {
		t.Fatalf("merges an hour %d, target %d, want 12 and 24", f.MergesPerHour, f.PaceTarget)
	}
	// The stats page's suggestion gets the same rate and the usual CI minutes.
	if sf := h.app.statsFacts(context.Background(), []string{"acme/app"}); sf.MergeLimit != 12 || sf.MergeCIMinutes != 5 {
		t.Fatalf("stats facts merge limit %d, CI %v minutes, want 12 and 5", sf.MergeLimit, sf.MergeCIMinutes)
	}
	f.FreeTask = true
	d := dispatch.Decide(dispatch.Facts{Now: dispatchNow, RepoFacts: f, StartFacts: dispatch.StartFacts{
		Budget: 24, Launchers: map[dispatch.Role]int{dispatch.RoleBuilder: 1}}})
	found := false
	for _, hd := range d.Held {
		found = found || hd.Why == "About 12 changes merge an hour here, so more agents would only wait to merge." && hd.Reason == dispatch.HeldMergeLimit
	}
	if !found {
		t.Fatalf("held %+v, want the merge limit hold", d.Held)
	}

	// The rule off: no limit.
	h2 := newDispatchHost(t)
	h2.extra["/repos/acme/app/branches/main/protection/required_status_checks"] = `{"strict":false}`
	h2.app.Router.MergedPulls = h.app.Router.MergedPulls
	if f := h2.facts(t); f.MergesPerHour != 0 {
		t.Fatalf("merges an hour %d without the up-to-date rule, want 0", f.MergesPerHour)
	}
	if sf := h2.app.statsFacts(context.Background(), []string{"acme/app"}); sf.MergeLimit != 0 || sf.MergeCIMinutes != 0 {
		t.Fatalf("stats facts %d and %v without the up-to-date rule, want 0 and 0", sf.MergeLimit, sf.MergeCIMinutes)
	}
}

// prTask reads closing refs as the merge does (route.ClosingRefs): a pull
// request that says "Done LIN-482" belongs to that task when a source has
// it or a claim is on it; a ref nothing has is skipped; "#" refs count as
// before.
func TestPRTaskReadsEveryForm(t *testing.T) {
	t.Parallel()
	app, _ := boardServer(t)
	src := &trackerSource{tasks: []string{"LIN-482"}}
	app.Router.TaskSources = []route.TaskSource{route.GitHubIssues{}, src}
	app.Router.Leases.Grant("acme/app", "a", "loose-task", []string{"x/**"}, time.Hour, time.Now())
	base := app.Router.Src
	var p github.PullRequest
	p.Number, p.Head.Ref = 4, "claude/x"
	for _, c := range []struct{ body, want string }{
		{"Done LIN-482", "LIN-482"},
		{"Fixes the login bug. Done: LIN-482", "LIN-482"},
		{"Closes loose-task", "loose-task"},
		{"Fixes NOPE-1", "claude/x"},
		{"Fixes the bug, closes #12", "#12"},
		{"Fixes #9 and done LIN-482", "#9"},
		{"Part of #5. Fixes nothing-here", "#5"},
	} {
		app.Router.Src = bodySource{Source: base, body: c.body}
		got, err := app.prTask(context.Background(), "acme", "app", p.Neutral())
		if err != nil || got != c.want {
			t.Errorf("prTask(%q) = %q, %v; want %q", c.body, got, err, c.want)
		}
	}
}

// The dispatcher's once-a-minute run reuses the last run's snapshot when
// nothing happened since (#3355): two runs 60 s apart read the open pull
// requests once; a webhook between them, or a run 91 s after the read,
// reads them again. A failing head's CI is still read again before each
// run could start a fixer.
func TestRepoFactsReusesTheLastTicksSnapshot(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name    string
		after   time.Duration
		webhook bool
		reads   int
	}{
		{"quiet tick", 60 * time.Second, false, 1},
		{"webhook between", 60 * time.Second, true, 2},
		{"91 s later", 91 * time.Second, false, 2},
	} {
		h := newDispatchHost(t)
		move := h.movingClock()
		h.people = true
		h.set(func() {
			h.pulls = []string{agentPull(1, "h1", -time.Hour)}
			h.bodies[1] = "Closes #11"
			h.ci["h1"] = "failure"
			h.runs["h1"] = "completed"
		})
		h.app.keepAnswer(answer(1, "h1", github.ChecksFailing, mergerule.ReviewerAgent, false))
		if f := h.facts(t); len(f.CIFailing) != 1 {
			t.Fatalf("%s: first run's CI failing %+v, want #1", c.name, f.CIFailing)
		}
		ci := h.read("ci")
		move(c.after)
		if c.webhook {
			h.app.Router.Invalidate("acme/app")
		}
		if f := h.facts(t); len(f.CIFailing) != 1 {
			t.Fatalf("%s: second run's CI failing %+v, want #1", c.name, f.CIFailing)
		}
		if got := h.read("open"); got != c.reads {
			t.Errorf("%s: open pull requests read %d times, want %d", c.name, got, c.reads)
		}
		if h.read("ci") <= ci {
			t.Errorf("%s: the failing head's CI wasn't read again before a fixer could start", c.name)
		}
	}
}
