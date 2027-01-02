package stuck

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
)

// Each held reason's fix comes from its code, not its words (#795).
func TestFindHeldFixes(t *testing.T) {
	now := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		code dispatch.HoldCode
		fix  string
	}{
		{dispatch.HoldBudget, "Raise “Agent starts a day” on Agents › How much, or wait until the oldest start is a day old."},
		{dispatch.HoldHourlyLimit, "Nothing to do: Mergepace starts agents again within the hour."},
		{dispatch.HeldFixMainStalled, "Fix that pull request yourself, or close it: while it is open Mergepace starts no other fixer for main. Once it is closed, a new fixer is started."},
		{dispatch.HeldFixMainRefused, "Close that pull request, or move its change to the branch the fix-main task names: while main is broken, only that task's pull request may merge. Mergepace starts a fixer for main meanwhile."},
		{dispatch.HeldOpenQuestion, "Answer the question on that task and remove the label: a builder is started at the next run."},
		{dispatch.HeldSilentFixer, "If its CI stopped before any test ran, run it again on its Checks tab first. Otherwise check the builder connection on the Agents page, then fix the pull request yourself, or ask for changes again."},
		{dispatch.HeldChangesNotFixed, "Read the review and the builders' comments on the pull request. Then fix it yourself, or ask for changes again."},
		{dispatch.HeldChangesAnswered, "It waits for a second review of the same commit: review the pull request yourself, or wait for a reviewer."},
		{dispatch.HeldApprovedNoLine, "If the pull request can merge, post that line on it yourself; if not, ask for changes again."},
		{dispatch.HeldReviewStands, "Ask whoever asked for changes on the pull request to review it again; if it still needs changes, fix it yourself."},
		{dispatch.HoldWatchOnly, "Mergepace only watches here. An admin changes that on Merging, under “Who merges”."},
		{dispatch.HoldCodeHostLimit, "Wait for the code host's limit to reset: Mergepace starts agents again by itself then."},
		{dispatch.HoldReviewParallel, "Wait for a reviewer to finish, or raise “How many at once?” under Reviewers on the Agents page."},
		{dispatch.HeldMostAgents, "To allow more, an admin raises “Agents at once” on the Agents page."},
		{dispatch.HoldPaused, "Wait a few minutes: agents start again once Mergepace can read the repository's settings."},
		{dispatch.HoldMainBroken, MainBrokenFix},
		{"", "Open Agents, then Connections, to see why it didn't start."},
	} {
		// Words that once picked another fix don't count.
		for _, why := range []string{"something else", "Today's 5 starts are used up.", "no connection is working: each is paused"} {
			got := Find(Facts{Now: now, Repo: "acme/app", Held: []HeldReason{{Why: why, Since: now.Add(-time.Hour), Code: string(c.code)}}})
			if len(got) != 1 || got[0].Kind != Held || got[0].Fix != c.fix {
				t.Errorf("code %q, why %q: %+v, want the fix %q", c.code, why, got, c.fix)
			}
		}
	}
}

// A code host limit or a used-up start budget that knows when it resets
// says the time in its fix, with the day when it isn't today's; a reset
// that isn't known or is past says how it resets instead (#1419, #1456).
func TestFindHeldFixSaysTheReset(t *testing.T) {
	now := time.Date(2026, 11, 6, 12, 0, 0, 0, time.FixedZone("EST", -5*3600))
	for code, f := range map[dispatch.HoldCode]struct{ at, unknown string }{
		dispatch.HoldCodeHostLimit: {"Wait for the reset at %s: Mergepace starts agents again by itself then.", "Wait for the code host's limit to reset: Mergepace starts agents again by itself then."},
		dispatch.HoldBudget:        {"Raise “Agent starts a day” on Agents › How much, or wait until %s.", "Raise “Agent starts a day” on Agents › How much, or wait until the oldest start is a day old."},
	} {
		checkHeldFixByUntil(t, now, map[time.Time]string{
			now.Add(25 * time.Minute): fmt.Sprintf(f.at, "17:25 UTC"),
			now.Add(13 * time.Hour):   fmt.Sprintf(f.at, "7 Nov 06:00 UTC"),
			now.Add(-time.Minute):     f.unknown,
			{}:                        f.unknown,
		}, code)
	}
}

