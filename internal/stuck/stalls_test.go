package stuck

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/dispatch"
)

// The held codes stuck reads are the dispatcher's.
func TestHeldCodesAreTheDispatchers(t *testing.T) {
	if heldNoLauncher != string(dispatch.HoldNoLauncher) || heldCINotStarted != string(dispatch.HoldCINotStarted) ||
		heldBudget != string(dispatch.HoldBudget) || heldHourlyLimit != string(dispatch.HoldHourlyLimit) ||
		heldFixMainStalled != string(dispatch.HeldFixMainStalled) || heldOpenQuestion != string(dispatch.HeldOpenQuestion) ||
		heldSilentFixer != string(dispatch.HeldSilentFixer) || heldChangesNotFixed != string(dispatch.HeldChangesNotFixed) ||
		heldChangesAnswered != string(dispatch.HeldChangesAnswered) || heldWatchOnly != string(dispatch.HoldWatchOnly) {
		t.Fatal("stuck's held codes differ from the dispatcher's")
	}
}

// merge_failed replaces approved_not_merged once Mergepace's merge was
// refused, with the code host's answer, at the same limit.
func TestFindMergeFailed(t *testing.T) {
	allowed := PR{Number: 12, HeadPushed: at(2 * time.Hour), Tests: TestsPassing, Needs: NeedsNothing,
		MergeAllowed: true, AllowedSince: at(ApprovedNotMergedAfter)}
	base := func(p PR) Facts {
		return Facts{Now: now, Events: recent, LastAsked: at(tick), MainTests: TestsPassing, PRs: []PR{p}}
	}
	if got := Find(base(allowed)); len(got) != 1 || got[0].Kind != ApprovedNotMerged {
		t.Fatalf("not tried: %+v", got)
	}
	failed := allowed
	failed.MergeFailed, failed.MergeAnswer = at(5*time.Minute), "Required status check \"tests\" is expected."
	got := Find(base(failed))
	if len(got) != 1 || got[0].Kind != MergeFailed || got[0].Ref != "PR #12" {
		t.Fatalf("tried and refused: %+v, want one merge_failed", got)
	}
	if want := `PR #12 could be merged 30 min ago; Mergepace tried to merge it and the code host answered: Required status check "tests" is expected.`; got[0].Why != want {
		t.Fatalf("why = %q, want %q", got[0].Why, want)
	}
	if !strings.Contains(got[0].Fix, "every 10 minutes") {
		t.Fatalf("fix = %q", got[0].Fix)
	}
	under := failed
	under.AllowedSince = at(ApprovedNotMergedAfter - tick)
	if got := Find(base(under)); len(got) != 0 {
		t.Fatalf("under the limit: %+v", got)
	}
	// Changes asked on the head still come first.
	asked := failed
	asked.ChangesAsked = at(3 * time.Hour)
	asked.HeadPushed = at(4 * time.Hour)
	if got := Find(base(asked)); len(got) != 1 || got[0].Kind != ChangesNotFixed {
		t.Fatalf("changes asked: %+v", got)
	}
}

// start_blocked: a start held back because no launcher can serve it, for
// 20 minutes, with the role's fix; intended holds stay held lines.
func TestFindStartBlocked(t *testing.T) {
	base := func(h ...HeldReason) Facts {
		return Facts{Now: now, Repo: "o/r", Events: recent, LastAsked: at(tick), MainTests: TestsPassing, Held: h}
	}
	why := "No reviewer can be started for o/r: no reviewer connection is working. Check its connection under Connections on the Agents page."
	blocked := HeldReason{Why: why, Since: at(StartBlockedAfter), Code: heldNoLauncher, Role: "reviewer"}
	got := Find(base(blocked))
	if len(got) != 1 || got[0].Kind != StartBlocked || got[0].Ref != "o/r" || got[0].Why != why {
		t.Fatalf("blocked 20 min: %+v", got)
	}
	if want := "Fix or add a connection for reviewers on the Agents page."; got[0].Fix != want {
		t.Fatalf("fix = %q, want %q", got[0].Fix, want)
	}
	blocked.Since = at(StartBlockedAfter - tick)
	if got := Find(base(blocked)); len(got) != 0 {
		t.Fatalf("under 20 min: %+v", got)
	}
	// No launcher at all (no role): the general fix.
	all := HeldReason{Why: "no connection is working: each is paused, broken, of an unknown kind, limited, failing or near its hourly limit", Since: at(time.Hour), Code: heldNoLauncher}
	if got := Find(base(all)); len(got) != 1 || got[0].Kind != StartBlocked || got[0].Fix != "Fix or add a connection on the Agents page." {
		t.Fatalf("no connection at all: %+v", got)
	}
	// Intended holds stay held, never start_blocked.
	for _, code := range []dispatch.HoldCode{dispatch.HoldBudget, dispatch.HoldHourlyLimit, dispatch.HoldPaused, dispatch.HoldWatchOnly, ""} {
		h := HeldReason{Why: "Today's 20 starts are used up.", Since: at(time.Hour), Code: string(code)}
		if got := Find(base(h)); len(got) != 1 || got[0].Kind != Held {
			t.Fatalf("code %q: %+v, want held", code, got)
		}
	}
	// The CI hold is said by the ci_not_started item, not a second line.
	ci := HeldReason{Why: "CI hasn't started …", Since: at(time.Hour), Code: heldCINotStarted}
	if got := Find(base(ci)); len(got) != 0 {
		t.Fatalf("CI hold: %+v, want nothing", got)
	}
}

