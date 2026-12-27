package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"

	"github.com/mergepace/mergepace/internal/approvals"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/usage"
)

// Only a head waiting for a reviewer agent is handed out.
func TestHandOutOnlyWaitingHeads(t *testing.T) {
	t.Parallel()

	app, _ := handoutApp(t)
	for name, change := range map[string]func(*mergeAnswer){
		"allowed":      func(a *mergeAnswer) { a.Allowed = true },
		"CI failing":   func(a *mergeAnswer) { a.CI = github.ChecksFailing },
		"draft":        func(a *mergeAnswer) { a.Draft = true },
		"people":       func(a *mergeAnswer) { a.Outcome.Kind = mergerule.People },
		"nothing more": func(a *mergeAnswer) { a.Needs = "" },
	} {
		ans := waitingAnswer(8, "bbb111")
		change(&ans)
		if got := handOutAs(context.Background(), app, "octo/reviewer-s-00000000a1", false, ans); got != nil {
			t.Errorf("%s: handed out %+v", name, got)
		}
	}
}

// With merge.agent_checks on, a head the reviewer agent already approved
// whose agent checks are missing or failed waits for its agent, not for a
// reviewer: no reviewer run is handed it or started for it (#154).
func TestHandOutNotWhenOnlyAgentChecksMiss(t *testing.T) {
	t.Parallel()

	app, _ := handoutApp(t)
	p := mergerule.Policy{Default: mergerule.Outcome{Kind: mergerule.ReviewerAgent}, AgentChecks: true}
	for name, checks := range map[string][]mergerule.AgentCheck{
		"none reported": nil,
		"one failed":    {{Name: "tests", Passed: false}},
	} {
		f := mergerule.Facts{CI: mergerule.Passing, Reviewers: []string{"rev-1"}, AgentChecks: checks}
		ans := waitingAnswer(8, "bbb111")
		ans.Decision = p.Decide(f)
		if ans.Allowed || !ans.ChecksOnly || ans.Needs == "" {
			t.Fatalf("%s: decision %+v", name, ans.Decision)
		}
		if waitsForReviewer(ans) || app.reviewWaits(ans) {
			t.Errorf("%s: counts as waiting for a reviewer", name)
		}
		if got := handOutAs(context.Background(), app, "octo/reviewer-s-00000000a1", false, ans); got != nil {
			t.Errorf("%s: handed out %+v", name, got)
		}
	}
	// Not approved yet: still waits for a reviewer, checks or not.
	ans := waitingAnswer(8, "bbb111")
	ans.Decision = p.Decide(mergerule.Facts{CI: mergerule.Passing})
	if ans.ChecksOnly || !waitsForReviewer(ans) {
		t.Errorf("unapproved head: decision %+v, waits %v", ans.Decision, waitsForReviewer(ans))
	}
}

// A head with changes asked on it (changesHeld: here the dispatcher's
// reading, from an account with write access) is handed to no reviewer,
// whichever caller asks, and a hand-out on it no longer keeps its run busy
// (stillWaits). Without the request the same head is handed out.
func TestHandOutNotWhileChangesAsked(t *testing.T) {
	t.Parallel()

	app, _ := handoutApp(t)
	ctx := context.Background()
	ans := waitingAnswer(8, "bbb111")
	setAsked := func(writer bool) {
		q := app.queue()
		q.mu.Lock()
		q.dispatch.seen.put(checkKey("acme/app", 8), reviewSeen{head: "bbb111", read: app.Now(),
			change: &dispatch.ChangeRequest{PR: 8, ReviewAt: app.Now(), Writer: writer}})
		q.mu.Unlock()
	}
	setAsked(true)
	for _, c := range []struct {
		agent     string
		connector bool
	}{{"octo/reviewer-s-00000000a1", false}, {"octo/reviewer-s-00000000a2", true}} {
		if got := handOutAs(ctx, app, c.agent, c.connector, ans); got != nil {
			t.Errorf("%s: handed out %+v while changes are asked", c.agent, got)
		}
	}
	if n := countKind(app, dispatch.EventReviewHandedOut); n != 0 {
		t.Fatalf("%d hand-out events while changes are asked, want none", n)
	}
	h := dispatch.Handout{PR: 8, Head: "bbb111", Agent: "octo/reviewer", At: app.Now()}
	app.keepAnswer(ans)
	if app.stillWaits("acme/app", h) {
		t.Fatal("a hand-out on a head with changes asked still waits")
	}
	// From an account without write access, the request doesn't hold it.
	setAsked(false)
	if !app.stillWaits("acme/app", h) {
		t.Fatal("no request that counts: the hand-out should still wait")
	}
	if got := handOutAs(ctx, app, "octo/reviewer-s-00000000a1", false, ans); got == nil || got.Status != handoutYours {
		t.Fatalf("no request that counts: %+v", got)
	}
}

