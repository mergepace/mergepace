package dispatch

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/launcher"
)

// While everything is paused, the hold says so, in the words Hold
// gives, not that only starting agents is paused (#1081).
func TestRunHoldSaysWhichPause(t *testing.T) {
	h := newHarness(t)
	h.addLauncher("l-builder00001", "acme/app", launcher.RoleBuilder)
	h.freeTask()
	why := "Everything is paused in acme/app by octo since Sun Nov 8, 05:00 UTC, until a person resumes it."
	h.runner.Hold = func(string) (string, HoldCode) { return why, HoldPaused }
	h.run()
	held := h.runner.Held("acme/app")
	if len(held) != 1 || held[0].Why != why || held[0].Code != HoldPaused {
		t.Fatalf("held %+v, want %q", held, why)
	}
	if len(h.kind.Calls()) != 0 {
		t.Fatal("a start while everything is paused")
	}
}

// In Watch only the hold says watch_only, not paused, so the stats and
// Stuck now tell the mode apart from a pause.
func TestRunHoldSaysWatchOnly(t *testing.T) {
	h := newHarness(t)
	h.addLauncher("l-builder00001", "acme/app", launcher.RoleBuilder)
	h.freeTask()
	watch := true
	h.runner.Hold = func(string) (string, HoldCode) {
		if watch {
			return "Mergepace only watches acme/app.", HoldWatchOnly
		}
		return "Starting agents is paused for acme/app.", HoldPaused
	}
	h.run()
	if held := h.runner.Held("acme/app"); len(held) != 1 || held[0].Code != HoldWatchOnly {
		t.Fatalf("held %+v, want watch_only", held)
	}
	watch = false
	h.run()
	if held := h.runner.Held("acme/app"); len(held) != 1 || held[0].Code != HoldPaused {
		t.Fatalf("held %+v, want paused", held)
	}
	if len(h.kind.Calls()) != 0 {
		t.Fatal("a start in Watch only")
	}
}

// Hold gives the words and the code from one read; "" holds nothing.
func TestRunHoldOneRead(t *testing.T) {
	h := newHarness(t)
	h.addLauncher("l-builder00001", "acme/app", launcher.RoleBuilder)
	h.freeTask()
	reads := 0
	why, code := "Mergepace only watches acme/app.", HoldWatchOnly
	h.runner.Hold = func(string) (string, HoldCode) { reads++; return why, code }
	h.run()
	if held := h.runner.Held("acme/app"); len(held) != 1 || held[0].Code != HoldWatchOnly || held[0].Why != why {
		t.Fatalf("held %+v, want watch_only with its words", held)
	}
	if reads != 1 {
		t.Fatalf("%d reads of the hold, want 1", reads)
	}
	why, code = "Starting agents is paused for acme/app.", HoldPaused
	h.run()
	if held := h.runner.Held("acme/app"); len(held) != 1 || held[0].Code != HoldPaused || held[0].Why != why {
		t.Fatalf("held %+v, want paused", held)
	}
	if len(h.kind.Calls()) != 0 {
		t.Fatal("a start while held")
	}
	why, code = "", ""
	h.run()
	if len(h.kind.Calls()) == 0 {
		t.Fatal("no start with nothing held")
	}
}

func TestRunNoLauncherHoldNamesEachLauncher(t *testing.T) {
	h := newHarness(t)
	h.addLauncher("l-paused000001", "acme/app", launcher.RoleBuilder).Paused = true
	h.addLauncher("l-broken000001", "acme/app", launcher.RoleBuilder).Broken = "secret-token-in-an-error"
	h.freeTask()
	h.run()
	held := h.runner.Held("acme/app")
	if len(held) != 1 || held[0].Code != HoldNoLauncher {
		t.Fatalf("held: %+v", held)
	}
	for _, want := range []string{"Builder is paused", "Builder is broken", "Resume or fix one on the Agents page"} {
		if !strings.Contains(held[0].Why, want) {
			t.Errorf("hold %q lacks %q", held[0].Why, want)
		}
	}
	if strings.Contains(held[0].Why, "secret") || strings.Contains(h.logs.String(), "secret-token") {
		t.Fatalf("a connection's own text leaked: %q", held[0].Why)
	}
}

// When the only launcher is held because its reviewers sign in as the
// builders' account, the "no launcher is working" hold says that reason's
// own next step and not the generic one after it (#2162).
func TestRunNoLauncherHoldSameAccountOwnStep(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.addLauncher("l-reviewer0001", "acme/app", launcher.RoleReviewer)
	h.runner.ReviewersCantApprove = func(context.Context, string, []launcher.Launcher, []launcher.Start) map[string]CantApprove {
		return map[string]CantApprove{"l-reviewer0001": CantApproveSameAccount}
	}
	h.freeTask()
	h.run()
	held := h.runner.Held("acme/app")
	if len(held) != 1 || held[0].Code != HoldNoLauncher {
		t.Fatalf("held: %+v", held)
	}
	if !strings.Contains(held[0].Why, "Reviewer is "+SameAccountNoRunsAsWhy+".") || strings.Contains(held[0].Why, "Resume or fix one") {
		t.Fatalf("hold %q: want the reason's own step only", held[0].Why)
	}
}

