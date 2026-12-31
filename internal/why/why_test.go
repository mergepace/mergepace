package why

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
)

var t0 = time.Date(2026, 11, 27, 14, 0, 0, 0, time.UTC)

func ev(min int, kind string, pr int, task, agent, detail string) events.Event {
	return events.Event{At: t0.Add(time.Duration(min) * time.Minute), Kind: kind, PR: pr, Task: task, Agent: agent, Detail: detail}
}

func TestKinds(t *testing.T) {
	t.Parallel()
	merge := events.MergeDetail(events.Merge{Head: "abc1234", By: events.MergedByMergepace(), Approvals: []string{"rev-a"}, ApprovalsKnown: true, Rule: "Two approvals"})
	cases := []struct {
		e     events.Event
		title string
		has   string
	}{
		{ev(0, events.ClaimGranted, 0, "#1", "b_1", ""), "Started by b-1", "files were free"},
		{ev(0, events.ClaimPathsAdded, 0, "#1", "b", "secret why"), "More files added", "none of them were in use"},
		{ev(0, events.ClaimReleased, 0, "#1", "b", ""), "Given back", "gave it back"},
		{ev(0, events.ClaimReleased, 0, "#1", "b", "start_silent"), "Given back", "did not answer"},
		{ev(0, events.ClaimExpired, 0, "#1", "b", ""), "Time ran out", "renewed"},
		{ev(0, events.ClaimDone, 0, "#1", "b", ""), "Done", "merged"},
		{ev(0, events.TaskHeld, 0, "#1", "", "files #12"), "Held back", "files are in use by #12"},
		{ev(0, events.TaskHeld, 0, "#1", "", "after #12"), "Held back", "waits for #12"},
		{ev(0, events.StartHeld, 0, "#1", "builder", "hourly_limit"), "No agent started", "most agent starts"},
		{ev(0, events.TaskAccepted, 0, "#1", "octo", ""), "Accepted by octo", "octo accepted its text after it was edited, so Mergepace hands it out again."},
		{ev(0, events.PROpened, 5, "", "", ""), "Pull request opened", "opened"},
		{ev(0, events.PRReopened, 5, "", "", ""), "Pull request reopened", "again"},
		{ev(0, events.PRClosed, 5, "", "", ""), "Closed without merging", "nothing was merged"},
		{ev(0, events.PRPushed, 5, "", "", "abc"), "New commit", "older commit"},
		{ev(0, events.Review, 5, "", "r", "approved abc"), "Review: approved", "approved"},
		{ev(0, events.Review, 5, "", "r", "changes_asked abc"), "Review: changes asked", "changes"},
		{ev(0, events.Approved, 5, "", "rev", "abc"), "Approval counted", "rev approved"},
		{ev(0, events.ApproveRefused, 5, "", "rev", ""), "Approval did not count", "also takes tasks"},
		{ev(0, events.ApproveRefused, 5, "", "rev", "base abc 1 main"), "Approval did not count", "it merges into changed"},
		{ev(0, events.ReviewHandedOut, 5, "", "rev", "abc s-1"), "Handed to a reviewer", "one reviewer"},
		{ev(0, events.ReviewHandoutEnded, 5, "", "rev", "- - run_ended"), "Review hand-out ended", "another can be chosen"},
		{ev(0, events.MergeCheck, 5, "", "", "success"), "Allowed to merge", "met"},
		{ev(0, events.MergeCheck, 5, "", "", "failure"), "Blocked", "not met"},
		{ev(0, events.MergeCheck, 5, "", "", "in_progress"), "Waiting", "Tests are running"},
		{ev(0, events.CanMerge, 5, "", "", "yes bob"), "Allowed to merge", "asked"},
		{ev(0, events.CanMerge, 5, "", "", "not_yet"), "Blocked", "asked"},
		{ev(0, events.CIPassed, 5, "", "", ""), "Tests passed", "passed"},
		{ev(0, events.CIFailed, 5, "", "", ""), "Tests failed", "failed"},
		{ev(0, events.TestsCancelled, 5, "", "", "x 3"), "Tests stopped", "run again"},
		{ev(0, events.MergeFailed, 5, "", "", "abc 405 no"), "Merge refused", "git host"},
		{ev(0, events.BranchUpdated, 5, "", "", "abc"), "Branch brought up to date", "base branch"},
		{ev(0, events.PRRerunAfterMain, 5, "", "", "abc"), "Tests run again", "main was broken"},
		{ev(0, events.MergeRecorded, 5, "", "", merge), "Merged", `Mergepace merged it under the rule "Two approvals", with approvals from rev-a.`},
		{ev(0, events.PRMerged, 5, "", "", ""), "Merged", "merged"},
	}
	for _, c := range cases {
		t.Run(c.e.Kind+"/"+c.e.Detail, func(t *testing.T) {
			t.Parallel()
			var got []Line
			if c.e.PR > 0 {
				got = ForPR([]events.Event{c.e}, c.e.PR)
			} else {
				got = ForTask([]events.Event{c.e}, c.e.Task)
			}
			if len(got) != 1 {
				t.Fatalf("got %d lines, want 1", len(got))
			}
			if got[0].Title != c.title || !strings.Contains(got[0].Reason, c.has) {
				t.Errorf("got %q / %q, want %q containing %q", got[0].Title, got[0].Reason, c.title, c.has)
			}
			if strings.Contains(got[0].Title+got[0].Reason, "_") {
				t.Errorf("line has an underscore: %+v", got[0])
			}
			if strings.Contains(got[0].Reason, "secret why") {
				t.Errorf("free text leaked: %+v", got[0])
			}
		})
	}
}

