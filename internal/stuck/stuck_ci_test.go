package stuck

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
)

// CI that hasn't started: queued for 30 min or more, or the last two runs
// failed before their first step. One item for the repository however many
// pull requests, dated and named by the oldest; cleared once a run starts.
func TestFindCINotStarted(t *testing.T) {
	base := func(prs ...PR) Facts {
		return Facts{Now: now, Events: recent, LastAsked: at(tick), MainTests: TestsPassing, PRs: prs}
	}
	queued := func(n int, d time.Duration) PR {
		return PR{Number: n, HeadPushed: at(d + tick), Tests: TestsRunning, CIQueued: at(d)}
	}

	if got := Find(base(queued(5, CINotStartedAfter-tick))); len(got) != 0 {
		t.Fatalf("queued under the limit: got %+v, want nothing", got)
	}
	got := Find(base(queued(5, CINotStartedAfter)))
	if len(got) != 1 || got[0].Kind != CINotStarted || got[0].Ref != "" {
		t.Fatalf("queued at the limit: got %+v, want one ci_not_started for the repository", got)
	}
	if want := "CI hasn't started for 1 pull request for 30 min (oldest: PR #5)."; got[0].Why != want {
		t.Fatalf("why = %q, want %q", got[0].Why, want)
	}
	if want := "Check why the jobs don't start: no runner has their labels, the branch is on an older workflow, or Actions minutes ran out. Steps: /docs/ci-not-starting on your Mergepace server. Or run CI elsewhere."; got[0].Fix != want {
		t.Fatalf("fix = %q, want %q", got[0].Fix, want)
	}
	for _, bad := range []string{"self-hosted-runners", ".md", " docs/"} {
		if strings.Contains(got[0].Fix, bad) {
			t.Fatalf("fix %q names a repository path (%q); point to the guide page", got[0].Fix, bad)
		}
	}

	// Several pull requests: one item, from the oldest. A draft, and one
	// queued only briefly, don't count.
	draft := queued(1, 3*time.Hour)
	draft.Draft = true
	early := PR{Number: 7, Tests: TestsFailing, FailedEarly: 2, FailedEarlySince: at(40 * time.Minute)}
	got = Find(base(queued(560, time.Hour), queued(556, 45*time.Minute+30*time.Second), early, queued(9, 5*time.Minute), draft))
	if len(got) != 1 || got[0].Kind != CINotStarted {
		t.Fatalf("several: got %+v, want one ci_not_started", got)
	}
	if want := "CI hasn't started for 3 pull requests for 1 h (oldest: PR #560)."; got[0].Why != want {
		t.Fatalf("why = %q, want %q", got[0].Why, want)
	}
	if !got[0].Since.Equal(at(time.Hour)) {
		t.Fatalf("since = %v, want the oldest, %v", got[0].Since, at(time.Hour))
	}

	// Failed before the first step: only after two runs in a row.
	once := early
	once.FailedEarly = 1
	if got := Find(base(once)); len(got) != 0 {
		t.Fatalf("one early failure: got %+v, want nothing", got)
	}
	if got := Find(base(early)); len(got) != 1 || got[0].Why != "CI hasn't started for 1 pull request for 40 min (oldest: PR #7)." {
		t.Fatalf("two early failures: got %+v", got)
	}

	// A run started: nothing is queued any more, so the item is gone.
	started := queued(5, time.Hour)
	started.CIQueued = time.Time{}
	if got := Find(base(started)); len(got) != 0 {
		t.Fatalf("started: got %+v, want nothing", got)
	}
}