// While pull requests wait for a review and every reviewer launcher is held
// (its approvals can't count) or paused, the run says why no reviewer
// starts from the launchers' own state, even when Decide tried no reviewer
// start (here each head is already handed out) and so reported nothing
// about reviewers (#3145). Builders still work, so it isn't the
// repository's "no launcher is working" hold.
func TestRunNoReviewerHoldFromLaunchersState(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.addLauncher("l-builder00001", "acme/app", launcher.RoleBuilder)
	h.addLauncher("l-reviewer0001", "acme/app", launcher.RoleReviewer)
	h.addLauncher("l-reviewer0002", "acme/app", launcher.RoleReviewer).Paused = true
	h.runner.ReviewersCantApprove = func(context.Context, string, []launcher.Launcher, []launcher.Start) map[string]CantApprove {
		return map[string]CantApprove{"l-reviewer0001": CantApproveNoKey}
	}
	h.facts = RepoFacts{WaitingReview: []PRHead{{PR: 7, Head: "abc123"}, {PR: 8, Head: "def456"}},
		Handouts: []Handout{{PR: 7, Head: "abc123", At: h.clock.Now()}, {PR: 8, Head: "def456", At: h.clock.Now()}}}
	h.run()
	held := h.runner.Held("acme/app")
	if len(held) != 1 || held[0].Code != HoldNoLauncher || held[0].Role != RoleReviewer || held[0].PR != 0 {
		t.Fatalf("held: %+v", held)
	}
	for _, want := range []string{"No reviewer can be started for acme/app", "Reviewer is " + NoKeyWhy, "Reviewer is paused"} {
		if !strings.Contains(held[0].Why, want) {
			t.Errorf("hold %q lacks %q", held[0].Why, want)
		}
	}
	if n := len(h.kind.Calls()); n != 0 {
		t.Fatalf("%d starts sent", n)
	}

	// Nothing waits for a review: no hold.
	h.facts = RepoFacts{}
	h.run()
	if held := h.runner.Held("acme/app"); len(held) != 0 {
		t.Fatalf("held with nothing waiting: %+v", held)
	}

	// A reviewer launcher that works again: no hold either.
	h.runner.ReviewersCantApprove = nil
	h.facts = RepoFacts{WaitingReview: []PRHead{{PR: 7, Head: "abc123"}},
		Handouts: []Handout{{PR: 7, Head: "abc123", At: h.clock.Now()}}}
	h.run()
	for _, x := range h.runner.Held("acme/app") {
		if x.Role == RoleReviewer && x.Code == HoldNoLauncher {
			t.Fatalf("held with a working reviewer connection: %+v", x)
		}
	}
}

// When Decide itself tries a reviewer start and holds it for want of a
// launcher, the run doesn't add a second hold saying the same (#3145).
func TestRunNoReviewerHoldNotTwice(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.addLauncher("l-builder00001", "acme/app", launcher.RoleBuilder)
	h.addLauncher("l-reviewer0001", "acme/app", launcher.RoleReviewer).Paused = true
	h.facts = RepoFacts{WaitingReview: []PRHead{{PR: 7, Head: "abc123"}}}
	h.run()
	n := 0
	for _, x := range h.runner.Held("acme/app") {
		if x.Role == RoleReviewer && x.Code == HoldNoLauncher {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%d no-reviewer holds, want 1: %+v", n, h.runner.Held("acme/app"))
	}
}

// A held reviewer launcher without runs_as names Setup's one-click fix; one
// with runs_as set keeps the reviewer-key line (#2977).
func TestRunSameAccountHoldNamesOneClickFix(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		runsAs string
		want   string
		not    string
	}{
		{"", SameAccountNoRunsAsWhy, ""},
		{"builders-account", SameAccountWhy, "Use my account for the reviewer connections"},
	} {
		h := newHarness(t)
		h.addLauncher("l-reviewer0001", "acme/app", launcher.RoleReviewer).RunsAs = tc.runsAs
		h.runner.ReviewersCantApprove = func(context.Context, string, []launcher.Launcher, []launcher.Start) map[string]CantApprove {
			return map[string]CantApprove{"l-reviewer0001": CantApproveSameAccount}
		}
		h.freeTask()
		h.run()
		held := h.runner.Held("acme/app")
		if len(held) != 1 || !strings.Contains(held[0].Why, "Reviewer is "+tc.want+".") || strings.Contains(held[0].Why, "Resume or fix one") {
			t.Errorf("runs_as %q: hold %+v, want %q only", tc.runsAs, held, tc.want)
		}
		if tc.not != "" && strings.Contains(held[0].Why, tc.not) {
			t.Errorf("runs_as %q: hold names %q: %s", tc.runsAs, tc.not, held[0].Why)
		}
		if tc.runsAs == "" && !strings.Contains(held[0].Why, "Use my account for the reviewer connections") {
			t.Errorf("hold doesn't name the one-click fix: %s", held[0].Why)
		}
	}
}