func TestOnlyThisItemOldestFirstUnknownLeftOut(t *testing.T) {
	t.Parallel()
	in := []events.Event{
		ev(5, events.PRMerged, 7, "", "", ""),
		ev(1, events.PROpened, 7, "", "", ""),
		ev(2, events.PROpened, 8, "", "", ""),
		ev(3, events.TaskSeen, 7, "", "", ""),
		ev(4, "something_new", 7, "", "", ""),
	}
	got := ForPR(in, 7)
	if len(got) != 2 || got[0].Title != "Pull request opened" || got[1].Title != "Merged" {
		t.Fatalf("got %+v", got)
	}
	if ForPR(in, 0) != nil || ForTask(in, "") != nil {
		t.Error("empty target must give no lines")
	}
}

func TestRevertLinesBothWays(t *testing.T) {
	t.Parallel()
	in := []events.Event{ev(1, events.PRReverts, 9, "", "", "7")}
	if got := ForPR(in, 9); len(got) != 1 || got[0].Title != "Undoes #7" {
		t.Errorf("revert side: %+v", got)
	}
	if got := ForPR(in, 7); len(got) != 1 || got[0].Title != "Undone" || !strings.Contains(got[0].Reason, "#9") {
		t.Errorf("reverted side: %+v", got)
	}
}

func TestRepeatsCollapse(t *testing.T) {
	t.Parallel()
	in := []events.Event{
		ev(2, events.MergeCheck, 3, "", "", "in_progress"),
		ev(20, events.MergeCheck, 3, "", "", "in_progress"),
		ev(10, events.MergeCheck, 3, "", "", "in_progress"),
		ev(30, events.MergeCheck, 3, "", "", "success"),
		ev(40, events.MergeCheck, 3, "", "", "in_progress"),
	}
	got := ForPR(in, 3)
	if len(got) != 3 {
		t.Fatalf("got %d lines: %+v", len(got), got)
	}
	if !got[0].At.Equal(t0.Add(2*time.Minute)) || !got[0].Until.Equal(t0.Add(20*time.Minute)) {
		t.Errorf("collapsed times: %+v", got[0])
	}
	if !got[1].Until.IsZero() || got[2].Title != "Waiting" {
		t.Errorf("rest: %+v", got[1:])
	}
}