func TestCIStoppedItemSaysRunItAgain(t *testing.T) {
	f := Facts{Now: now, Events: recent, LastAsked: at(tick), MainTests: TestsPassing, MainTestsSince: at(10 * time.Hour),
		PRs: []PR{{Number: 8, HeadPushed: at(3 * time.Hour), TestsSince: at(45 * time.Minute), Tests: TestsStopped}}}
	got := Find(f)
	want := []Item{{CIStopped, "PR #8", at(45 * time.Minute), "CI was stopped on PR #8 for 45 min. Run it again.", fixFor(CIStopped, ""), false, "", nil, "", "", "", false}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v", got)
	}
	if !strings.Contains(got[0].Fix, "Checks tab") {
		t.Errorf("fix: %q", got[0].Fix)
	}
}

// With the pull request's Checks page known, the fix links it (#966).
func TestCIStoppedItemLinksChecks(t *testing.T) {
	link := "https://git.example/acme/app/pull/8/checks"
	f := Facts{Now: now, Events: recent, LastAsked: at(tick), MainTests: TestsPassing, MainTestsSince: at(10 * time.Hour),
		PRs: []PR{{Number: 8, HeadPushed: at(3 * time.Hour), TestsSince: at(45 * time.Minute), Tests: TestsStopped, ChecksURL: link}}}
	got := Find(f)
	if len(got) != 1 || got[0].Fix != fixFor(CIStopped, "")+" Checks: "+link {
		t.Fatalf("got %+v", got)
	}
	// The page links the row to the Checks page, so its fix leaves the
	// address off; other items show their fix as it is.
	if fix := got[0].PageFix(); fix != fixFor(CIStopped, "") {
		t.Fatalf("page fix: %q", fix)
	}
	f.PRs[0].ChecksURL = ""
	if got := Find(f); len(got) != 1 || got[0].Fix != fixFor(CIStopped, "") || got[0].PageFix() != fixFor(CIStopped, "") {
		t.Fatalf("without a Checks page: %+v", got)
	}
	main := Item{Kind: MainRed, Fix: RunnerLostFix + " Checks: https://git.example/run/1"}
	if fix := main.PageFix(); fix != main.Fix {
		t.Fatalf("main_red page fix: %q", fix)
	}
}

// CI that failed only in a clean-up step gets no builder: it shows as
// ci_stopped with "Re-run the run and check the runner", not as failing
// with nobody fixing it (#1132).
func TestCleanupOnlyItem(t *testing.T) {
	link := "https://git.example/acme/app/pull/8/checks"
	p := PR{Number: 8, HeadPushed: at(3 * time.Hour), TestsSince: at(45 * time.Minute), Tests: TestsFailing, CleanupOnly: true, ChecksURL: link}
	f := Facts{Now: now, Events: recent, LastAsked: at(tick), MainTests: TestsPassing, MainTestsSince: at(10 * time.Hour), PRs: []PR{p}}
	got := Find(f)
	want := []Item{{CIStopped, "PR #8", at(45 * time.Minute),
		"CI on PR #8 failed 45 min ago only in a clean-up step, not because of the code, so no builder is started for it.",
		CleanupFix + " Checks: " + link, false, "", nil, "", "", "", false}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v", got)
	}
	if fix := got[0].PageFix(); fix != CleanupFix || !strings.HasPrefix(fix, "Re-run the run and check the runner") {
		t.Fatalf("page fix: %q", fix)
	}
	f.PRs[0].TestsSince = at(CIStoppedAfter - tick)
	if got := Find(f); len(got) != 0 {
		t.Fatalf("under %s: %+v", CIStoppedAfter, got)
	}
	f.PRs[0].TestsSince, f.PRs[0].FixerOn = at(45*time.Minute), true
	if got := Find(f); len(got) != 0 {
		t.Fatalf("an agent is on it: %+v", got)
	}
	f.PRs[0].FixerOn, f.PRs[0].CleanupOnly = false, false
	if got := Find(f); len(got) != 1 || got[0].Kind != FailingNotFixed {
		t.Fatalf("a real failure: %+v, want failing_not_fixed", got)
	}
}