// ci_not_started holds new work for 6 hours after it starts, then lapses;
// a run passing or "CI is fixed" (CICleared) counts again from then.
func TestCIHoldAndClearing(t *testing.T) {
	queued := PR{Number: 5, HeadPushed: at(3 * time.Hour), Tests: TestsRunning, CIQueued: at(2 * time.Hour)}
	f := Facts{Now: now, Events: recent, LastAsked: at(tick), MainTests: TestsPassing, PRs: []PR{queued}}
	items := Find(f)
	it, holds, lapsed := CIHold(items, time.Time{}, now)
	if !holds || lapsed || it.Kind != CINotStarted {
		t.Fatalf("2 h: holds %v lapsed %v %+v", holds, lapsed, it)
	}
	if why := CIHoldWhy(it); !strings.HasPrefix(why, it.Why) || !strings.Contains(why, "CI is fixed") {
		t.Fatalf("held reason %q", why)
	}
	if _, holds, lapsed := CIHold(items, time.Time{}, now.Add(CIHoldFor-2*time.Hour-tick)); !holds || lapsed {
		t.Fatal("just under 6 h: not holding")
	}
	if _, holds, lapsed := CIHold(items, time.Time{}, now.Add(CIHoldFor-2*time.Hour)); holds || !lapsed {
		t.Fatal("at 6 h: still holding, or not lapsed")
	}
	// The item's Since moved forward (a new head): still measured from
	// when the hold began.
	if _, holds, lapsed := CIHold(items, at(5*time.Hour), now.Add(CIHoldFor-5*time.Hour)); holds || !lapsed {
		t.Fatal("Since moved forward: held past 6 h from the start")
	}
	if _, holds, lapsed := CIHold(items, at(5*time.Hour), now.Add(CIHoldFor-5*time.Hour-tick)); !holds || lapsed {
		t.Fatal("Since moved forward: not holding before 6 h from the start")
	}
	if _, holds, lapsed := CIHold(nil, time.Time{}, now); holds || lapsed {
		t.Fatal("no item: holding")
	}

	// Cleared 10 minutes ago (a run passed, or someone pressed "CI is
	// fixed"): gone, and back once it has waited 30 minutes from then.
	f.CICleared = at(10 * time.Minute)
	if got := Find(f); len(got) != 0 {
		t.Fatalf("cleared 10 min ago: %+v", got)
	}
	f.CICleared = at(CINotStartedAfter)
	got := Find(f)
	if len(got) != 1 || got[0].Kind != CINotStarted || !got[0].Since.Equal(f.CICleared) {
		t.Fatalf("cleared 30 min ago and still queued: %+v", got)
	}
	// A clear from before the wait began changes nothing.
	f.CICleared = at(5 * time.Hour)
	if got := Find(f); len(got) != 1 || !got[0].Since.Equal(queued.CIQueued) {
		t.Fatalf("cleared before: %+v", got)
	}
}