func TestCap(t *testing.T) {
	t.Parallel()
	var in []events.Event
	for i := 0; i < 600; i++ {
		// alternate so nothing collapses
		kind := events.CIPassed
		if i%2 == 1 {
			kind = events.CIFailed
		}
		in = append(in, ev(i, kind, 4, "", "", ""))
	}
	got := ForPR(in, 4)
	if len(got) != MaxLines {
		t.Fatalf("got %d lines, want %d", len(got), MaxLines)
	}
	if got[0].Title != "Older steps left out" || got[0].Reason != fmt.Sprintf("%d older steps are not shown.", 600-(MaxLines-1)) {
		t.Errorf("first line: %+v", got[0])
	}
	if !got[len(got)-1].At.Equal(t0.Add(599 * time.Minute)) {
		t.Errorf("newest not kept: %+v", got[len(got)-1])
	}
	if got[1].At.Before(got[0].At) {
		t.Error("kept lines not in order")
	}
	if n := len(ForPR(in[:MaxLines], 4)); n != MaxLines {
		t.Errorf("exactly the cap must not be cut, got %d", n)
	}
}

// #192: the task page shows a task and its pull request as one story:
// either's events, once each, oldest first.
func TestForTaskAndPR(t *testing.T) {
	t.Parallel()
	opened := ev(2, events.PROpened, 7, "#41", "b", "")
	in := []events.Event{
		ev(1, events.ClaimGranted, 0, "#41", "b", ""),
		opened, opened, // read once with the task and once with the pull request
		ev(3, events.CIPassed, 7, "", "", ""),
		ev(4, events.ClaimGranted, 0, "#42", "c", ""),
		ev(5, events.PRMerged, 8, "", "", ""),
	}
	got := ForTaskAndPR(in, "#41", 7)
	var titles []string
	for _, l := range got {
		titles = append(titles, l.Title)
	}
	if want := "Started by b|Pull request opened|Tests passed"; strings.Join(titles, "|") != want {
		t.Fatalf("got %q, want %q", strings.Join(titles, "|"), want)
	}
	if got := ForTaskAndPR(in, "#41", 0); len(got) != 2 {
		t.Errorf("task alone: %+v", got)
	}
	if got := ForTaskAndPR(in, "", 8); len(got) != 1 || got[0].Title != "Merged" {
		t.Errorf("pull request alone: %+v", got)
	}
	if ForTaskAndPR(in, "", 0) != nil {
		t.Error("nothing asked must give no lines")
	}
}

// #192: a step that held the work back or went wrong is marked, so the
// timeline shows it as waiting; the rest are steps done.
func TestWaitsMarksHoldsAndFailures(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		e     events.Event
		waits bool
	}{
		{ev(0, events.CIFailed, 7, "", "", ""), true},
		{ev(0, events.MergeCheck, 7, "", "", "failure"), true},
		{ev(0, events.Review, 7, "", "", "changes"), true},
		{ev(0, events.ClaimExpired, 0, "#1", "b", ""), true},
		{ev(0, events.TaskHeld, 0, "#1", "", "files #9"), true},
		{ev(0, events.CIPassed, 7, "", "", ""), false},
		{ev(0, events.PROpened, 7, "", "", ""), false},
		{ev(0, events.ClaimGranted, 0, "#1", "b", ""), false},
	} {
		got := ForTaskAndPR([]events.Event{c.e}, c.e.Task, c.e.PR)
		if len(got) != 1 || got[0].Waits != c.waits {
			t.Errorf("%s %s: %+v, want Waits %v", c.e.Kind, c.e.Detail, got, c.waits)
		}
	}
}

func TestHoldsFromTwoHoldersReadOnce(t *testing.T) {
	t.Parallel()
	evs := []events.Event{
		ev(0, events.TaskHeld, 0, "#1", "", "files #12"),
		ev(1, events.TaskHeld, 0, "#1", "", "files #13"),
		ev(2, events.TaskHeld, 0, "#1", "", "files #12"),
		ev(3, events.TaskHeld, 0, "#1", "", "files #13"),
	}
	got := ForTask(evs, "#1")
	if len(got) != 2 {
		t.Fatalf("got %d lines, want 2 (one per holder): %+v", len(got), got)
	}
	if !got[0].Until.Equal(t0.Add(2*time.Minute)) || !got[1].Until.Equal(t0.Add(3*time.Minute)) {
		t.Errorf("holds not collapsed to their last time: %v, %v", got[0].Until, got[1].Until)
	}
}