// #816: CI that stopped in a setup step tested nothing: it shows as
// ci_stopped saying the tests never ran and naming the step, with Run it
// again (or Mergepace's one re-run while that is still promised), never as
// failing with nobody fixing it. Without a step it stays a failure.
func TestSetupFailedItem(t *testing.T) {
	link := "https://git.example/acme/app/pull/8/checks"
	p := PR{Number: 8, HeadPushed: at(3 * time.Hour), TestsSince: at(45 * time.Minute), Tests: TestsFailing, SetupStep: "Run ./.github/actions/check-disk", ChecksURL: link}
	f := Facts{Now: now, Events: recent, LastAsked: at(tick), MainTests: TestsPassing, MainTestsSince: at(10 * time.Hour), PRs: []PR{p}}
	got := Find(f)
	if len(got) != 1 || got[0].Kind != CIStopped {
		t.Fatalf("got %+v", got)
	}
	if want := "The tests never ran on PR #8: CI stopped in the setup step “Run ./.github/actions/check-disk” 45 min ago, so there is no code to fix and no builder is started for it. Run it again."; got[0].Why != want {
		t.Fatalf("why %q\nwant %q", got[0].Why, want)
	}
	if !strings.HasPrefix(got[0].Fix, "Run it again: open the pull request's Checks tab") || !strings.HasSuffix(got[0].Fix, " Checks: "+link) || strings.Contains(got[0].Fix, "Team page") {
		t.Fatalf("fix %q", got[0].Fix)
	}
	f.RerunStoppedOn = true
	if got := Find(f); len(got) != 1 || !strings.HasSuffix(got[0].Why, "Mergepace runs it again once.") {
		t.Fatalf("re-run promised: %+v", got)
	}
	f.PRs[0].FixerOn = true
	if got := Find(f); len(got) != 0 {
		t.Fatalf("an agent is on it: %+v", got)
	}
	f.PRs[0].FixerOn, f.PRs[0].SetupStep = false, ""
	if got := Find(f); len(got) != 1 || got[0].Kind != FailingNotFixed {
		t.Fatalf("a real failure: %+v, want failing_not_fixed", got)
	}
}

// CI whose jobs never got a runner tested nothing: it shows as ci_stopped
// ("CI didn't run") with the runner and billing to fix, not as failing
// with nobody fixing it (#1339). Anything else stays a failure.
func TestNoRunnerItem(t *testing.T) {
	link := "https://git.example/acme/app/pull/8/checks"
	p := PR{Number: 8, HeadPushed: at(3 * time.Hour), TestsSince: at(45 * time.Minute), Tests: TestsFailing, NoRunner: true, ChecksURL: link}
	f := Facts{Now: now, BillingHint: ghBilling, Events: recent, LastAsked: at(tick), MainTests: TestsPassing, MainTestsSince: at(10 * time.Hour), PRs: []PR{p}}
	got := Find(f)
	want := []Item{{CIStopped, "PR #8", at(45 * time.Minute),
		"CI didn't run on PR #8: no job got a runner 45 min ago, so nothing was tested and no builder is started for it.",
		NoRunnerFix(ghBilling) + " Checks: " + link, true, "", nil, "", "", "", false}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v", got)
	}
	if fix := got[0].PageFix(); fix != NoRunnerFix(ghBilling) {
		t.Fatalf("page fix: %q", fix)
	}
	f.PRs[0].NoRunner = false
	if got := Find(f); len(got) != 1 || got[0].Kind != FailingNotFixed {
		t.Fatalf("a real failure: %+v, want failing_not_fixed", got)
	}
}