// A held reason that knows its pull request and task names them in its
// fix (#1173).
func TestFindHeldFixesNameThePR(t *testing.T) {
	now := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		code dispatch.HoldCode
		fix  string
	}{
		{dispatch.HeldFixMainStalled, "Fix #9 yourself, or close it: while it is open Mergepace starts no other fixer for main. Once it is closed, a new fixer is started."},
		{dispatch.HeldFixMainRefused, "Close #9, or move its change to the branch the fix-main task names: while main is broken, only that task's pull request may merge. Mergepace starts a fixer for main meanwhile."},
		{dispatch.HeldOpenQuestion, "Answer the question on #12 and remove the label: a builder is started at the next run."},
		{dispatch.HeldSilentFixer, "If its CI stopped before any test ran, run it again on its Checks tab first. Otherwise check the builder connection on the Agents page, then fix #9 yourself, or ask for changes again."},
		{dispatch.HeldChangesNotFixed, "Read the review and the builders' comments on #9. Then fix it yourself, or ask for changes again."},
		{dispatch.HeldChangesAnswered, "It waits for a second review of the same commit: review #9 yourself, or wait for a reviewer."},
		{dispatch.HeldApprovedNoLine, "If #9 can merge, post that line on it yourself; if not, ask for changes again."},
		{dispatch.HeldReviewStands, "Ask whoever asked for changes on #9 to review it again; if it still needs changes, fix it yourself."},
		{dispatch.HoldBudget, "Raise “Agent starts a day” on Agents › How much, or wait until the oldest start is a day old."},
	} {
		got := Find(Facts{Now: now, Repo: "acme/app", Held: []HeldReason{{Why: "held", Since: now.Add(-time.Hour), Code: string(c.code), PR: "#9", Task: "#12"}}})
		if len(got) != 1 || got[0].Fix != c.fix {
			t.Errorf("code %q: %+v, want the fix %q", c.code, got, c.fix)
		}
	}
}

// A held task that isn't an issue ref (a branch name) isn't named in the
// fix: "that task" stands for it.
func TestFindHeldFixTaskNotAnIssue(t *testing.T) {
	now := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	for task, want := range map[string]string{
		"claude/12-fix-login": "Answer the question on that task and remove the label: a builder is started at the next run.",
		"#":                   "Answer the question on that task and remove the label: a builder is started at the next run.",
		"#12a":                "Answer the question on that task and remove the label: a builder is started at the next run.",
		"":                    "Answer the question on that task and remove the label: a builder is started at the next run.",
		"#12":                 "Answer the question on #12 and remove the label: a builder is started at the next run.",
	} {
		got := Find(Facts{Now: now, Repo: "acme/app", Held: []HeldReason{{Why: "held", Since: now.Add(-time.Hour), Code: string(dispatch.HeldOpenQuestion), Task: task}}})
		if len(got) != 1 || got[0].Fix != want {
			t.Errorf("task %q: %+v, want the fix %q", task, got, want)
		}
	}
}

func TestFindMergeConflictWords(t *testing.T) {
	p := PR{Number: 14, HeadPushed: at(5 * time.Hour), Conflict: at(2 * time.Hour), Base: "main"}
	for _, starting := range []bool{true, false} {
		f := Facts{Now: now, Events: recent, LastAsked: at(tick), MainTests: TestsPassing, PRs: []PR{p}, Starting: starting}
		items := Find(f)
		if len(items) != 1 {
			t.Fatalf("starting %v: items = %+v, want one", starting, items)
		}
		it := items[0]
		if it.Kind != MergeConflict || it.Ref != "PR #14" || !it.Since.Equal(at(2*time.Hour)) {
			t.Errorf("item = %+v", it)
		}
		if want := "PR #14 has had a merge conflict with main for 2 h."; it.Why != want {
			t.Errorf("why = %q, want %q", it.Why, want)
		}
		want := "Mergepace starts a builder to merge main into its branch and fix the conflicts"
		if !starting {
			want = "Mergepace starts no agents for this repository, so no builder was started: add a builder connection on the Agents page"
		}
		if !strings.HasPrefix(it.Fix, want) {
			t.Errorf("starting %v: fix = %q, want it to start %q", starting, it.Fix, want)
		}
		// The budget is named as the page names it (#1270).
		if starting && !strings.Contains(it.Fix, "“Agent starts a day” on Agents › How much") {
			t.Errorf("fix = %q: want “Agent starts a day” on Agents › How much", it.Fix)
		}
	}
}