// A reviewer takes one head at a time (#761, item 2): asking can_merge
// about another pull request while it holds one doesn't move its hand-out
// (that would free the head it is reviewing); once it gives a verdict on
// the first, it is handed the next.
func TestHandOutOneAtATime(t *testing.T) {
	t.Parallel()

	app, now := handoutApp(t)
	ctx := context.Background()
	handOutAs(ctx, app, "octo/reviewer-s-00000000a1", false, waitingAnswer(8, "bbb1112222333"))
	*now = now.Add(time.Minute)
	got := handOutAs(ctx, app, "octo/reviewer-s-00000000a1", false, waitingAnswer(10, "ddd111"))
	if got == nil || got.Status != handoutBusy || !strings.Contains(got.Message, "#8") {
		t.Fatalf("second head while holding #8: %+v", got)
	}
	if live := handouts(app); len(live) != 1 || live[0].PR != 8 {
		t.Fatalf("hand-outs: %+v", live)
	}
	*now = now.Add(time.Minute)
	app.Events.Add(events.Event{At: *now, Repo: "acme/app", Kind: events.Approved, PR: 8, Agent: "octo/reviewer-s-00000000a1", Detail: "bbb1112222333"})
	if got := handOutAs(ctx, app, "octo/reviewer-s-00000000a1", false, waitingAnswer(10, "ddd111")); got == nil || got.Status != handoutYours {
		t.Fatalf("after its verdict on #8: %+v", got)
	}
	if live := handouts(app); len(live) != 1 || live[0].PR != 10 {
		t.Fatalf("hand-outs after the verdict: %+v", live)
	}
}

// A review from an account without write access (a drive-by review) doesn't
// end a hand-out; one from an account with write access does (#761, item
// 4). Without a way to check access, no review ends it (fail closed).
func TestHandOutDriveByReview(t *testing.T) {
	t.Parallel()

	app, now := handoutApp(t)
	ctx := context.Background()
	ans := waitingAnswer(8, "bbb1112222333")
	if got := handOutAs(ctx, app, "octo/reviewer-s-00000000a1", false, ans); got == nil || got.Status != handoutYours {
		t.Fatalf("first reviewer: %+v", got)
	}
	*now = now.Add(time.Minute)
	app.Events.Add(events.Event{At: *now, Repo: "acme/app", Kind: events.Review, PR: 8, Agent: "passer-by", Detail: "approved bbb111222233"})
	if got := handOutAs(ctx, app, "octo/reviewer-s-00000000a2", false, ans); got == nil || got.Status != handoutTaken {
		t.Fatalf("after a review nobody's access confirms: %+v", got)
	}
	counts := app.reviewCounts(ctx, "acme/app", app.Events.KeptLonger("acme/app"), *now)
	if counts("passer-by", 42) {
		t.Fatal("a review counted although access couldn't be checked")
	}
	writer := func(l string, _ int) bool { return l == "maintainer" }
	app.Events.Add(events.Event{At: *now, Repo: "acme/app", Kind: events.Review, PR: 8, Agent: "maintainer", Detail: "changes_asked bbb111222233"})
	if live := dispatch.LiveHandoutsCounting(app.Events.KeptLonger("acme/app"), *now, writer); len(live) != 0 {
		t.Fatalf("a writer's review didn't end it: %+v", live)
	}
}