// A launcher held because two reviewer runs in a row got no approval key
// says that reason and its own next step, not the same-account one (#2453).
func TestRunNoLauncherHoldNoKeyOwnStep(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.addLauncher("l-reviewer0001", "acme/app", launcher.RoleReviewer)
	h.runner.ReviewersCantApprove = func(context.Context, string, []launcher.Launcher, []launcher.Start) map[string]CantApprove {
		return map[string]CantApprove{"l-reviewer0001": CantApproveNoKey}
	}
	h.freeTask()
	h.run()
	held := h.runner.Held("acme/app")
	if len(held) != 1 || held[0].Code != HoldNoLauncher {
		t.Fatalf("held: %+v", held)
	}
	if !strings.Contains(held[0].Why, "Reviewer is "+NoKeyWhy+".") || strings.Contains(held[0].Why, "make a reviewer key") || strings.Contains(held[0].Why, "Resume or fix one") {
		t.Fatalf("hold %q: want the no-key reason and its own step only", held[0].Why)
	}
}

// #373: the same held reason logs at Info once, then at Debug while it
// stays; a new reason logs at Info again.
func TestHeldLogsAtInfoOnlyWhenNew(t *testing.T) {
	h := newHarness(t)
	h.addLauncher("l-paused000001", "acme/app", launcher.RoleBuilder).Paused = true
	h.freeTask()
	for i := 0; i < 3; i++ {
		h.run()
	}
	info := strings.Count(h.logs.String(), `level=INFO msg="dispatch: held"`)
	debug := strings.Count(h.logs.String(), `level=DEBUG msg="dispatch: held"`)
	if info != 1 || debug != 2 {
		t.Fatalf("held lines: %d at Info, %d at Debug, want 1 and 2:\n%s", info, debug, h.logs.String())
	}
	// Another reason (the budget is used up) is new: Info.
	h.store.mu.Lock()
	h.store.launchers[0].Paused = false
	h.store.mu.Unlock()
	for i := 0; i < DefaultBudget; i++ {
		h.addStart(fmt.Sprintf("s-%010x", i), "l-paused000001", launcher.RoleBuilder, 2*time.Hour, launcher.ResultSent)
	}
	h.run()
	if n := strings.Count(h.logs.String(), `level=INFO msg="dispatch: held"`); n != 2 {
		t.Fatalf("a new reason wasn't logged at Info:\n%s", h.logs.String())
	}
}

// A held reason keeps the time it was first seen while it stays in a row of
// runs, and starts again once it has gone away.
func TestHeldKeepsFirstSeen(t *testing.T) {
	h := newHarness(t)
	h.addLauncher("l-builder00001", "acme/app", launcher.RoleBuilder)
	for i := 0; i < DefaultBudget; i++ {
		h.addStart(fmt.Sprintf("s-%010x", i), "l-builder00001", launcher.RoleBuilder, 2*time.Hour, launcher.ResultSent)
	}
	h.freeTask()
	h.run()
	first := h.runner.Held("acme/app")
	if len(first) != 1 || first[0].Since.IsZero() {
		t.Fatalf("held: %v", first)
	}
	h.clock.Add(15 * time.Minute)
	h.freeTask()
	h.run()
	again := h.runner.Held("acme/app")
	if len(again) != 1 || !again[0].Since.Equal(first[0].Since) {
		t.Fatalf("the first time changed: %v then %v", first, again)
	}
	// The reason goes away, then comes back: its time starts again.
	h.freeTask()
	h.facts.DailyStarts = 60
	h.run()
	if got := h.runner.Held("acme/app"); got != nil {
		t.Fatalf("held after it went away: %v", got)
	}
	h.clock.Add(time.Minute)
	h.freeTask()
	h.facts.DailyStarts = 0
	h.run()
	back := h.runner.Held("acme/app")
	if len(back) == 0 || !back[0].Since.After(first[0].Since) {
		t.Fatalf("a reason that came back kept its old time: %v", back)
	}
}