// #1517: every code the dispatcher holds work back with has its own fix:
// none reaches "Open Agents, then Connections, to see why it didn't start.".
func TestHeldFixEveryCode(t *testing.T) {
	for _, code := range dispatch.HoldCodes {
		h := HeldReason{Why: "held", Since: now.Add(-time.Hour), Code: string(code)}
		for _, paused := range []string{PauseNone, PauseAll, PauseStarts} {
			if fix := heldFixPaused(h, now, paused); fix == "" || strings.Contains(fix, "dispatcher's log") {
				t.Errorf("code %q, paused %q: fix %q", code, paused, fix)
			}
		}
		if fix := HeldFix(h, now); fix == "" || strings.Contains(fix, "dispatcher's log") {
			t.Errorf("code %q: banner fix %q", code, fix)
		}
	}
}

// #4393: a fixer held because its task is held for a person names what the
// person does (allow it on Today, or correct its Paths line), never that
// there's nothing to do.
func TestHeldFixNeedsPerson(t *testing.T) {
	t.Parallel()
	if heldNeedsPerson != string(dispatch.HeldNeedsPerson) {
		t.Fatal("stuck's needs_person code differs from the dispatcher's")
	}
	h := HeldReason{Why: dispatch.PersonHoldsWhy("#3", 9), Since: now.Add(-time.Hour), Code: string(dispatch.HeldNeedsPerson), PR: "#9", Task: "#3"}
	want := "Allow #3 on the repository's Today page, or correct its Paths line if Today says it can't be read: a builder is started for #9 at the next run."
	for _, paused := range []string{PauseNone, PauseStarts} {
		if fix := heldFixPaused(h, now, paused); fix != want {
			t.Errorf("paused %q: fix %q, want %q", paused, fix, want)
		}
	}
	if fix := HeldFix(h, now); fix != want || strings.Contains(fix, "Nothing to do") {
		t.Errorf("banner fix %q, want %q", fix, want)
	}
}

// #4203: a fixer held for another pull request's files names it and says it
// starts by itself; stuck reads the holder from dispatch's sentence.
func TestHeldFixFilesHeld(t *testing.T) {
	for _, by := range []string{"PR #4199", "builder-2 on #796"} {
		why := dispatch.FilesHeldWhy(by, 4196)
		if got := filesHeldBy(why); got != by {
			t.Fatalf("filesHeldBy(%q) = %q, want %q", why, got, by)
		}
		fix := HeldFix(HeldReason{Why: why, Since: now, Code: string(dispatch.HeldFilesHeld), PR: "#4196"}, now)
		for _, want := range []string{"#4196", by, "starts for"} {
			if !strings.Contains(fix, want) {
				t.Errorf("fix %q lacks %q", fix, want)
			}
		}
	}
}

// #1778: only the items that add a Rules address (review_waiting, held)
// lose it on the page; other items keep their fix whole.
func TestPageFixRulesOnlyWhereAdded(t *testing.T) {
	t.Parallel()
	fix := "Do this. Rules: /r/acme/app/rules"
	if i := (Item{Kind: ClaimQuiet, Fix: fix}); i.PageFix() != fix || i.RulesPage() != "" {
		t.Errorf("claim_quiet: page fix %q, rules %q", i.PageFix(), i.RulesPage())
	}
	if i := (Item{Kind: Held, Fix: "Read the Rules: they say why."}); i.PageFix() != i.Fix || i.RulesPage() != "" {
		t.Errorf("held, words only: page fix %q, rules %q", i.PageFix(), i.RulesPage())
	}
	if i := (Item{Kind: ReviewWaiting, Fix: fix}); i.PageFix() != "Do this." || i.RulesPage() != "/r/acme/app/rules" {
		t.Errorf("review_waiting: page fix %q, rules %q", i.PageFix(), i.RulesPage())
	}
}