// Only checks from other apps that aren't required failed (a website
// preview): it shows as ci_stopped, naming the app, with one next step for
// a person, since no builder comes (#1365). Anything else stays a failure.
func TestOtherAppItem(t *testing.T) {
	link := "https://git.example/acme/app/pull/9/checks"
	p := PR{Number: 9, HeadPushed: at(3 * time.Hour), TestsSince: at(45 * time.Minute), Tests: TestsFailing, OtherApp: "Cloudflare Pages", ChecksURL: link}
	f := Facts{Now: now, Events: recent, LastAsked: at(tick), MainTests: TestsPassing, MainTestsSince: at(10 * time.Hour), PRs: []PR{p}}
	got := Find(f)
	want := []Item{{CIStopped, "PR #9", at(45 * time.Minute),
		"A check from Cloudflare Pages failed on PR #9 45 min ago; Mergepace can't fix that, so no builder is started for it.",
		OtherAppFix + " Checks: " + link, false, "Cloudflare Pages", nil, "", "", "", false}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v", got)
	}
	if fix := got[0].PageFix(); fix != OtherAppFix {
		t.Fatalf("page fix: %q", fix)
	}
	// An agent on it: nothing to report.
	f.PRs[0].FixerOn = true
	if got := Find(f); len(got) != 0 {
		t.Fatalf("fixer on: %+v, want nothing", got)
	}
	f.PRs[0].FixerOn, f.PRs[0].OtherApp = false, ""
	if got := Find(f); len(got) != 1 || got[0].Kind != FailingNotFixed {
		t.Fatalf("a real failure: %+v, want failing_not_fixed", got)
	}
}

// #1733: the repository's own CI finished and only another app's check
// (not required) still runs: after CIStoppedAfter it shows as ci_stopped,
// naming the app, and says what to do; before that, nothing. The item's
// OtherApp stays empty (it marks a failed check for notifications).
func TestOtherAppPendingItem(t *testing.T) {
	t.Parallel()

	link := "https://git.example/acme/app/pull/9/checks"
	p := PR{Number: 9, HeadPushed: at(time.Hour), TestsSince: at(31 * time.Minute), Tests: TestsRunning, OtherApp: "Cloudflare Pages", ChecksURL: link}
	f := Facts{Now: now, Events: recent, LastAsked: at(tick), MainTests: TestsPassing, MainTestsSince: at(10 * time.Hour), PRs: []PR{p}}
	fix := "Open the pull request's Checks tab and run it again in Cloudflare Pages, or remove it from the repository."
	want := []Item{{Kind: CIStopped, Ref: "PR #9", Since: at(31 * time.Minute),
		Why: "A check from Cloudflare Pages on PR #9 has been running for 31 min and hasn't finished; Mergepace waits for it.",
		Fix: fix + " Checks: " + link, RunAgain: true}}
	if got := Find(f); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	if got := Find(f)[0].PageFix(); got != fix {
		t.Fatalf("page fix: %q", got)
	}
	// 29 minutes: not yet.
	f.PRs[0].TestsSince = at(29 * time.Minute)
	if got := Find(f); len(got) != 0 {
		t.Fatalf("at 29 min: %+v, want nothing", got)
	}
	// A push since the own CI finished counts from the push.
	f.PRs[0].TestsSince, f.PRs[0].HeadPushed = at(time.Hour), at(20*time.Minute)
	if got := Find(f); len(got) != 0 {
		t.Fatalf("pushed 20 min ago: %+v, want nothing", got)
	}
	// Not known since when, or no other app named (own CI still running):
	// nothing.
	f.PRs[0].HeadPushed = at(time.Hour)
	for _, c := range []PR{{TestsSince: time.Time{}, OtherApp: "Cloudflare Pages"}, {TestsSince: at(time.Hour)}} {
		f.PRs[0].TestsSince, f.PRs[0].OtherApp = c.TestsSince, c.OtherApp
		if got := Find(f); len(got) != 0 {
			t.Fatalf("since %v, app %q: %+v, want nothing", c.TestsSince, c.OtherApp, got)
		}
	}
}

// Most of the start budget used holds nothing yet: Stuck now lists nothing
// for it, only the notifications tell admins (#883).
func TestFindBudgetNearNotStuck(t *testing.T) {
	now := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	got := Find(Facts{Now: now, Repo: "acme/app", Held: []HeldReason{{Why: "20 of today's 24 starts are used.", Since: now.Add(-time.Hour), Code: string(dispatch.HeldBudgetNear)}}})
	if len(got) != 0 {
		t.Errorf("Find = %+v, want nothing", got)
	}
}