func TestAgentNameWithoutStartID(t *testing.T) {
	t.Parallel()
	got := ForTask([]events.Event{ev(0, events.ClaimGranted, 0, "#1", "builder-a-s-4cd9c771b2", "")}, "#1")
	if len(got) != 1 || got[0].Title != "Started by builder-a" {
		t.Fatalf("got %+v, want one line \"Started by builder-a\"", got)
	}
}

func TestHandedInAfterPullRequest(t *testing.T) {
	t.Parallel()
	title := func(evs []events.Event) []string {
		var o []string
		for _, l := range ForTaskAndPR(evs, "#1", 5) {
			o = append(o, l.Title)
		}
		return o
	}
	// Given back while the pull request is open.
	got := title([]events.Event{ev(0, events.PROpened, 5, "", "", ""), ev(1, events.ClaimReleased, 0, "#1", "b", "")})
	if strings.Join(got, ",") != "Pull request opened,Handed in" {
		t.Fatalf("open: %v", got)
	}
	// Given back within an hour before it opens.
	got = title([]events.Event{ev(0, events.ClaimReleased, 0, "#1", "b", ""), ev(30, events.PROpened, 5, "", "", "")})
	if got[0] != "Handed in" {
		t.Fatalf("before: %v", got)
	}
	// Without a pull request, after an hour, taken over or unanswered: as before.
	for _, evs := range [][]events.Event{
		{ev(0, events.ClaimReleased, 0, "#1", "b", ""), ev(90, events.PROpened, 5, "", "", "")},
		{ev(0, events.PROpened, 5, "", "", ""), ev(1, events.ClaimReleased, 0, "#1", "b", "takeover x")},
		{ev(0, events.PROpened, 5, "", "", ""), ev(1, events.ClaimReleased, 0, "#1", "b", "start_silent")},
		{ev(0, events.ClaimReleased, 0, "#1", "b", "run_ended"), ev(30, events.PROpened, 5, "", "", "")},
		{ev(0, events.PROpened, 5, "", "", ""), ev(1, events.PRClosed, 5, "", "", ""), ev(2, events.ClaimReleased, 0, "#1", "b", "")},
	} {
		for _, l := range ForTaskAndPR(evs, "#1", 5) {
			if l.Title == "Handed in" {
				t.Fatalf("wrongly handed in: %v", evs)
			}
		}
	}
	if g := title([]events.Event{ev(0, events.ClaimReleased, 0, "#1", "b", "")}); g[0] != "Given back" {
		t.Fatalf("plain: %v", g)
	}
	// A run that ended with no pull request open says so; with one open, handed in.
	if g := title([]events.Event{ev(0, events.ClaimReleased, 0, "#1", "b", "run_ended")}); g[0] != "Run ended" {
		t.Fatalf("run ended: %v", g)
	}
	if g := title([]events.Event{ev(0, events.ClaimReleased, 0, "#1", "b", "why: its run ended"), ev(30, events.PROpened, 5, "", "", "")}); g[0] != "Run ended" {
		t.Fatalf("run ended as a give-back: %v", g)
	}
	if g := title([]events.Event{ev(0, events.PROpened, 5, "", "", ""), ev(1, events.ClaimReleased, 0, "#1", "b", "run_ended")}); g[1] != "Handed in" {
		t.Fatalf("run ended, pull request open: %v", g)
	}
}

func TestOneMergeOneLine(t *testing.T) {
	t.Parallel()
	merge := events.MergeDetail(events.Merge{Head: "abc1234", By: events.MergedByMergepace(), Rule: "Two approvals"})
	lines := ForTaskAndPR([]events.Event{
		ev(0, events.MergeRecorded, 5, "", "", merge),
		ev(0, events.PRMerged, 5, "", "", ""),
		ev(1, events.ClaimDone, 0, "#1", "b", ""),
	}, "#1", 5)
	if len(lines) != 1 || lines[0].Title != "Merged" || !strings.Contains(lines[0].Reason, "Two approvals") {
		t.Fatalf("lines: %+v", lines)
	}
	// Without a merge record, the plain event stays.
	lines = ForTaskAndPR([]events.Event{ev(0, events.PRMerged, 5, "", "", ""), ev(1, events.ClaimDone, 0, "#1", "b", "")}, "#1", 5)
	if len(lines) != 1 || lines[0].Title != "Merged" {
		t.Fatalf("plain: %+v", lines)
	}
}