// A fix-main pull request the dispatcher says isn't moving is named in the
// stuck list, with what to do about it (#740).
func TestFindStalledFixMainPR(t *testing.T) {
	why := dispatch.FixMainStalledPrefix + "12, isn't moving: CI is failing on it, and no builder is on it."
	got := Find(Facts{Now: now, Repo: "acme/app", Events: recent, LastAsked: at(tick), MainTests: TestsFailing, MainTestsSince: at(time.Hour), Starting: true,
		Held: []HeldReason{{Why: why, Since: at(20 * time.Minute), Code: string(dispatch.HeldFixMainStalled)}}})
	if len(got) != 2 || got[0].Kind != MainRed || got[1].Kind != Held {
		t.Fatalf("items = %+v, want main_red then held", got)
	}
	if !strings.Contains(got[1].Why, "PR #12") || !strings.Contains(got[1].Fix, "close it") {
		t.Errorf("item = %+v, want it to name PR #12 and say to fix or close it", got[1])
	}
}

// A lost runner (#852): one main item, saying so, whose fix is to re-run
// the run, with its link; real failures keep the usual fix.
func TestMainRunnerLost(t *testing.T) {
	link := "https://git.example/o/r/actions/runs/42371149847"
	f := Facts{Now: now, MainTests: TestsFailing, MainTestsSince: at(12 * time.Minute), MainRunnerLost: link}
	items := Find(f)
	if len(items) != 1 || items[0].Kind != MainRed || items[0].Ref != "main" {
		t.Fatalf("items = %+v, want one main_red item", items)
	}
	if items[0].Fix != "Re-run the run and check the runner: "+link || !strings.Contains(items[0].Why, "runner was lost") {
		t.Fatalf("item = %+v", items[0])
	}
	f.MainTestsSince = at(MainRedAfter - tick)
	if items := Find(f); len(items) != 0 {
		t.Fatalf("under %s: %+v, want none", MainRedAfter, items)
	}
	f.MainTestsSince, f.MainRunnerLost = at(12*time.Minute), ""
	if items := Find(f); len(items) != 1 || items[0].Fix != fixes[MainRed] {
		t.Fatalf("real failure: %+v, want the usual fix", items)
	}
	f.MainTests, f.MainRunnerLost = TestsPassing, link
	if items := Find(f); len(items) != 0 {
		t.Fatalf("green: %+v, want none", items)
	}
}

// A failing pull request nobody fixes says why and what to do, in plain
// words, by whether a builder already tried its head and whether
// Mergepace starts agents (#965).
func TestFailingNotFixedText(t *testing.T) {
	for name, c := range map[string]struct {
		tried    time.Time
		starting bool
		job, url string
		why, fix string
	}{
		// A failed duplicate-code step is no test: the line names the job
		// and links it, and never says "tests" (#328).
		"named job": {starting: true, job: "test (rest)", url: "https://git.example/run/9",
			why: "PR #913 can't merge yet. The CI check test (rest) has been failing for 2 h 40 min (https://git.example/run/9). No agent has tried yet. Nobody is on it now. Mergepace starts one as soon as it may.",
			fix: "Mergepace starts a builder to fix it, one for each new commit."},
		"never tried, starting": {starting: true,
			why: "PR #913 can't merge yet. A CI check has been failing for 2 h 40 min. No agent has tried yet. Nobody is on it now. Mergepace starts one as soon as it may.",
			fix: "Mergepace starts a builder to fix it, one for each new commit."},
		"tried": {tried: at(2*time.Hour + 35*time.Minute), starting: true,
			why: "PR #913 can't merge yet. A CI check has been failing for 2 h 40 min. An agent last tried 2 h 35 min ago and stopped without a fix. Nobody is on it now.",
			fix: "Read the builder's comment on the pull request, then push a fix or close the pull request."},
		"not starting": {
			why: "PR #913 can't merge yet. A CI check has been failing for 2 h 40 min. No agent has tried yet. Nobody is on it now.",
			fix: "Mergepace starts no agents for this repository, so no builder was started: add a builder connection on the Agents page, or fix it yourself."},
	} {
		got := Find(Facts{Now: now, Events: recent, LastAsked: at(tick), MainTests: TestsPassing, Starting: c.starting,
			PRs: []PR{{Number: 913, TestsSince: at(2*time.Hour + 40*time.Minute), Tests: TestsFailing, FixerTried: c.tried, FailedJob: c.job, FailedURL: c.url}}})
		if len(got) != 1 || got[0].Kind != FailingNotFixed || got[0].Ref != "PR #913" {
			t.Fatalf("%s: %+v, want one failing_not_fixed item for PR #913", name, got)
		}
		if got[0].Why != c.why || !strings.HasPrefix(got[0].Fix, c.fix) {
			t.Errorf("%s:\nwhy %q\nfix %q\nwant why %q, fix starting %q", name, got[0].Why, got[0].Fix, c.why, c.fix)
		}
		if want := latest(at(2*time.Hour+40*time.Minute), c.tried); !got[0].Since.Equal(want) {
			t.Errorf("%s: since %v, want %v", name, got[0].Since, want)
		}
	}
}