func TestFindFlakyTests(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)
	ev := func(ago time.Duration, pr int, detail string) events.Event {
		return events.Event{At: now.Add(-ago), Repo: "acme/app", Kind: events.Flaky, PR: pr, Detail: detail}
	}
	f := Facts{Now: now, Repo: "acme/app", Events: []events.Event{
		ev(time.Hour, 0, "aaa111 test :: TestRace"),
		ev(2*time.Hour, 5, "bbb222 test :: TestRace | TestOther"),
		ev(3*time.Hour, 5, "bbb222 test :: TestRace"), // same commit again: counts once
		ev(5*time.Hour, 6, "ccc333 lint"),             // no test names: matched by job only
		ev(8*24*time.Hour, 0, "old000 test :: TestAncient"),
	}}
	got := Find(f)
	if len(got) != 3 {
		t.Fatalf("items = %+v", got)
	}
	if got[0].Kind != FlakyTest || got[0].Ref != "TestRace" || !strings.Contains(got[0].Why, "2 times") || !strings.Contains(got[0].Why, "1 on main, 1 on pull requests") {
		t.Fatalf("first = %+v", got[0])
	}
	if !strings.Contains(got[0].Fix, "Flaky test: TestRace") || !strings.Contains(got[0].Fix, "50 times in a row") || strings.Contains(got[0].Fix, "matched by job only") {
		t.Fatalf("fix = %q", got[0].Fix)
	}
	// The page shows the task in a Copy box, so its fix keeps only the
	// lead-in; API and MCP readers get the task in Fix as well.
	if !strings.HasPrefix(got[0].Copy, "Flaky test: TestRace") || !strings.Contains(got[0].Fix, got[0].Copy) || got[0].PageFix() != "Copy this task and give it to an agent:" {
		t.Fatalf("copy = %q, page fix = %q", got[0].Copy, got[0].PageFix())
	}
	last := got[1] // one commit each: the older first
	if last.Ref != "lint" || !strings.Contains(last.Why, "matched by job only") || !strings.Contains(last.Fix, "Matched by job only") {
		t.Fatalf("job item = %+v", last)
	}
	for _, it := range got {
		if it.Ref == "TestAncient" {
			t.Fatalf("an 8-day-old event counted: %+v", it)
		}
	}
}

func TestFindFlakyAfterRealItemsAndCapped(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)
	f := Facts{Now: now, Repo: "acme/app", MainTests: TestsFailing, MainTestsSince: now.Add(-time.Hour)}
	for i := range 15 {
		f.Events = append(f.Events, events.Event{At: now.Add(-time.Duration(i+1) * time.Hour * 10), Repo: "acme/app", Kind: events.Flaky,
			Detail: fmt.Sprintf("c%d job%d", i, i)})
	}
	got := Find(f)
	if len(got) != 1+MaxFlakyItems || got[0].Kind != MainRed || got[1].Kind != FlakyTest {
		t.Fatalf("items = %d, first %q", len(got), got[0].Kind)
	}
	f.Events = nil
	if got := Find(f); len(got) != 1 {
		t.Fatalf("no events, items = %+v", got)
	}
}

// A quiet claim reads "quiet for <time>", and no user text cites an issue
// number of Mergepace's own repository.
func TestQuietForAndNoIssueNumbers(t *testing.T) {
	t.Parallel()

	if got := QuietFor(65 * time.Minute); got != "quiet for 1 h 5 min" {
		t.Errorf("QuietFor = %q", got)
	}
	now := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	if Quiet(now.Add(-ClaimQuietAfter+time.Second), now) || !Quiet(now.Add(-ClaimQuietAfter), now) || Quiet(time.Time{}, now) {
		t.Error("Quiet should start at ClaimQuietAfter and ignore an unknown time")
	}
	for kind, fix := range fixes {
		if strings.Contains(fix, "(#") {
			t.Errorf("%s fix cites an issue number: %q", kind, fix)
		}
	}
}