// A review from a trusted reviewer account (the merge rules' Reviewers,
// often a bot without write access) ends a hand-out with no access lookup,
// as the merge rules count it: the run that held the head is then handed
// the next one instead of being told it is busy.
func TestHandOutTrustedReviewerEndsIt(t *testing.T) {
	t.Parallel()

	app, now := handoutApp(t)
	ctx := context.Background()
	app.Config.Merge.Reviewers = []string{"CodeRabbitAI[bot]"}
	if got := handOutAs(ctx, app, "octo/reviewer-s-00000000a1", false, waitingAnswer(8, "bbb1112222333")); got == nil || got.Status != handoutYours {
		t.Fatalf("first head: %+v", got)
	}
	*now = now.Add(time.Minute)
	app.Events.Add(events.Event{At: *now, Repo: "acme/app", Kind: events.Review, PR: 8, Agent: "coderabbitai[bot]", Detail: "changes_asked bbb111222233"})
	if !app.reviewCounts(ctx, "acme/app", app.Events.KeptLonger("acme/app"), *now)("coderabbitai[bot]", 8) {
		t.Fatal("a trusted reviewer account's review didn't count")
	}
	if got := handOutAs(ctx, app, "octo/reviewer-s-00000000a1", false, waitingAnswer(10, "ddd1112222333")); got == nil || got.Status != handoutYours {
		t.Fatalf("next head after the trusted account's verdict: %+v", got)
	}
}

// A run's final usage report ends its hand-outs (#761, item 1): by start ID,
// or for a connector session by its agent name. A report from a run that
// holds none records nothing.
func TestEndRunHandouts(t *testing.T) {
	t.Parallel()

	app, now := handoutApp(t)
	ctx := context.Background()
	handOutAs(ctx, app, "octo/reviewer-s-00000000a1", false, waitingAnswer(8, "bbb111"))
	// A connector session's hand-out from before #3439 (a name without a
	// start ID is handed nothing now) still ends by its name.
	app.Events.Add(dispatch.HandoutEvent("acme/app", dispatch.Handout{PR: 9, Head: "ccc111", Agent: "octo/reviewer", At: *now}))
	*now = now.Add(time.Minute)
	app.endRunHandouts(context.Background(), "acme/app", "s-00000000a1", "")
	if live := handouts(app); len(live) != 1 || live[0].PR != 9 {
		t.Fatalf("after the start's final report: %+v", live)
	}
	app.endRunHandouts(context.Background(), "acme/app", "", "octo/reviewer")
	if live := handouts(app); len(live) != 0 {
		t.Fatalf("after the session's final report: %+v", live)
	}
	app.endRunHandouts(context.Background(), "acme/app", "", "octo/reviewer")
	app.endRunHandouts(context.Background(), "acme/app", "", "")
	if n := countKind(app, events.ReviewHandoutEnded); n != 2 {
		t.Fatalf("%d end events, want 2", n)
	}
	// The head is free again: another reviewer is handed it at once.
	if got := handOutAs(ctx, app, "octo/reviewer-s-00000000a2", false, waitingAnswer(8, "bbb111")); got == nil || got.Status != handoutYours {
		t.Fatalf("after the run ended: %+v", got)
	}
}

// The connector's can_merge answer carries the hand-out as "review".
func TestCanMergeReplyCarriesReview(t *testing.T) {
	t.Parallel()

	r := canMergeReply{mergeAnswer: waitingAnswer(8, "bbb111"), Review: yours(8, time.Date(2026, 11, 6, 12, 30, 0, 0, time.UTC))}
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	rev, _ := got["review"].(map[string]any)
	if got["pr"] != float64(8) || got["head"] != "bbb111" || rev["status"] != "yours" || rev["until"] != "2026-11-06T12:30:00Z" {
		t.Fatalf("reply: %s", b)
	}
	b, _ = json.Marshal(canMergeReply{mergeAnswer: waitingAnswer(8, "bbb111")})
	var bare map[string]any
	if err := json.Unmarshal(b, &bare); err != nil || bare["review"] != nil {
		t.Fatalf("no hand-out, but: %s", b)
	}
}