// #1536 item 1: while starting agents is paused, merge_conflict and
// failing_not_fixed point to Resume, not to a builder that won't start.
func TestPausedConflictAndFailingFixes(t *testing.T) {
	for _, paused := range []string{PauseAll, PauseStarts} {
		resume := resumeFix(paused)
		for name, fix := range map[string]string{
			"conflict":    conflictFix("main", paused, true),
			"failing":     failingFix(false, paused, true),
			"failing_try": failingFix(true, paused, true),
		} {
			if !strings.Contains(fix, resume) || strings.Contains(fix, "Mergepace starts a builder") {
				t.Errorf("%s while %q: %q, want it to say %q", name, paused, fix, resume)
			}
		}
	}
	if got := conflictFix("main", PauseNone, true); !strings.HasPrefix(got, "Mergepace starts a builder") {
		t.Errorf("not paused: %q", got)
	}
}

// #1537: the starts-only pause's fix names the choice on
// Agents, not an API call.
func TestResumeStartsFixNamesTheButton(t *testing.T) {
	t.Parallel()
	if !strings.Contains(ResumeStartsFix, "Resume starts") || !strings.Contains(ResumeStartsFix, "Agents at once") || strings.Contains(ResumeStartsFix, "/api/") {
		t.Fatalf("ResumeStartsFix %q: want the choice on Agents, no API call", ResumeStartsFix)
	}
}

// #2829: once the one builder started for the conflicted head has left
// without a push, the fix says no builder will come and what to do; while
// paused, the pause's fix stays.
func TestFindMergeConflictFixerLeft(t *testing.T) {
	p := PR{Number: 14, HeadPushed: at(5 * time.Hour), Conflict: at(2 * time.Hour), Base: "main", ConflictFixerLeft: at(90 * time.Minute)}
	f := Facts{Now: now, Events: recent, LastAsked: at(tick), MainTests: TestsPassing, PRs: []PR{p}, Starting: true}
	items := Find(f)
	if len(items) != 1 || items[0].Kind != MergeConflict {
		t.Fatalf("items = %+v, want one merge_conflict", items)
	}
	want := "The builder Mergepace started 1 h 30 min ago to fix it left without a push, and Mergepace starts one for each commit. No agent will be started for this commit: merge main into the branch, or close the pull request so its task is handed out again."
	if items[0].Fix != want {
		t.Errorf("fix = %q, want %q", items[0].Fix, want)
	}
	f.Paused = PauseAll
	if items := Find(f); len(items) == 0 || strings.Contains(items[0].Fix, "No builder will come") {
		t.Errorf("paused: %+v, want the pause's fix", items)
	}
}

// The fix_main_refused code stuck reads is the dispatcher's (#3061).
func TestHeldFixMainRefusedIsTheDispatchers(t *testing.T) {
	t.Parallel()
	if heldFixMainRefused != string(dispatch.HeldFixMainRefused) {
		t.Fatalf("stuck reads %q, the dispatcher holds with %q", heldFixMainRefused, dispatch.HeldFixMainRefused)
	}
}

func TestHeldNoChangesIsTheDispatchers(t *testing.T) {
	t.Parallel()
	if heldNoChanges != string(dispatch.HeldNoChanges) {
		t.Fatalf("stuck reads %q, the dispatcher holds with %q", heldNoChanges, dispatch.HeldNoChanges)
	}
}