// A ready task whose Paths line can't be read is a paths_unread item with
// its entry and the fix (#3391), the longest waiting first.
func TestPathsUnreadItems(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	f := Facts{Now: now, Unread: []UnreadPaths{
		{Ref: "#9", Entry: "added x.md", Since: now.Add(-time.Hour)},
		{Ref: "#8", Entry: "and their _test.go files", Since: now.Add(-3 * time.Hour)},
		{Ref: "#7", Entry: "no time"},
	}}
	got := unreadItems(f)
	if len(got) != 2 || got[0].Ref != "#8" || got[1].Ref != "#9" || got[0].Kind != PathsUnread {
		t.Fatalf("items %+v, want #8 then #9 as paths_unread", got)
	}
	if got[0].Fix != "Correct the issue's Paths line: and their _test.go files" || !strings.Contains(got[0].Why, "and their _test.go files") {
		t.Fatalf("item %+v, want the entry in why and fix", got[0])
	}
	// With the reason known, the fix says what to change.
	g := Facts{Now: now, Unread: []UnreadPaths{{Ref: "#6", Entry: "x.md [planner", Fix: "put notes in ( ) or on their own line, not in [ ]", Since: now}}}
	if got := unreadItems(g); len(got) != 1 || got[0].Fix != "Edit the issue's Paths line: put notes in ( ) or on their own line, not in [ ]." {
		t.Fatalf("items %+v, want the fix that names the change", got)
	}
	found := 0
	for _, it := range Find(f) {
		if it.Kind == PathsUnread {
			found++
		}
	}
	if found != 2 {
		t.Fatalf("Find listed %d paths_unread items, want 2", found)
	}
}

// A stopped run says what Mergepace does about it: with
// ci.rerun_stopped_on_pulls on and no re-run yet it runs it once; off, or
// already re-run, a person does, and off says where to turn it on.
func TestCIStoppedItemSaysIfMergepaceReruns(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		on, done       bool
		stopped        time.Duration // how long ago CI stopped
		sentence       string
		fixHas, fixNot string
	}{
		"on":         {true, false, 45 * time.Minute, "Mergepace runs it again once.", "Mergepace runs it again once", "rerun_stopped_on_pulls"},
		"off":        {false, false, 45 * time.Minute, "Run it again.", "rerun_stopped_on_pulls: true", "Mergepace runs it again once"},
		"on, re-ran": {true, true, 45 * time.Minute, "Run it again.", "Run it again: open", "rerun_stopped_on_pulls"},
		// Stopped before the setting was on, or the re-ran fact was lost in
		// a restart: no event is coming, so a person runs it.
		"on, long ago":  {true, false, CIRerunWindow + time.Minute, "Run it again.", "Run it again: open", "Mergepace runs it again once"},
		"on, in window": {true, false, CIRerunWindow - time.Minute, "Mergepace runs it again once.", "Mergepace runs it again once", "rerun_stopped_on_pulls"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := Facts{Now: now, Events: recent, LastAsked: at(tick), MainTests: TestsPassing, MainTestsSince: at(10 * time.Hour), RerunStoppedOn: c.on,
				PRs: []PR{{Number: 8, HeadPushed: at(3 * time.Hour), TestsSince: at(c.stopped), Tests: TestsStopped, RerunDone: c.done}}}
			got := Find(f)
			if len(got) != 1 || !strings.HasSuffix(got[0].Why, c.sentence) {
				t.Fatalf("got %+v, want it to end %q", got, c.sentence)
			}
			if !strings.Contains(got[0].Fix, c.fixHas) || strings.Contains(got[0].Fix, c.fixNot) {
				t.Errorf("fix: %q", got[0].Fix)
			}
		})
	}
}