// Many reviewers in two repositories asking at the same time: each
// repository's head is handed out exactly once.
//
// Not parallel: it checks the package-wide hand-out lock count at the end,
// which another hand-out test running at the same time can hold for a
// moment (the count is shared by every test in the package).
func TestHandOutConcurrentReposOnce(t *testing.T) {
	app, now := handoutApp(t)
	ctx := context.Background()
	repos := []string{"acme/app", "acme/other"}
	db := app.Launch.Store.(*fakeLaunchers)
	startID := func(r, i int) string { return fmt.Sprintf("s-0000000%d%02d", r, i) }
	for r, repo := range repos {
		for i := range 8 {
			db.starts = append(db.starts, launcher.Start{ID: startID(r, i), Repo: repo, Role: launcher.RoleReviewer, Rule: "review", At: now.Add(-10 * time.Minute)})
		}
	}
	var wg sync.WaitGroup
	results := make([][]*reviewHandout, len(repos))
	for r := range repos {
		results[r] = make([]*reviewHandout, 8)
		for i := range results[r] {
			wg.Add(1)
			go func(r, i int) {
				defer wg.Done()
				ans := waitingAnswer(8, "bbb111")
				ans.Repo = repos[r]
				results[r][i] = handOutAs(ctx, app, "octo/reviewer-"+startID(r, i), true, ans)
			}(r, i)
		}
	}
	wg.Wait()
	for r, repo := range repos {
		yoursN := 0
		for _, got := range results[r] {
			if got == nil {
				t.Fatalf("%s: no answer", repo)
			}
			if got.Status == handoutYours {
				yoursN++
			}
		}
		if yoursN != 1 {
			t.Errorf("%s: handed out %d times, want 1", repo, yoursN)
		}
		n := 0
		for _, e := range app.Events.Recent(repo, events.KeepPerRepo) {
			if e.Kind == dispatch.EventReviewHandedOut {
				n++
			}
		}
		if n != 1 {
			t.Errorf("%s: %d hand-out events, want 1", repo, n)
		}
	}
	if n := dispatch.HandoutLockEntries(); n != 0 {
		t.Fatalf("%d lock entries left, want 0", n)
	}
}

// Many other events after a hand-out (CI per check run, claims, can_merge)
// don't push it out: the head stays taken, rule 3 still counts it, and the
// head isn't shown as having no reviewer.
func TestHandOutOutlivesBusyLog(t *testing.T) {
	t.Parallel()

	app, now := handoutApp(t)
	ctx := context.Background()
	ans := waitingAnswer(8, "bbb111")
	if got := handOutAs(ctx, app, "octo/reviewer-s-00000000a1", false, ans); got == nil || got.Status != handoutYours {
		t.Fatalf("first reviewer: %+v", got)
	}
	for i := range 3 * events.KeepPerRepo {
		app.Events.Add(events.Event{At: now.Add(time.Second), Repo: "acme/app", Kind: events.CIPassed, PR: 100 + i%50, Detail: fmt.Sprintf("check %d", i)})
	}
	for _, e := range app.Events.Recent("acme/app", events.KeepPerRepo) {
		if e.Kind == dispatch.EventReviewHandedOut {
			t.Fatal("test setup: the hand-out should have left the shared window")
		}
	}
	*now = now.Add(5 * time.Minute)
	if got := handOutAs(ctx, app, "octo/reviewer-s-00000000a2", false, ans); got == nil || got.Status != handoutTaken {
		t.Fatalf("second reviewer after a busy log: %+v", got)
	}
	if live := handouts(app); len(live) != 1 || live[0].StartID != "s-00000000a1" {
		t.Fatalf("hand-outs: %+v", live)
	}
	if !dispatch.HandedHeads(app.Events.KeptLonger("acme/app"))[dispatch.HeadKey(8, "bbb111")] {
		t.Fatal("head not counted as handed out")
	}
}