// #3822: an approved pull request held because main moved says the hold and
// its fix, never "could be merged" or the permissions text.
func TestHeldByMovedBaseWords(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	f := Facts{Now: now, Repo: "a/b", PRs: []PR{{Number: 14, MergeAllowed: true, AllowedSince: now.Add(-5 * time.Hour), HeadPushed: now.Add(-6 * time.Hour),
		HoldWhy: "Main moved since this pull request's tests ran.", HoldFix: "Update this branch with main.", HoldSince: now.Add(-50 * time.Minute)}}}
	var got []Item
	for _, it := range Find(f) {
		if it.Ref == "PR #14" {
			got = append(got, it)
		}
	}
	if len(got) != 1 || got[0].Kind != ApprovedNotMerged || got[0].Fix != "Update this branch with main." ||
		got[0].Why != "PR #14 is held back and has been for 50 min. Main moved since this pull request's tests ran." || !got[0].Since.Equal(now.Add(-50*time.Minute)) {
		t.Fatalf("items: %+v", got)
	}
}

// A pull request Mergepace's own merge holds (a question, unreadable
// settings) says what it waits for after "could be merged" (#3437).
func TestMergeHeldWords(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	why := "Waits for the question on #7: answer it and remove the needs-answer label, or merge it yourself."
	f := Facts{Now: now, Repo: "a/b", PRs: []PR{{Number: 14, MergeAllowed: true, AllowedSince: now.Add(-50 * time.Minute), HeadPushed: now.Add(-6 * time.Hour), MergeHeld: why}}}
	var got []Item
	for _, it := range Find(f) {
		if it.Ref == "PR #14" {
			got = append(got, it)
		}
	}
	if len(got) != 1 || got[0].Kind != ApprovedNotMerged || got[0].Why != "PR #14 could be merged 50 min ago and still isn't. "+why {
		t.Fatalf("items: %+v", got)
	}
}

// #4245: files held by an agent's claim never say to merge or review it;
// files held by a pull request keep saying so.
func TestHeldFixFilesHeldClaimWording(t *testing.T) {
	claim := HeldFix(HeldReason{Why: dispatch.FilesHeldWhy("builder-2 on #796", 4196), Since: now, Code: string(dispatch.HeldFilesHeld), PR: "#4196"}, now)
	if !strings.Contains(claim, "gives its claim back or opens its pull request") || strings.Contains(claim, "merge") || strings.Contains(claim, "Review") {
		t.Errorf("claim fix %q", claim)
	}
	pr := HeldFix(HeldReason{Why: dispatch.FilesHeldWhy("PR #4199", 4196), Since: now, Code: string(dispatch.HeldFilesHeld), PR: "#4196"}, now)
	if !strings.Contains(pr, "PR #4199 is merged or closed. Review or merge it to free its files sooner.") {
		t.Errorf("pull request fix %q", pr)
	}
}

// #4763: a pull request whose task is set aside for review rounds says so
// and never "Start a builder", from the saved rounds, so it stays right
// while main is red (the last run's holds then only list main_broken).
func TestFindChangesNotFixedSetAside(t *testing.T) {
	t.Parallel()
	p := PR{Number: 4406, HeadPushed: at(3 * time.Hour), TestsSince: at(3 * time.Hour), ChangesAsked: at(ChangesNotFixedAfter + time.Minute), Tests: TestsPassing}
	for _, c := range []struct {
		name string
		f    Facts
	}{
		{"saved rounds", Facts{SetAside: []int{4406}}},
		{"saved rounds, main red", Facts{SetAside: []int{4406}, Held: []HeldReason{{Why: "Main is red.", Since: at(time.Hour), Code: string(dispatch.HoldMainBroken)}}}},
		{"last run's hold", Facts{Held: []HeldReason{{Why: "x", Since: at(time.Hour), Code: string(dispatch.HeldReviewRounds), PR: "#4406", Task: "#4150"}}}},
	} {
		c.f.Now, c.f.Repo, c.f.PRs = now, "acme/app", []PR{p}
		var found bool
		for _, i := range Find(c.f) {
			if i.Kind != ChangesNotFixed {
				continue
			}
			found = true
			if strings.Contains(i.Fix, "Start a builder") || !strings.Contains(i.Why, "set aside") || !strings.Contains(i.Fix, "hand it out again") {
				t.Errorf("%s: item %+v, want the set-aside words and no Start a builder", c.name, i)
			}
		}
		if !found {
			t.Errorf("%s: no changes_not_fixed item", c.name)
		}
	}
	// Another pull request being set aside changes nothing here.
	f := Facts{Now: now, Repo: "acme/app", PRs: []PR{p}, SetAside: []int{9}}
	for _, i := range Find(f) {
		if i.Kind == ChangesNotFixed && strings.Contains(i.Why, "set aside") {
			t.Errorf("unrelated set-aside: %+v", i)
		}
	}
}