func TestSameAnswerSameCommitOneLine(t *testing.T) {
	t.Parallel()
	lines := ForPR([]events.Event{
		ev(0, events.MergeCheck, 5, "", "", "failure"),
		ev(1, events.MergeCheck, 5, "", "", "success"),
		ev(2, events.CanMerge, 5, "", "", "yes bob"),
		ev(3, events.PRPushed, 5, "", "", "def"),
		ev(4, events.CanMerge, 5, "", "", "yes bob"),
	}, 5)
	var titles []string
	for _, l := range lines {
		titles = append(titles, l.Title)
	}
	if strings.Join(titles, ",") != "Blocked,Allowed to merge,New commit,Allowed to merge" {
		t.Fatalf("titles: %v", titles)
	}
	if !lines[1].Until.Equal(t0.Add(2*time.Minute)) || !lines[1].At.Equal(t0.Add(time.Minute)) {
		t.Fatalf("times: %+v", lines[1])
	}
}

// A failure whose names were saved names them, as text only: the first in
// the title with how many more, the rest in the reason, tests before jobs.
// An older failure, with nothing saved, reads as before (#26).
func TestFailedNames(t *testing.T) {
	t.Parallel()
	at := func(min int) time.Time { return t0.Add(time.Duration(min) * time.Minute) }
	var evs []events.Event
	for min := 0; min <= 240; min += 60 {
		evs = append(evs, ev(min, events.CIFailed, 7, "", "", "CI"))
	}
	failed := []events.FailedRun{
		{PR: 7, Run: "CI", At: at(60), Names: []string{"TestX_a", "TestY", "TestZ"}, Count: 3},
		{PR: 7, Run: "CI", At: at(120), Names: []string{"<b>lint</b>"}, Count: 1, Jobs: true},
		{PR: 7, Run: "CI", At: at(180), Names: []string{"TestX"}, Count: 1},
		{PR: 7, Run: "CI", At: at(240), Names: []string{"unit", "web", "vet"}, Count: 5, Jobs: true},
	}
	got := ForTaskAndPR(evs, "", 7, failed...)
	want := []struct{ title, reason string }{
		{"Tests failed", "CI finished and a test failed."},
		{"Tests failed: TestX_a and 2 more", "CI finished and 3 tests failed: TestX_a, TestY and TestZ."},
		{"Tests failed: <b>lint</b>", "CI finished and the job <b>lint</b> failed."},
		{"Tests failed: TestX", "CI finished and the test TestX failed."},
		{"Tests failed: unit and 4 more", "CI finished and 5 jobs failed: unit, web, vet and others."},
	}
	if len(got) != len(want) {
		t.Fatalf("lines: %+v", got)
	}
	for i, w := range want {
		if got[i].Title != w.title || got[i].Reason != w.reason || !got[i].Waits {
			t.Errorf("line %d = %q / %q, want %q / %q", i, got[i].Title, got[i].Reason, w.title, w.reason)
		}
	}
	if old := ForTaskAndPR(evs[:1], "", 7); len(old) != 1 || old[0].Title != "Tests failed" {
		t.Errorf("without saved names: %+v", old)
	}
}

func TestFixerLines(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	evs := []events.Event{
		{At: t0, Kind: events.FixerStarted, Task: "#7", PR: 3, Detail: events.FixerDetail("s-1", "ci_failing")},
		{At: t0.Add(time.Minute), Kind: events.FixerEnded, Task: "#7", PR: 3, Detail: events.FixerDetail("s-1", "ci_failing")},
	}
	got := ForTask(evs, "#7")
	if len(got) != 2 || got[0].Title != "Fixer started" || got[0].Reason != "Mergepace started an agent to fix the failing tests." || got[1].Title != "Fixer stopped without a change" || !got[1].Waits {
		t.Fatalf("lines: %+v", got)
	}
}