// When a rule needs two reviewer agents, the head still waits after the
// first approves. The run that approved isn't handed it again when it asks
// can_merge next, so another run, or the dispatcher, takes it at once.
func TestHandOutNotBackToItsApprover(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		name, first, sameName, second string
		connector                     bool
	}{
		// #1484: another start ID of the approver's name is the same
		// reviewer, so it isn't handed the head either.
		{"reviewer starts", "octo/reviewer-s-00000000a1", "octo/reviewer-s-00000000a2", "octo/reviewer-b-s-00000000a2", false},
		{"reviewer starts through the connector", "octo/reviewer-s-00000000a1", "octo/Reviewer-s-00000000a2", "octo/reviewer-b-s-00000000a2", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			app, now := handoutApp(t)
			ctx := context.Background()
			ans := waitingAnswer(8, "bbb1112222333")
			ans.Needs = "2 reviewer agents approve (0 so far)."
			if got := handOutAs(ctx, app, c.first, c.connector, ans); got == nil || got.Status != handoutYours {
				t.Fatalf("first reviewer: %+v", got)
			}
			*now = now.Add(2 * time.Minute)
			app.Events.Add(events.Event{At: *now, Repo: "acme/app", Kind: events.Approved, PR: 8, Agent: c.first, Detail: "bbb1112222333"})
			ans.Needs = "2 reviewer agents approve (1 so far)."
			*now = now.Add(time.Minute)
			if got := handOutAs(ctx, app, c.first, c.connector, ans); got != nil {
				t.Fatalf("the approver was handed the head again: %+v", got)
			}
			if live := handouts(app); len(live) != 0 {
				t.Fatalf("hand-outs after the approval: %+v", live)
			}
			if got := handOutAs(ctx, app, c.sameName, c.connector, ans); got != nil {
				t.Fatalf("the approver's name under another start ID was handed the head: %+v", got)
			}
			if got := handOutAs(ctx, app, c.second, c.connector, ans); got == nil || got.Status != handoutYours {
				t.Fatalf("second reviewer: %+v", got)
			}
		})
	}
}

// A final usage report ends its run's hand-outs through the API and the
// connector alike (#761, item 1); a snapshot doesn't, and over the API an
// agent name without a start ID ends nothing.
func TestFinalUsageReportEndsHandouts(t *testing.T) {
	t.Parallel()

	app, now := handoutApp(t)
	app.Usage = &fakeUsage{ids: map[string]bool{}}
	ctx := context.Background()
	handOutAs(ctx, app, "octo/reviewer-s-00000000a1", false, waitingAnswer(8, "bbb111"))
	// A connector session's hand-out from before #3439 (a name without a
	// start ID is handed nothing now) still ends by its name.
	app.Events.Add(dispatch.HandoutEvent("acme/app", dispatch.Handout{PR: 9, Head: "ccc111", Agent: "octo/reviewer", At: *now}))
	*now = now.Add(time.Minute)
	report := func(id, kind, start, agent string, from usageFrom) {
		t.Helper()
		rep := usage.Report{Repo: "acme/app", ReportID: id, Kind: kind, StartID: start, Agent: agent}
		if code, out := app.takeUsage(ctx, rep, from, *now); code >= 400 {
			t.Fatalf("report %s: %d %s", id, code, out)
		}
	}
	report("r1", "snapshot", "s-00000000a1", "", usageFrom{login: "octo"})
	report("r2", "final", "", "octo/reviewer", usageFrom{login: "octo"})
	if live := handouts(app); len(live) != 2 {
		t.Fatalf("after a snapshot and a name over the API: %+v", live)
	}
	// Any key for the repository may report usage for a start nobody owns,
	// but only the start's own key (or its owner) ends its hand-outs.
	report("r3a", "final", "s-00000000a1", "", usageFrom{login: "mallory"})
	if live := handouts(app); len(live) != 2 {
		t.Fatalf("after another key's final report for the start: %+v", live)
	}
	report("r3", "final", "s-00000000a1", "", usageFrom{login: "octo", start: "s-00000000a1"})
	if live := handouts(app); len(live) != 1 || live[0].PR != 9 {
		t.Fatalf("after the start's final report: %+v", live)
	}
	report("r4", "final", "", "reviewer", usageFrom{login: "octo", mcp: true})
	if live := handouts(app); len(live) != 1 {
		t.Fatalf("a connector session's report ends nothing at once: %+v", live)
	}
	*now = now.Add(route.SilentStartAfter + time.Minute)
	endQuietReportedRuns(app, ctx, "acme/app")
	if live := handouts(app); len(live) != 0 {
		t.Fatalf("after the session stayed quiet: %+v", live)
	}
}