// The lines that name the code host take its name from Facts.Host, and say
// "the code host" when none is known: never a vendor's name.
func TestFixesNameTheHost(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ host, merge, app, stopped string }{
		{"Forge", "Merge it on Forge.", "the Forge App", "if Forge is waiting"},
		{"Forge", "Merge it on Forge.", "the Forge App", "if Forge is waiting"},
		{"", "Merge it on the code host.", "the code host's app", "if the code host is waiting"},
	} {
		if got := OthersMergeFix(c.host); got != c.merge {
			t.Errorf("%q: merge fix %q", c.host, got)
		}
		if got := fixFor(ApprovedNotMerged, c.host); !strings.Contains(got, c.app+" has Contents") {
			t.Errorf("%q: approved fix %q", c.host, got)
		}
		if got := fixFor(CIStopped, c.host); !strings.Contains(got, c.stopped) {
			t.Errorf("%q: stopped fix %q", c.host, got)
		}
	}
	if got := NoRunnerFix(""); got != "Fix the runner or billing, then re-run the run." {
		t.Errorf("no hint: %q", got)
	}
	if got := NoRunnerFix(ghBilling); got != "Fix the runner or billing, then re-run the run: "+ghBilling+"; on your own runner check that it is online." {
		t.Errorf("hint: %q", got)
	}
}

// #5607: the checks_missing fix says Mergepace starts a builder for it and
// what to do if none comes, and names the pause when starts are held.
func TestChecksMissingFix(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		paused   string
		starting bool
		want     string
	}{
		{"starting", PauseNone, true, "Mergepace starts one builder for each commit"},
		{"no agents started", PauseNone, false, "Mergepace starts no agents for this repository"},
		{"paused", PauseAll, true, "No builder is started while"},
	}
	for _, c := range cases {
		if got := checksFix(c.paused, c.starting); !strings.Contains(got, c.want) || !strings.Contains(got, "a new commit") {
			t.Errorf("%s: %q, want it to say %q and what to push", c.name, got, c.want)
		}
	}
}

// #6137: a pull request whose requested changes are in files agents never
// edit says a person pushes them, never "Start a builder".
func TestChangesNotFixedPersonPushes(t *testing.T) {
	t.Parallel()
	if heldPersonPushes != string(dispatch.HeldPersonPushes) {
		t.Fatal("stuck's person_pushes code differs from the dispatcher's")
	}
	asked := now.Add(-7 * time.Hour)
	f := Facts{
		Now:  now,
		PRs:  []PR{{Number: 9, ChangesAsked: asked, HeadPushed: asked.Add(-time.Hour)}},
		Held: []HeldReason{{Code: string(dispatch.HeldPersonPushes), PR: "#9", Since: asked, Why: dispatch.PersonPushesWhy(9, []string{"ci/pipeline.yml"})}},
	}
	var got *Item
	for _, it := range Find(f) {
		if it.Kind == ChangesNotFixed {
			got = &it
		}
	}
	if got == nil {
		t.Fatal("no changes_not_fixed item")
	}
	if strings.Contains(got.Fix, "Start a builder") || !strings.Contains(got.Fix, "Push the requested changes to #9 yourself") || !strings.Contains(got.Why, "ci/pipeline.yml") {
		t.Errorf("item: %+v", *got)
	}
}

// #6657: while the open-pull-request limit holds new work, no_agent and
// no_merges name the limit and point at the open pull requests, never at
// the builders; with no limit hold, no_agent keeps its own fix.
func TestFindNoAgentWhileMergeLimitHolds(t *testing.T) {
	t.Parallel()
	why := "Landing is the limit: 2 pull requests open, about 2 can merge in 2 hours. New work waits until fewer are open."
	facts := func(held ...HeldReason) Facts {
		return Facts{Now: now, Host: "Forge", Repo: "acme/app", Starting: true, Held: held,
			Tasks: []Task{{Ref: "#1", Ready: true}}, LastAsked: at(NoAgentAfter + tick), WatchedSince: at(30 * time.Hour),
			Events: []events.Event{{At: at(NoMergesAfter + tick), Repo: "o/r", Kind: events.PRMerged, PR: 1}}}
	}
	for _, it := range Find(facts(HeldReason{Why: why, Since: at(3 * time.Hour), Code: heldMergeLimit})) {
		if it.Kind != NoAgent && it.Kind != NoMerges {
			continue
		}
		if !strings.Contains(it.Why, why) || !strings.Contains(it.Fix, "Merge the open pull requests") || strings.Contains(it.Fix, "builders are scheduled") {
			t.Errorf("%s: why %q, fix %q: want the limit and the open pull requests", it.Kind, it.Why, it.Fix)
		}
	}
	got := Find(facts())
	found := false
	for _, it := range got {
		if it.Kind == NoAgent {
			found = true
			if it.Fix != fixes[NoAgent] && !strings.Contains(it.Fix, "builders are scheduled") {
				t.Errorf("no_agent without the limit: fix %q", it.Fix)
			}
		}
	}
	if !found {
		t.Errorf("no no_agent item without the limit: %+v", got)
	}
}