// #2449: while no reviewer at all can be started, the start_blocked item
// stands for every head waiting for one, listed first, with how many, the
// longest wait and the launchers: no review_not_started item for each.
func TestFindNoReviewerFoldsWaits(t *testing.T) {
	t.Parallel()
	head := func(n int, d time.Duration) PR {
		p := notStarted(d)
		p.Number = n
		return p
	}
	why := "No reviewer can be started for o/r: Reviewer is broken; Reviewer (strong) is broken."
	blocked := HeldReason{Why: why, Since: at(StartBlockedAfter), Code: heldNoLauncher, Role: "reviewer", PR: "#24"}
	facts := func(h ...HeldReason) Facts {
		return Facts{Now: now, Repo: "o/r", Events: recent, LastAsked: at(tick), MainTests: TestsPassing, Starting: true,
			PRs: []PR{
				head(35, time.Hour), head(24, 2*time.Hour+41*time.Minute), head(42, 45*time.Minute),
				head(46, ReviewWaitingAfter-tick), // not waiting long enough to count
			},
			// Quiet for longer than the hold: listed after it all the same.
			Claims: []Claim{{Task: "#7", Agent: "octo/builder-1", LastNews: at(3 * time.Hour)}},
			Held:   h}
	}
	got := Find(facts(blocked))
	if kinds := kindsOf(got); !slices.Equal(kinds, []string{StartBlocked, ClaimQuiet}) {
		t.Fatalf("blocked: kinds %v, want one start_blocked first and no review_not_started", kinds)
	}
	it := got[0]
	if want := "3 pull requests wait for a review (oldest 2 h 41 min, PR #24): no reviewer can be started for o/r: Reviewer is broken; Reviewer (strong) is broken."; it.Why != want {
		t.Fatalf("why = %q, want %q", it.Why, want)
	}
	if it.Fix != startBlockedFix("reviewer") || it.Ref != "o/r" || !it.Since.Equal(blocked.Since) {
		t.Fatalf("item %+v", it)
	}
	if want := []string{"PR #24", "PR #35", "PR #42"}; !slices.Equal(it.Refs, want) {
		t.Fatalf("refs = %v, want %v", it.Refs, want)
	}

	// One head: said for that one.
	one := facts(blocked)
	one.PRs, one.Claims = one.PRs[:1], nil
	if got := Find(one); len(got) != 1 || got[0].Kind != StartBlocked ||
		got[0].Why != "PR #35 has waited 1 h for a review: no reviewer can be started for o/r: Reviewer is broken; Reviewer (strong) is broken." ||
		!slices.Equal(got[0].Refs, []string{"PR #35"}) {
		t.Fatalf("one head: %+v", got)
	}

	// No launcher at all works (no role): it holds reviewers back too.
	all := HeldReason{Why: "no connection is working: Reviewer is broken.", Since: at(time.Hour), Code: heldNoLauncher}
	if got := Find(facts(all)); !slices.Equal(kindsOf(got), []string{StartBlocked, ClaimQuiet}) ||
		got[0].Why != "3 pull requests wait for a review (oldest 2 h 41 min, PR #24): no connection is working: Reviewer is broken." ||
		got[0].Fix != startBlockedFix("") {
		t.Fatalf("no connection at all: %+v", got)
	}
}

// #3145: the dispatcher's hold read from the launchers' own state (every
// reviewer launcher held because its approvals can't count, or paused; no
// pull request of its own, since no start was tried) folds the waiting
// heads into one start_blocked item, as a hold from a tried start does.
func TestFindNoReviewerFromLaunchersStateFoldsWaits(t *testing.T) {
	t.Parallel()
	var prs []PR
	for i, n := range []int{3122, 3107, 3118, 3111, 3126, 3127, 3140, 3141} {
		p := notStarted(time.Hour + time.Duration(i)*time.Minute)
		p.Number = n
		prs = append(prs, p)
	}
	why := "No reviewer can be started for o/r: Reviewer is " + dispatch.SameAccountWhy + "; Reviewer (strong) is " + dispatch.NoKeyWhy + "; Reviewer (strong) is paused."
	blocked := HeldReason{Why: why, Since: at(time.Hour), Code: string(dispatch.HoldNoLauncher), Role: string(dispatch.RoleReviewer)}
	got := Find(Facts{Now: now, Repo: "o/r", Events: recent, LastAsked: at(tick), MainTests: TestsPassing, Starting: true, PRs: prs, Held: []HeldReason{blocked}})
	if kinds := kindsOf(got); !slices.Equal(kinds, []string{StartBlocked}) {
		t.Fatalf("kinds %v, want one start_blocked and no review_not_started: %+v", kinds, got)
	}
	if !strings.HasPrefix(got[0].Why, "8 pull requests wait for a review (oldest 1 h 7 min, PR #3141): no reviewer can be started for o/r: Reviewer is ") ||
		!strings.Contains(got[0].Why, "Reviewer (strong) is paused.") {
		t.Fatalf("why = %q", got[0].Why)
	}
	if len(got[0].Refs) != 8 || got[0].Refs[0] != "PR #3141" {
		t.Fatalf("refs = %v", got[0].Refs)
	}
}