// #840, item 3: a run whose held head stopped waiting for a reviewer
// without a push (CI went red, a person approved it) isn't told it is
// busy: it is handed the next head. While the held head still waits, or
// nothing is known about it, the run stays busy.
func TestHandOutHeldHeadNoLongerWaits(t *testing.T) {
	t.Parallel()

	app, now := handoutApp(t)
	ctx := context.Background()
	held := waitingAnswer(8, "bbb1112222333")
	if got := handOutAs(ctx, app, "octo/reviewer-s-00000000a1", false, held); got == nil || got.Status != handoutYours {
		t.Fatalf("first head: %+v", got)
	}
	*now = now.Add(time.Minute)
	next := waitingAnswer(10, "ddd1112222333")
	if got := handOutAs(ctx, app, "octo/reviewer-s-00000000a1", false, next); got == nil || got.Status != handoutBusy {
		t.Fatalf("nothing known about #8: %+v", got)
	}
	app.keepAnswer(held)
	if got := handOutAs(ctx, app, "octo/reviewer-s-00000000a1", false, next); got == nil || got.Status != handoutBusy {
		t.Fatalf("#8 still waits: %+v", got)
	}
	red := held
	red.CI = github.ChecksFailing
	app.keepAnswer(red)
	if got := handOutAs(ctx, app, "octo/reviewer-s-00000000a1", false, next); got == nil || got.Status != handoutYours {
		t.Fatalf("#8's CI went red: %+v", got)
	}
	if live := handouts(app); len(live) != 1 || live[0].PR != 10 {
		t.Fatalf("hand-outs: %+v", live)
	}
}

// #840, item 4: a connector session whose name ends in a start ID and whose
// final report has no start_id ends that start's hand-outs, once the start
// is found to be the caller's own; another login's report ends nothing.
func TestFinalUsageReportEndsNamedStartsHandouts(t *testing.T) {
	t.Parallel()

	app, now := handoutApp(t)
	app.Usage = &fakeUsage{ids: map[string]bool{}}
	db := app.Launch.Store.(*fakeLaunchers)
	db.starts[0].MCPLogin = "octo"
	ctx := context.Background()
	if got := handOutWithKey(app, "octo", "octo/reviewer-s-00000000a1", waitingAnswer(8, "bbb111")); got == nil {
		t.Fatal("octo's key wasn't handed its own start's head")
	}
	*now = now.Add(time.Minute)
	report := func(id, login string) {
		t.Helper()
		rep := usage.Report{Repo: "acme/app", ReportID: id, Kind: "final", Agent: "reviewer-s-00000000a1"}
		if code, out := app.takeUsage(ctx, rep, usageFrom{login: login, mcp: true}, *now); code >= 400 {
			t.Fatalf("report %s: %d %s", id, code, out)
		}
	}
	report("m1", "mallory")
	if live := handouts(app); len(live) != 1 {
		t.Fatalf("after another login's report under the start's name: %+v", live)
	}
	report("o1", "octo")
	if live := handouts(app); len(live) != 1 {
		t.Fatalf("a connector report ends nothing at once: %+v", live)
	}
	*now = now.Add(route.SilentStartAfter + time.Minute)
	endQuietReportedRuns(app, ctx, "acme/app")
	if live := handouts(app); len(live) != 0 {
		t.Fatalf("after the start's own session stayed quiet: %+v", live)
	}
}