// #461: a start sent after a failed answer lifts the failed hold; a failed
// answer with nothing after it still holds for LimitWindow.
func TestFailedHoldEndsAfterLaterSentStart(t *testing.T) {
	h := newHarness(t)
	h.addLauncher("l-builder0000a", "acme/app", launcher.RoleBuilder)
	h.addStart("s-00000000f1", "l-builder0000a", launcher.RoleBuilder, time.Minute, launcher.ResultFailed)
	starts := h.store.starts
	now := h.clock.Now()
	p := h.runner.newPool("acme/app", h.store.launchers, starts, now)
	if p.slots[0].ok(launcher.RoleBuilder, now) {
		t.Fatal("a connection whose last start failed isn't held back")
	}
	h.addStart("s-00000000s1", "l-builder0000a", launcher.RoleBuilder, 30*time.Second, launcher.ResultSent)
	p = h.runner.newPool("acme/app", h.store.launchers, h.store.starts, now)
	if !p.slots[0].ok(launcher.RoleBuilder, now) {
		t.Fatal("a sent start after the failed one didn't lift the hold")
	}
}

// #461: a run that ends with an error keeps the previous run's held
// reasons, so a reason is logged at Info once.
func TestHeldKeptAfterFailedRun(t *testing.T) {
	h := newHarness(t)
	h.addLauncher("l-paused000001", "acme/app", launcher.RoleBuilder)
	for i := 0; i < DefaultBudget; i++ {
		h.addStart(fmt.Sprintf("s-%010x", i), "l-paused000001", launcher.RoleBuilder, 2*time.Hour, launcher.ResultSent)
	}
	h.freeTask()
	h.run()
	good := h.runner.RepoFacts
	h.runner.RepoFacts = func(context.Context, string) (RepoFacts, error) {
		return RepoFacts{}, errors.New("boom")
	}
	if err := h.runner.Run(context.Background(), "acme/app"); err == nil {
		t.Fatal("expected an error")
	}
	if len(h.runner.Held("acme/app")) == 0 {
		t.Fatal("a failed run cleared the held reasons")
	}
	h.runner.RepoFacts = good
	h.run()
	if n := strings.Count(h.logs.String(), `level=INFO msg="dispatch: held"`); n != 1 {
		t.Fatalf("%d Info held lines, want 1:\n%s", n, h.logs.String())
	}
}

func TestRunNotesThePlanOfARepositoryWithoutLaunchers(t *testing.T) {
	h := newHarness(t)
	var noted []string
	h.runner.NotePlan = func(_ context.Context, repo string) { noted = append(noted, repo) }
	h.runner.RepoFacts = func(context.Context, string) (RepoFacts, error) {
		t.Error("the facts of a repository with no connections were read")
		return RepoFacts{}, nil
	}
	if err := h.runner.Run(context.Background(), "acme/app"); err != nil {
		t.Fatal(err)
	}
	if len(noted) != 1 || noted[0] != "acme/app" {
		t.Fatalf("noted = %v, want [acme/app]", noted)
	}
}

// NoneCanStart reads Decide's own no_launcher holds (#3145): one for a role
// with no launcher working counts, one for the work's tier only doesn't.
func TestHeldNoneCanStartReadsDecide(t *testing.T) {
	t.Parallel()
	hold := func(tiers map[Tier]int) HeldReason {
		f := Facts{Now: start0}
		f.Repo, f.PaceTarget, f.Budget = "o/r", 2, 24
		f.Launchers = map[Role]int{RoleReviewer: len(tiers)}
		f.LauncherTiers = map[Role]map[Tier]int{RoleReviewer: tiers}
		f.WaitingReview = []PRHead{{PR: 9, Head: "abc", Strong: true}}
		for _, h := range Decide(f).Held {
			if h.Code == HoldNoLauncher {
				return HeldReason{Why: h.Why, Code: h.Code, Role: h.Role, PR: h.PR}
			}
		}
		t.Fatalf("tiers %v: no no_launcher hold", tiers)
		return HeldReason{}
	}
	if h := hold(nil); !h.NoneCanStart(RoleReviewer) {
		t.Errorf("no reviewer connection: %+v doesn't count", h)
	}
	if h := hold(map[Tier]int{TierStandard: 1}); h.NoneCanStart(RoleReviewer) {
		t.Errorf("a tier only: %+v counts", h)
	}
	if h := hold(nil); h.NoneCanStart(RoleBuilder) {
		t.Errorf("a reviewer hold counts for builders: %+v", h)
	}
	if !(HeldReason{Code: HoldNoLauncher, Why: "no connection is working"}).NoneCanStart(RoleReviewer) {
		t.Error("no connection at all doesn't count")
	}
}

// #3144: the hold lines say the hold clears by itself.
func TestHoldLinesSayTheyClear(t *testing.T) {
	t.Parallel()
	for _, w := range []string{SameAccountWhy, SameAccountNoRunsAsWhy, NoKeyWhy} {
		if !strings.Contains(w, "30 minutes after the last reviewer start") {
			t.Errorf("hold line doesn't say it tries again by itself: %s", w)
		}
	}
}