// A repository where nothing starts reviewers (no connection has the role)
// shows one item for every head that waits for one, with what to do about
// it, as when its reviewer launchers are all broken; it never says that
// Mergepace starts reviewers.
func TestFindNothingStartsReviewersFoldsWaits(t *testing.T) {
	t.Parallel()
	young, old := notStarted(time.Hour), notStarted(2*time.Hour)
	old.Number = 13
	fresh := notStarted(ReviewWaitingAfter - tick)
	fresh.Number = 14
	f := Facts{Now: now, Repo: "o/r", Events: recent, LastAsked: at(tick), MainTests: TestsPassing, Starting: true, NoReviewer: true, PRs: []PR{young, old, fresh}}
	got := Find(f)
	if len(got) != 1 {
		t.Fatalf("%d items, want one for both heads: %+v", len(got), got)
	}
	it := got[0]
	if it.Kind != StartBlocked || it.Ref != "o/r" || !it.Since.Equal(at(2*time.Hour)) || !slices.Equal(it.Refs, []string{"PR #13", "PR #12"}) ||
		it.Why != "2 pull requests wait for a review (oldest 2 h, PR #13): no connection here starts reviewers." || it.Fix != NoReviewerFix {
		t.Fatalf("item %+v", it)
	}

	// The dispatcher's own hold says why no reviewer comes: said once.
	f.Held = []HeldReason{{Why: "No reviewer can be started for o/r: Reviewer is broken.", Since: at(time.Hour), Code: heldNoLauncher, Role: "reviewer"}}
	if got := Find(f); len(got) != 1 || got[0].Fix != startBlockedFix("reviewer") || len(got[0].Refs) != 2 {
		t.Fatalf("with a hold: %+v", got)
	}

	// Nothing waits for a reviewer: nothing to say.
	f.Held, f.PRs = nil, []PR{fresh}
	if got := Find(f); len(got) != 0 {
		t.Fatalf("no head waits long enough: %+v", got)
	}
	// Paused: the pause is why, for each head.
	f.PRs, f.Paused = []PR{young}, PauseAll
	if got := Find(f); len(got) != 1 || got[0].Kind != ReviewNotStarted {
		t.Fatalf("paused: %+v", got)
	}
}

// #2449: when a reviewer can still be started, or the hold isn't old
// enough to be listed, each head keeps its own review_not_started item, as
// before.
func TestFindReviewerCanStartKeepsEachWait(t *testing.T) {
	t.Parallel()
	a, b := notStarted(time.Hour), notStarted(2*time.Hour)
	b.Number = 13
	perPR := func(got []Item) []string {
		var refs []string
		for _, it := range got {
			if it.Kind == ReviewNotStarted {
				refs = append(refs, it.Ref)
			}
			if len(it.Refs) > 0 {
				t.Errorf("%s item stands for %v", it.Kind, it.Refs)
			}
		}
		return refs
	}
	for name, h := range map[string][]HeldReason{
		"no hold":           nil,
		"hold under 20 min": {{Why: "No reviewer can be started for o/r: Reviewer is broken.", Since: at(StartBlockedAfter - tick), Code: heldNoLauncher, Role: "reviewer"}},
		"only a tier": {{Why: "No reviewer can be started for o/r: the work needs a strong agent and no reviewer connection of that tier or stronger is working. Give a connection that tier on the Agents page.",
			Since: at(time.Hour), Code: heldNoLauncher, Role: "reviewer", PR: "#12"}},
		"builders":     {{Why: "No builder can be started for o/r: Builder is broken.", Since: at(time.Hour), Code: heldNoLauncher, Role: "builder"}},
		"another hold": {{Why: "Today's 20 starts are used up.", Since: at(time.Hour), Code: heldBudget, Role: "reviewer"}},
	} {
		got := Find(Facts{Now: now, Repo: "o/r", Events: recent, LastAsked: at(tick), MainTests: TestsPassing, Starting: true, PRs: []PR{a, b}, Held: h})
		if refs := perPR(got); !slices.Equal(refs, []string{"PR #13", "PR #12"}) {
			t.Errorf("%s: review_not_started for %v, want PR #13 and PR #12: %+v", name, refs, got)
		}
		for _, it := range got {
			if it.Kind == ReviewNotStarted && it.Fix != reviewNotStartedFix(true) {
				t.Errorf("%s: fix %q", name, it.Fix)
			}
		}
	}
}