// Two snapshots asking about one login at once make one lookup (#1766,
// hostAccount).
func TestHostAccountSharesLookups(t *testing.T) {
	app, _ := approvedSite(t, true)
	var calls atomic.Int32
	started, release := make(chan struct{}), make(chan struct{})
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/permission") && calls.Add(1) == 1 {
			close(started)
			<-release
		}
		fmt.Fprint(w, `{"permission":"write","user":{"id":1}}`)
	}))
	t.Cleanup(srv.Close)
	app.GitHub = &github.Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}
	key := "host|acme/app\x00octo"
	waits := watchLookupWaits(t, key)
	got := make(chan string, 2)
	ask := func() {
		p, _, err := app.hostAccount(context.Background(), "acme/app", "octo")
		if err != nil {
			p = err.Error()
		}
		got <- p
	}
	go ask()
	<-started
	go ask()
	<-waits // the second caller waits for the first's lookup
	close(release)
	for i := 0; i < 2; i++ {
		if p := <-got; p != "write" {
			t.Fatalf("permission %q, want write", p)
		}
	}
	if n := calls.Load(); n != 1 {
		t.Fatalf("%d lookups, want 1", n)
	}
}

// A run's final usage report with its start ID records the end on the
// start, whatever its role (#1939): the start stops counting as running at
// once, though it called a minute ago, and the dispatcher is asked to run.
// A report for a start of another run, or a second report, changes
// nothing; when the end can't be saved, the start counts as before.
func TestEndRunHandoutsEndsTheStart(t *testing.T) {
	t.Parallel()

	app, now := handoutApp(t)
	ctx := context.Background()
	fake := app.Launch.Store.(*fakeLaunchers)
	fake.starts = append(fake.starts,
		launcher.Start{ID: "s-00000000c1", Repo: "acme/app", Role: launcher.RoleBuilder, Rule: "fix_main", At: now.Add(-3 * time.Minute), CalledIn: now.Add(-time.Minute)},
		launcher.Start{ID: "s-00000000c2", Repo: "acme/app", Role: launcher.RoleBuilder, Rule: "new_work", At: now.Add(-3 * time.Minute), CalledIn: now.Add(-time.Minute)})
	var kicks atomic.Int32
	app.Launch.KickIfLaunchers = func(repo string) {
		if repo == "acme/app" {
			kicks.Add(1)
		}
	}
	running := func() map[string]bool {
		t.Helper()
		_, starts, ok := app.recentStarts(ctx, "acme/app")
		if !ok {
			t.Fatal("couldn't read the starts")
		}
		out := map[string]bool{}
		for _, s := range starts {
			out[s.ID] = dispatch.StartRunning(s, app.Now())
		}
		return out
	}

	// When the end can't be saved, the start counts as before.
	app.Launch.Store = endingLaunchers{fakeLaunchers: fake, fail: true}
	app.endRunHandouts(context.Background(), "acme/app", "s-00000000c1", "")
	if r := running(); !r["s-00000000c1"] || !r["s-00000000c2"] || kicks.Load() != 0 {
		t.Fatalf("end not saved: running %v, %d kicks", r, kicks.Load())
	}

	// running() above read the starts while s-00000000c1 ran, so the
	// cached read must be dropped. The report may name the start in other
	// letters, as the usage report accepts it.
	app.Launch.Store = fake
	app.endRunHandouts(context.Background(), "acme/app", "S-00000000C1", "")
	if r := running(); r["s-00000000c1"] || !r["s-00000000c2"] {
		t.Fatalf("after the run's final report: running %v; want s-00000000c1 ended, s-00000000c2 running", r)
	}
	if kicks.Load() != 1 {
		t.Fatalf("%d kicks, want 1", kicks.Load())
	}
	// A report sent again records nothing new.
	app.endRunHandouts(context.Background(), "acme/app", "s-00000000c1", "")
	app.endRunHandouts(context.Background(), "acme/app", "", "octo/builder")
	if kicks.Load() != 1 {
		t.Fatalf("%d kicks after the report again, want 1", kicks.Load())
	}
}