// #90, #91: an organization past its cap's grace is told that merges go
// on, when the full pace comes back, and how to get it sooner; with no end
// known (the count couldn't be read), that it comes back by itself.
func TestFindHeldOrgMergeCapFix(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	checkHeldFixByUntil(t, now, map[time.Time]string{
		time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC): "Nothing to do: merges, reviews and fixes go on, and new work starts at the Low pace until the new month at 1 Jan 00:00 UTC. To go faster sooner, change the workspace's plan.",
		{}: "Nothing to do: merges, reviews and fixes go on, and new work starts again by itself once Mergepace can count this month's merges. If this stays, ask whoever runs this server.",
	}, dispatch.HoldOrgMergeCap)
}

// checkHeldFixByUntil checks the fix Find gives a hold with code for each
// end time (Until) in fixes.
func checkHeldFixByUntil(t *testing.T, now time.Time, fixes map[time.Time]string, code dispatch.HoldCode) {
	t.Helper()
	for until, fix := range fixes {
		got := Find(Facts{Now: now, Repo: "acme/app", Held: []HeldReason{{Why: "held", Since: now.Add(-time.Hour), Code: string(code), Until: until}}})
		if len(got) != 1 || got[0].Fix != fix {
			t.Errorf("until %v: %+v, want the fix %q", until, got, fix)
		}
	}
}

// #228: a pull request the app opened with no hand-off on record says a
// person pushes the fix or hands the task out again, never a builder.
func TestHeldFixNotOwned(t *testing.T) {
	t.Parallel()
	if heldNotOwned != string(dispatch.HeldNotOwned) {
		t.Fatal("stuck's not_owned code differs from the dispatcher's")
	}
	h := HeldReason{Why: dispatch.NotOwnedWhy(9), Since: now.Add(-time.Hour), Code: string(dispatch.HeldNotOwned), PR: "#9"}
	want := "Push the fix to #9 yourself, or close it (and hand its task out again, if it was a hand-off): no builder is started for it."
	bot := HeldReason{Why: dispatch.NotOwnedBotWhy(9), Since: h.Since, Code: h.Code, PR: h.PR}
	for _, paused := range []string{PauseNone, PauseStarts} {
		for _, r := range []HeldReason{h, bot} {
			if fix := heldFixPaused(r, now, paused); fix != want {
				t.Errorf("paused %q: fix %q, want %q", paused, fix, want)
			}
		}
	}
}

// #1986: a pull request whose task is for a person says a person fixes it,
// never "Start a builder".
func TestChangesNotFixedForPerson(t *testing.T) {
	t.Parallel()
	if heldForPerson != string(dispatch.HeldForPerson) {
		t.Fatal("stuck's for_person code differs from the dispatcher's")
	}
	asked := now.Add(-7 * time.Hour)
	f := Facts{
		Now:  now,
		PRs:  []PR{{Number: 9, ChangesAsked: asked, HeadPushed: asked.Add(-time.Hour)}},
		Held: []HeldReason{{Code: string(dispatch.HeldForPerson), PR: "#9", Since: asked, Why: dispatch.ForPersonWhy(9, "Changes asked")}},
	}
	for _, it := range Find(f) {
		if it.Kind == ChangesNotFixed {
			if strings.Contains(it.Fix, "Start a builder") || !strings.Contains(it.Fix, "Fix #9 yourself") {
				t.Fatalf("fix %q", it.Fix)
			}
			return
		}
	}
	t.Fatal("no changes_not_fixed item")
}