// The dispatcher's no_launcher holds read as stuck reads them: one for a
// role with no launcher working blocks every reviewer; one for a tier only
// doesn't (tierOnly).
func TestBlocksEveryReviewerReadsTheDispatcher(t *testing.T) {
	t.Parallel()
	hold := func(tiers map[dispatch.Tier]int) HeldReason {
		f := dispatch.Facts{Now: now}
		f.Repo, f.PaceTarget = "o/r", 2
		f.Budget = 24
		f.Launchers = map[dispatch.Role]int{dispatch.RoleReviewer: len(tiers)}
		f.LauncherTiers = map[dispatch.Role]map[dispatch.Tier]int{dispatch.RoleReviewer: tiers}
		f.Down = map[dispatch.Role][]string{dispatch.RoleReviewer: {"Reviewer"}}
		f.WaitingReview = []dispatch.PRHead{{PR: 9, Head: "abc", Strong: true}}
		for _, h := range dispatch.Decide(f).Held {
			if h.Code == dispatch.HoldNoLauncher {
				return HeldReason{Why: h.Why, Code: string(h.Code), Role: string(h.Role)}
			}
		}
		t.Fatalf("tiers %v: no no_connection hold", tiers)
		return HeldReason{}
	}
	if h := hold(nil); !blocksEveryReviewer(h) {
		t.Errorf("no reviewer connection working: %+v doesn't block every reviewer", h)
	}
	if h := hold(map[dispatch.Tier]int{dispatch.TierStandard: 1}); blocksEveryReviewer(h) {
		t.Errorf("only the strong tier missing: %+v blocks every reviewer", h)
	}
}

// A task issue waiting for an answer is a needs_answer item with its wait
// and the fix naming the label; the list is capped at MaxItems.
func TestFindNeedsAnswer(t *testing.T) {
	base := Facts{Now: now, Events: recent, LastAsked: at(tick), MainTests: TestsPassing, QuestionLabel: "needs-answer"}
	if got := Find(base); len(got) != 0 {
		t.Fatalf("nothing asked: %+v", got)
	}
	f := base
	f.Asked = []Asked{{Ref: "#9", Since: at(30 * time.Minute)}, {Ref: "#7", Since: at(2 * time.Hour)}, {Ref: "#8"}}
	got := Find(f)
	if len(got) != 2 || got[0].Kind != NeedsAnswer || got[0].Ref != "#7" || got[1].Ref != "#9" {
		t.Fatalf("got %+v, want #7 then #9 (the longest first, no time: not listed)", got)
	}
	if want := "#7 has waited 2 h for an answer to a question."; got[0].Why != want {
		t.Errorf("why %q, want %q", got[0].Why, want)
	}
	if want := "Answer the question on the issue, then remove needs-answer and put the task label back."; got[0].Fix != want {
		t.Errorf("fix %q, want %q", got[0].Fix, want)
	}
	f.Asked = nil
	for i := range MaxItems + 5 {
		f.Asked = append(f.Asked, Asked{Ref: "#" + strings.Repeat("1", i+1), Since: at(time.Hour)})
	}
	if got := Find(f); len(got) != MaxItems {
		t.Errorf("%d items, want the cap %d", len(got), MaxItems)
	}
}

// A needs_answer item says what is asked and links to it, counted from the
// question line (#3365); a question already answered is a question_settled
// item with the label to remove, listed at once whatever its age.
func TestFindNeedsAnswerLineAndSettled(t *testing.T) {
	f := Facts{Now: now, Events: recent, LastAsked: at(tick), MainTests: TestsPassing, QuestionLabel: "needs-answer"}
	f.Asked = []Asked{
		{Ref: "#9", Since: at(time.Minute), Settled: true, NotTask: true},
		{Ref: "#7", Since: at(2 * time.Hour), Line: "Owner? which table?", Link: "https://example.test/c/1"},
		{Ref: "#8", Since: at(time.Minute), Line: "Question: done?", Link: "https://example.test/c/2", Settled: true},
	}
	got := Find(f)
	if len(got) != 3 {
		t.Fatalf("got %+v", got)
	}
	byRef := map[string]Item{got[0].Ref: got[0], got[1].Ref: got[1], got[2].Ref: got[2]}
	if n := byRef["#9"]; n.Fix != "Remove needs-answer." {
		t.Errorf("question_settled on a non-task: Fix %q", n.Fix)
	}
	a, s := byRef["#7"], byRef["#8"]
	if a.Kind != NeedsAnswer || a.Link != "https://example.test/c/1" || a.Why != "#7 has waited 2 h for an answer: Owner? which table?" {
		t.Errorf("needs_answer item %+v", a)
	}
	if s.Kind != QuestionSettled || s.Why != "No open question left on #8." || s.RemoveLabel != "needs-answer" || s.Fix != "Remove needs-answer so it is handed out again." {
		t.Errorf("question_settled item %+v", s)
	}
}