// #2028, item 1: an approval given before the pull request's base changed
// no longer counts (as sameReviewer and the merge rules take it), so it
// doesn't keep its account from the same head on the new base: that
// account's session is handed it again. On the same base, or while the
// base isn't known, it still is not.
func TestHandOutAfterBaseChanged(t *testing.T) {
	t.Parallel()

	app, _ := handoutApp(t)
	app.Approvals.Add(approvals.Approval{Repo: "acme/app", PR: 8, SHA: "bbb111", Agent: "octo/first", MakerID: 1, Base: "main"})
	ans := waitingAnswer(8, "bbb111")
	for _, base := range []string{"main", ""} {
		ans.base = base
		if got := handOutAs(context.Background(), app, "octo/second-s-00000000a1", true, ans); got != nil {
			t.Fatalf("base %q: the account that approved was handed %+v", base, got)
		}
	}
	ans.base = "release"
	if got := handOutAs(context.Background(), app, "octo/second-s-00000000a1", true, ans); got == nil || got.Status != handoutYours {
		t.Fatalf("after the base changed: %+v", got)
	}
}

// #2115: a start's end is saved under the request's context (its values,
// such as who is calling), not cancelled with it (the report is already
// answered for), and bounded by endStartWait.
func TestEndStartTakesTheRequestsContext(t *testing.T) {
	t.Parallel()

	_, app := connectorApp(t, "write")
	now := time.Now()
	db := &ctxStarts{fakeLaunchers: &fakeLaunchers{saved: map[string]launcher.Launcher{},
		starts: []launcher.Start{{ID: "s-00000000e1", Repo: "acme/app", At: now.Add(-time.Hour)}}}}
	app.Launch.Store = db
	type key struct{}
	ctx, cancel := context.WithCancel(context.WithValue(context.Background(), key{}, "caller"))
	cancel()
	app.endRunHandouts(ctx, "acme/app", "s-00000000e1", "")
	db.mu.Lock()
	got, err := db.got, db.err
	db.mu.Unlock()
	if got == nil {
		t.Fatal("the end wasn't saved")
	}
	if got.Value(key{}) != "caller" {
		t.Error("the save didn't keep the request's values")
	}
	if err != nil {
		t.Errorf("the save's context was already ended (%v): it must not end with the request", err)
	}
	if dl, ok := got.Deadline(); !ok || dl.After(time.Now().Add(endStartWait)) {
		t.Errorf("deadline %v %v, want within %v", dl, ok, endStartWait)
	}
	if db.start("acme/app", "s-00000000e1").Ended.IsZero() {
		t.Error("the start isn't ended though the request was cancelled")
	}
}

// A full budget that only tells people ("only tell me") doesn't hold a
// review hand-out; the same budget set to hold, or with a value Mergepace
// can't read, does.
func TestReviewHandoutNotifyBudgetDoesntHold(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		reached string
		held    bool
	}{
		{settings.ReachedNotify, false},
		{settings.ReachedHold, true},
		{"unreadable", true},
	} {
		t.Run(c.reached, func(t *testing.T) {
			t.Parallel()
			app, _, now, _, ru, hu := runLimitApp(t)
			// The run already ended (ErrRunNotInFlight): the hand-out is
			// checked against the budgets here, not reserved in the store.
			ru.ended = true
			full := route.BudgetLimit{BudgetState: usage.BudgetState{Level: "repo", Name: "every 5 hours", Amount: 1_000_000, Counted: 999_000,
				PaceRoom: -1, Visible: true, FreesAt: now.Add(time.Hour)}}
			chain := []store.ReserveBudget{{Budget: usage.ChainBudget{Budget: settings.Budget{Reached: c.reached}}}}
			hu.set(route.UsageLimits{On: true, At: *now, Budgets: []route.BudgetLimit{full}, Chain: chain})
			got := handOutAs(context.Background(), app, "octo/reviewer-s-00000000a1", true, waitingAnswer(8, "bbb111"))
			if c.held && (got == nil || got.Status != handoutHeld || got.Why != route.UsageBudget) {
				t.Fatalf("reached %q: %+v; want held usage_budget", c.reached, got)
			}
			if !c.held && (got == nil || got.Status != handoutYours) {
				t.Fatalf("reached %q: %+v; want handed out", c.reached, got)
			}
		})
	}
}
