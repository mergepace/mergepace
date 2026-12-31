package stats

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

const (
	mins = time.Minute
	hrs  = time.Hour
)

func ids(ss []Suggestion) []string {
	var out []string
	for _, s := range ss {
		out = append(out, s.ID)
	}
	return out
}

// only returns the suggestion with id, failing the test unless exactly
// the expected one was shown.
func only(t *testing.T, in SuggestInput, id string) Suggestion {
	t.Helper()
	got := Suggest(in)
	if len(got) != 1 || got[0].ID != id {
		t.Fatalf("Suggest = %v, want just %s", ids(got), id)
	}
	return got[0]
}

func none(t *testing.T, in SuggestInput) {
	t.Helper()
	if got := Suggest(in); len(got) != 0 {
		t.Fatalf("Suggest = %v, want nothing", ids(got))
	}
}

func TestDuration(t *testing.T) {
	for d, want := range map[time.Duration]string{
		0:                         "0 min",
		-5 * mins:                 "0 min",
		40 * mins:                 "40 min",
		119 * mins:                "1 h 59 min",
		119*mins + 29*time.Second: "1 h 59 min",
		119*mins + 30*time.Second: "1 h 59 min",
		2 * hrs:                   "2 h",
		108 * mins:                "1 h 48 min",
		3*hrs + 6*mins:            "3 h 6 min",
		150 * mins:                "2 h 30 min",
		25 * hrs:                  "25 h",
	} {
		if got := Duration(d); got != want {
			t.Errorf("Duration(%v) = %q, want %q", d, got, want)
		}
	}
}

// When it isn't known whether the check is required, the rule never says to
// require it.
func TestMainBreaksRequireUnknownSaysNothing(t *testing.T) {
	t.Parallel()
	two := []MainBreak{{Pull: 12, Failed: 48 * mins}, {Pull: 15, Failed: 90 * mins}}
	for _, s := range Suggest(SuggestInput{MainBreaks: two, MainTotals: totals(two), CheckRequireUnknown: true}) {
		if s.ID == SuggestMainBreaks {
			t.Fatalf("shown with the answer unknown: %q", s.Sentence)
		}
	}
}

func TestMainBreaks(t *testing.T) {
	two := []MainBreak{{Pull: 12, Failed: 48 * mins}, {Pull: 15, Failed: 90 * mins}}
	for name, c := range map[string]struct {
		in       SuggestInput
		sentence string
		anchor   string
		hostLink string
	}{
		"check not required, two merges": {SuggestInput{MainBreaks: two, MainTotals: totals(two)},
			"2 merges broke the tests on main (2 h 18 min failing in total): make Mergepace's check required, so nothing merges while its tests fail.",
			AnchorRequireCheck, ""},
		"check not required, one merge": {SuggestInput{MainBreaks: []MainBreak{{Pull: 212, Failed: 55 * mins}}, MainTotals: MainTotals{Merges: 1, RedAfterMerge: 55 * mins}},
			"1 merge broke the tests on main (55 min failing): make Mergepace's check required, so nothing merges while its tests fail.",
			AnchorRequireCheck, ""},
		"check required, two merges": {SuggestInput{MainBreaks: two, MainTotals: totals(two), CheckRequired: true},
			"2 merges broke the tests on main (2 h 18 min failing) though their own tests passed: have the code host test pull requests on the newest main before they merge.",
			"", HostBranchSettings},
		"check required, one merge": {SuggestInput{MainBreaks: []MainBreak{{Pull: 3, Failed: 30 * mins}}, MainTotals: MainTotals{Merges: 1, RedAfterMerge: 30 * mins}, CheckRequired: true},
			"1 merge broke the tests on main (30 min failing) though its own tests passed: have the code host test pull requests on the newest main before they merge.",
			"", HostBranchSettings},
		"shown where the check is off": {SuggestInput{MainBreaks: two, MainTotals: totals(two), CheckOff: true},
			"2 merges broke the tests on main (2 h 18 min failing in total): make Mergepace's check required, so nothing merges while its tests fail.",
			AnchorRequireCheck, ""},
	} {
		t.Run(name, func(t *testing.T) {
			s := only(t, c.in, SuggestMainBreaks)
			if s.Sentence != c.sentence {
				t.Errorf("sentence\n got %q\nwant %q", s.Sentence, c.sentence)
			}
			if s.Anchor != c.anchor || s.HostLink != c.hostLink {
				t.Errorf("link = %q/%q, want %q/%q", s.Anchor, s.HostLink, c.anchor, c.hostLink)
			}
			if !strings.Contains(s.Why, "30 min or more") {
				t.Errorf("why = %q, want its threshold", s.Why)
			}
		})
	}

	s := only(t, SuggestInput{MainBreaks: two, MainTotals: totals(two)}, SuggestMainBreaks)
	wantNums := []Number{{"Main failed after #12", "48 min"}, {"Main failed after #15", "1 h 30 min"}}
	if !reflect.DeepEqual(s.Numbers, wantNums) {
		t.Errorf("numbers = %v, want %v", s.Numbers, wantNums)
	}
	if s.TimeInvolved != 138*mins {
		t.Errorf("time involved = %v, want 2h18m", s.TimeInvolved)
	}

	// Not shown just under the threshold, or with no merge that broke main.
	none(t, SuggestInput{MainTotals: MainTotals{Merges: 2, RedAfterMerge: 29*mins + 59*time.Second}})
	none(t, SuggestInput{})
}

func TestPeopleWait(t *testing.T) {
	waits := func(line string, w Wait) SuggestInput {
		return SuggestInput{PeopleWaits: map[string]Wait{line: w}}
	}
	shown := Wait{Times: 3, Total: 9*hrs + 36*mins, Longest: 5 * hrs} // 3.2 h on average
	s := only(t, waits(LineDefault, shown), SuggestPeopleWait)
	if want := "Pull requests wait 3 h 12 min on average for a person to approve: let a reviewer agent approve them (question 2), and keep people for risky files."; s.Sentence != want {
		t.Errorf("sentence\n got %q\nwant %q", s.Sentence, want)
	}
	if want := []Number{{"Times waited", "3"}, {"Average wait", "3 h 12 min"}, {"Longest wait", "5 h"}}; !reflect.DeepEqual(s.Numbers, want) {
		t.Errorf("numbers = %v, want %v", s.Numbers, want)
	}
	if s.Anchor != AnchorWho || s.TimeInvolved != shown.Total {
		t.Errorf("anchor %q, time %v", s.Anchor, s.TimeInvolved)
	}

	// Exactly at the threshold: 3 times, 2 h on average.
	only(t, waits(LineDefault, Wait{Times: 3, Total: 6 * hrs}), SuggestPeopleWait)
	// Just under each threshold.
	none(t, waits(LineDefault, Wait{Times: 2, Total: 20 * hrs}))
	none(t, waits(LineDefault, Wait{Times: 3, Total: 6*hrs - time.Second}))
	// Never for lines that keep people on purpose (safety), however long.
	for _, line := range []string{LineRisky, LineAlert, LineTests, LineOther} {
		none(t, waits(line, Wait{Times: 30, Total: 300 * hrs, Longest: 20 * hrs}))
	}
	// Not where the check is off: the wait after opening isn't known.
	in := waits(LineDefault, shown)
	in.CheckOff = true
	none(t, in)
}

func TestTestsFail(t *testing.T) {
	s := only(t, SuggestInput{CommitsWithResults: 20, CommitsFailed: 8, FixTests: 3*hrs + 6*mins}, SuggestTestsFail)
	if want := "Tests failed on 8 of 20 commits, then took 3 h 6 min to fix: tell builders to run the tests before they push."; s.Sentence != want {
		t.Errorf("sentence\n got %q\nwant %q", s.Sentence, want)
	}
	if want := []Number{{"Commits with test results", "20"}, {"Failed", "8"}, {"Time fixing", "3 h 6 min"}}; !reflect.DeepEqual(s.Numbers, want) {
		t.Errorf("numbers = %v, want %v", s.Numbers, want)
	}
	if s.Anchor != AnchorInstructions || s.Why != "Shown when at least 10 commits got test results and 30% or more failed." {
		t.Errorf("anchor %q, why %q", s.Anchor, s.Why)
	}

	only(t, SuggestInput{CommitsWithResults: 10, CommitsFailed: 3}, SuggestTestsFail) // exactly 30%
	none(t, SuggestInput{CommitsWithResults: 9, CommitsFailed: 9})                    // too few commits
	none(t, SuggestInput{CommitsWithResults: 20, CommitsFailed: 5})                   // 25%
	none(t, SuggestInput{CommitsWithResults: 100, CommitsFailed: 29})                 // 29%
	none(t, SuggestInput{CommitsWithResults: 20, CommitsFailed: 8, CheckOff: true})
}

func TestChangesAsked(t *testing.T) {
	s := only(t, SuggestInput{PullsReviewed: 10, PullsChangesAsked: 4, FixReview: 150 * mins, ChangesAskedRounds: 5}, SuggestChangesAsked)
	if want := "4 of 10 pull requests needed changes after review (2 h 30 min of fixing): add what the reviewer usually asks for to what agents are told with each task."; s.Sentence != want {
		t.Errorf("sentence\n got %q\nwant %q", s.Sentence, want)
	}
	want := []Number{{"Pull requests reviewed", "10"}, {"With changes asked", "4"}, {"Time fixing", "2 h 30 min"}, {"Times changes were asked", "5"}}
	if !reflect.DeepEqual(s.Numbers, want) {
		t.Errorf("numbers = %v, want %v", s.Numbers, want)
	}
	if s.Anchor != AnchorInstructions || s.Why != "Shown when at least 5 pull requests were reviewed and 40% or more had changes asked." {
		t.Errorf("anchor %q, why %q", s.Anchor, s.Why)
	}

	only(t, SuggestInput{PullsReviewed: 5, PullsChangesAsked: 2}, SuggestChangesAsked) // exactly 40%
	none(t, SuggestInput{PullsReviewed: 4, PullsChangesAsked: 4})                      // too few reviewed
	none(t, SuggestInput{PullsReviewed: 10, PullsChangesAsked: 3})                     // 30%
	none(t, SuggestInput{PullsReviewed: 100, PullsChangesAsked: 39})                   // 39%
	none(t, SuggestInput{PullsReviewed: 10, PullsChangesAsked: 4, CheckOff: true})
}

// testsWaitInput is shown by rule 5 with both variants' conditions met.
func testsWaitInput() SuggestInput {
	return SuggestInput{
		CommitsWithResults: 30, TestWaitUsual: 12 * mins, TestWaitSlowest: 41 * mins,
		TestRuns: 30, TestRunsStopped: 9, StoppedRan: 63 * mins,
		TestsWaited: 9 * hrs, AllWaited: 29 * hrs,
	}
}

func TestTestsWait(t *testing.T) {
	stopped := testsWaitInput()
	s := only(t, stopped, SuggestTestsWait)
	if want := "Tests take 12 min and 9 of 30 runs were stopped by a newer push: add Mergepace's light first step, " +
		"so replaced commits skip the slow tests. Keep your required tests reporting a result."; s.Sentence != want {
		t.Errorf("sentence\n got %q\nwant %q", s.Sentence, want)
	}
	want := []Number{{"Commits with test results", "30"}, {"Usual wait for tests", "12 min"}, {"Slowest wait for tests", "41 min"},
		{"Runs stopped by a newer push", "9 of 30"}, {"Time those runs ran", "1 h 3 min"}}
	if !reflect.DeepEqual(s.Numbers, want) {
		t.Errorf("numbers = %v, want %v", s.Numbers, want)
	}
	if s.DocLink != DocLightFirstStep || s.Anchor != "" || s.HostLink != "" || s.TimeInvolved != 9*hrs {
		t.Errorf("links %q/%q/%q, time %v", s.Anchor, s.HostLink, s.DocLink, s.TimeInvolved)
	}
	if !strings.Contains(s.Why, "10 min or more") || !strings.Contains(s.Why, "20%") || !strings.Contains(s.Why, "25%") {
		t.Errorf("why = %q, want its thresholds", s.Why)
	}

	share := testsWaitInput()
	share.TestRunsStopped = 5 // under 20%
	share.TestWaitUsual = 18 * mins
	s = only(t, share, SuggestTestsWait)
	if want := "Tests are 31% of all waiting, 18 min per commit: run the slow ones only when their files change, or add test machines."; s.Sentence != want {
		t.Errorf("sentence\n got %q\nwant %q", s.Sentence, want)
	}
	if s.HostLink != HostTestRuns || s.Anchor != "" || s.DocLink != "" {
		t.Errorf("links %q/%q/%q, want the code host's test runs", s.Anchor, s.HostLink, s.DocLink)
	}

	for name, c := range map[string]struct {
		change func(*SuggestInput)
		shown  bool
	}{
		"exactly 10 commits":               {func(in *SuggestInput) { in.CommitsWithResults = 10 }, true},
		"9 commits":                        {func(in *SuggestInput) { in.CommitsWithResults = 9 }, false},
		"usual wait exactly 10 min":        {func(in *SuggestInput) { in.TestWaitUsual = 10 * mins }, true},
		"usual wait just under":            {func(in *SuggestInput) { in.TestWaitUsual = 10*mins - time.Second }, false},
		"stopped exactly 20%, share small": {func(in *SuggestInput) { in.TestRunsStopped = 6; in.TestsWaited = hrs }, true},
		"stopped 19%, share small":         {func(in *SuggestInput) { in.TestRuns = 100; in.TestRunsStopped = 19; in.TestsWaited = hrs }, false},
		"share exactly 25%, few stopped":   {func(in *SuggestInput) { in.TestRunsStopped = 0; in.TestsWaited = 5 * hrs; in.AllWaited = 20 * hrs }, true},
		"share just under 25%": {func(in *SuggestInput) {
			in.TestRunsStopped = 0
			in.TestsWaited = 5*hrs - time.Second
			in.AllWaited = 20 * hrs
		}, false},
		"no runs and no waiting known": {func(in *SuggestInput) { in.TestRuns, in.TestRunsStopped, in.AllWaited = 0, 0, 0 }, false},
		"check off":                    {func(in *SuggestInput) { in.CheckOff = true }, false},
	} {
		in := testsWaitInput()
		c.change(&in)
		if got := len(Suggest(in)) == 1; got != c.shown {
			t.Errorf("%s: shown %v, want %v", name, got, c.shown)
		}
	}
}

func TestFileClash(t *testing.T) {
	for name, c := range map[string]struct {
		files    []FileUse
		sentence string
	}{
		"package manager file": {[]FileUse{{Path: "go.sum", MostAtOnce: 4, AverageAtOnce: 2.5}},
			"go.sum was changed by 4 pull requests at once: put dependency updates in one task."},
		"package manager file in a folder": {[]FileUse{{Path: "web/pnpm-lock.yaml", MostAtOnce: 5, TasksWaited: 3, Waited: hrs}},
			"web/pnpm-lock.yaml was changed by 5 pull requests at once: put dependency updates in one task."},
		"marked generated in the settings": {[]FileUse{{Path: "api/gen.go", MostAtOnce: 4, Generated: true}},
			"api/gen.go was changed by 4 pull requests at once: put dependency updates in one task."},
		"any other file": {[]FileUse{{Path: "api/openapi.yaml", MostAtOnce: 6, AverageAtOnce: 3.2, TasksWaited: 3, Waited: 150 * mins}},
			"api/openapi.yaml was changed by 6 pull requests at once and 3 tasks waited for it: split the file, or list it on tasks' \"Paths:\" line so Mergepace hands them out one at a time."},
		"other file, no task waited": {[]FileUse{{Path: "internal/web/server.go", MostAtOnce: 4}},
			"internal/web/server.go was changed by 4 pull requests at once: split the file, or list it on tasks' \"Paths:\" line so Mergepace hands them out one at a time."},
		"package manager file, only tasks waited": {[]FileUse{{Path: "go.sum", MostAtOnce: 1, TasksWaited: 3, Waited: hrs}},
			"3 tasks waited for go.sum: put dependency updates in one task."},
		"other file, tasks waited": {[]FileUse{{Path: "README.md", MostAtOnce: 1, TasksWaited: 3, Waited: hrs}},
			"README.md was changed by 1 pull request at once and 3 tasks waited for it: split the file, or list it on tasks' \"Paths:\" line so Mergepace hands them out one at a time."},
	} {
		t.Run(name, func(t *testing.T) {
			s := only(t, SuggestInput{Files: c.files}, SuggestFileClash)
			if s.Sentence != c.sentence {
				t.Errorf("sentence\n got %q\nwant %q", s.Sentence, c.sentence)
			}
			if s.Anchor != AnchorHot || s.HostLink != "" || s.DocLink != "" {
				t.Errorf("link %q/%q/%q, want #hot", s.Anchor, s.HostLink, s.DocLink)
			}
		})
	}

	// #1418 item 6: a generated entry in force (found in the repository's
	// own files) counts though the row doesn't say so.
	gen := only(t, SuggestInput{Files: []FileUse{{Path: "api/gen/client.go", MostAtOnce: 4}}, Generated: []string{"api/gen/**"}}, SuggestFileClash)
	if gen.Sentence != "api/gen/client.go was changed by 4 pull requests at once: put dependency updates in one task." {
		t.Errorf("found generated entry: %q", gen.Sentence)
	}

	s := only(t, SuggestInput{Files: []FileUse{{Path: "api/openapi.yaml", MostAtOnce: 6, AverageAtOnce: 3.25, TasksWaited: 3, Waited: 150 * mins}}}, SuggestFileClash)
	want := []Number{{"File", "api/openapi.yaml"}, {"Most pull requests at once", "6"}, {"Average pull requests at once", "3.2"},
		{"Tasks that waited for it", "3"}, {"Time they waited", "2 h 30 min"}}
	if !reflect.DeepEqual(s.Numbers, want) || s.TimeInvolved != 150*mins {
		t.Errorf("numbers = %v, time %v; want %v, 2 h 30 min", s.Numbers, s.TimeInvolved, want)
	}
	if s.Why != "Shown when a file was changed by 4 or more open pull requests at once, or 3 or more tasks waited for it." {
		t.Errorf("why = %q", s.Why)
	}

	// Just under both thresholds; shown again where the check is off (it
	// reads open pull requests and tasks, not the check).
	none(t, SuggestInput{Files: []FileUse{{Path: "go.sum", MostAtOnce: 3, TasksWaited: 2, Waited: 9 * hrs}}})
	only(t, SuggestInput{Files: []FileUse{{Path: "go.sum", MostAtOnce: 4}}, CheckOff: true}, SuggestFileClash)

	// One suggestion for the worst file: most waiting, then most at once.
	s = only(t, SuggestInput{Files: []FileUse{
		{Path: "a.go", MostAtOnce: 9},
		{Path: "b.go", MostAtOnce: 4, TasksWaited: 3, Waited: 2 * hrs},
		{Path: "c.go", MostAtOnce: 2},
		{Path: "d.go", MostAtOnce: 5, TasksWaited: 4, Waited: 2 * hrs},
	}}, SuggestFileClash)
	if !strings.HasPrefix(s.Sentence, "d.go ") {
		t.Errorf("picked %q, want d.go", s.Sentence)
	}
}

func TestTasksDropped(t *testing.T) {
	s := only(t, SuggestInput{TasksTaken: 14, TasksGivenBack: 2, TasksRanOut: 3, ClaimLength: 2 * hrs}, SuggestTasksDropped)
	if want := "5 of 14 tasks taken ended without a pull request; 3 ran out of time after 120 min: make tasks smaller, or give agents longer."; s.Sentence != want {
		t.Errorf("sentence\n got %q\nwant %q", s.Sentence, want)
	}
	if want := []Number{{"Tasks taken", "14"}, {"Given back", "2"}, {"Ran out of time", "3"}, {"Claim length", "120 min"}}; !reflect.DeepEqual(s.Numbers, want) {
		t.Errorf("numbers = %v, want %v", s.Numbers, want)
	}
	if s.Anchor != AnchorPace || s.TimeInvolved != 6*hrs {
		t.Errorf("anchor %q, time %v; want #handout, 6 h", s.Anchor, s.TimeInvolved)
	}
	if s.Why != "Shown when at least 3 tasks were taken and 25% or more ended without a pull request." {
		t.Errorf("why = %q", s.Why)
	}

	s = only(t, SuggestInput{TasksTaken: 14, TasksGivenBack: 3, TasksRanOut: 2, ClaimLength: 2 * hrs}, SuggestTasksDropped)
	if want := "3 of 14 tasks taken were given back without a pull request: check those tasks are clear and small enough."; s.Sentence != want {
		t.Errorf("sentence\n got %q\nwant %q", s.Sentence, want)
	}
	if s.Anchor != AnchorAll || s.TimeInvolved != 4*hrs {
		t.Errorf("anchor %q, time %v; want #all, 4 h", s.Anchor, s.TimeInvolved)
	}
	// Half ran out is not most.
	if s := only(t, SuggestInput{TasksTaken: 4, TasksGivenBack: 1, TasksRanOut: 1, ClaimLength: 45 * mins}, SuggestTasksDropped); s.Anchor != AnchorAll {
		t.Errorf("half ran out: %q", s.Sentence)
	}

	only(t, SuggestInput{TasksTaken: 3, TasksGivenBack: 1}, SuggestTasksDropped) // exactly 3 taken, 33%
	only(t, SuggestInput{TasksTaken: 8, TasksRanOut: 2}, SuggestTasksDropped)    // exactly 25%
	none(t, SuggestInput{TasksTaken: 2, TasksGivenBack: 2})                      // too few taken
	none(t, SuggestInput{TasksTaken: 9, TasksGivenBack: 1, TasksRanOut: 1})      // 22%
	none(t, SuggestInput{TasksTaken: 100, TasksGivenBack: 24})                   // 24%
	only(t, SuggestInput{TasksTaken: 4, TasksRanOut: 4, CheckOff: true}, SuggestTasksDropped)
}

func TestReviewerWait(t *testing.T) {
	base := SuggestInput{
		ReviewerWaits: Wait{Times: 5, Total: 200 * mins, Longest: 90 * mins}, // 40 min on average
		ReviewerRuns:  8, ReviewerGap: 60 * mins,
		ReviewerLauncherWorks: true, ReviewerAgent: "reviewer",
	}
	cases := []struct {
		name     string
		edit     func(*SuggestInput)
		sentence string
		anchor   string
	}{
		{"no launcher", func(in *SuggestInput) { in.ReviewerLauncherWorks = false },
			"Reviews wait 40 min on average and the reviewer runs about every 1 h: let Mergepace start it when a pull request is ready, or run it every 30 min.", "#start-reviewer"},
		{"budget", func(in *SuggestInput) { in.StartsHeldBudget = 6 },
			"Reviews wait 40 min on average: Mergepace couldn't start the reviewer 6 times because today's start budget was used up. Raise the daily budget.", AnchorBudget},
		{"hourly limit", func(in *SuggestInput) { in.StartsHeldLimit = 6 },
			"Reviews wait 40 min on average: Mergepace couldn't start the reviewer 6 times because the launcher's hourly limit was reached. Add a second reviewer launcher.", "#start-reviewer"},
		{"otherwise", func(*SuggestInput) {},
			"Reviews wait 40 min on average. Mergepace starts a reviewer for each pull request waiting for review.", AnchorTwoTasks},
	}
	for _, c := range cases {
		in := base
		c.edit(&in)
		s := only(t, in, SuggestReviewerWait)
		if s.Sentence != c.sentence || s.Anchor != c.anchor || s.TimeInvolved != 200*mins {
			t.Errorf("%s: got %q, %q, %v", c.name, s.Sentence, s.Anchor, s.TimeInvolved)
		}
	}
	// Budget and limit both held: the one held more often.
	in := base
	in.StartsHeldBudget, in.StartsHeldLimit = 2, 3
	if s := only(t, in, SuggestReviewerWait); s.Anchor != "#start-reviewer" {
		t.Errorf("limit held more: anchor %q", s.Anchor)
	}
	// No agent name: no link.
	in = base
	in.ReviewerLauncherWorks, in.ReviewerAgent = false, ""
	if s := only(t, in, SuggestReviewerWait); s.Anchor != "" {
		t.Errorf("anchor %q, want none", s.Anchor)
	}
	// Just under each threshold.
	in = base
	in.ReviewerWaits.Times = 4
	none(t, in)
	in = base
	in.ReviewerWaits.Total = 5*30*mins - 5 // average just under 30 min
	none(t, in)
	in.ReviewerWaits.Total = 5 * 30 * mins
	only(t, in, SuggestReviewerWait)
	in.CheckOff = true
	none(t, in)
}

// #3222: with fewer than 2 reviewer runs known the gap is unknown, so
// neither the sentence nor the numbers name one ("about every 0 min"),
// and no reviewer run known isn't shown as "Reviewer runs: 0".
func TestReviewerWaitUnknownGap(t *testing.T) {
	t.Parallel()
	base := SuggestInput{
		ReviewerWaits: Wait{Times: 5, Total: 200 * mins, Longest: 90 * mins}, // 40 min on average
		ReviewerAgent: "reviewer",
	}
	for _, c := range []struct {
		runs     int
		gap      time.Duration
		wantRuns string // "" when the number isn't shown
	}{
		{0, 0, ""},
		{1, 0, "1"},
		{2, 10 * time.Second, "2"}, // rounds to 0 min: not a gap to name
	} {
		in := base
		in.ReviewerRuns, in.ReviewerGap = c.runs, c.gap
		s := only(t, in, SuggestReviewerWait)
		if want := "Reviews wait 40 min on average: let Mergepace start the reviewer when a pull request is ready, or run it every 30 min."; s.Sentence != want {
			t.Errorf("%d runs: sentence\n got %q\nwant %q", c.runs, s.Sentence, want)
		}
		runs := ""
		for _, n := range s.Numbers {
			switch n.Label {
			case "Usual gap between runs":
				t.Errorf("%d runs: a gap is named: %v", c.runs, s.Numbers)
			case "Reviewer runs":
				runs = n.Value
			}
		}
		if runs != c.wantRuns {
			t.Errorf("%d runs: Reviewer runs shown as %q, want %q", c.runs, runs, c.wantRuns)
		}
	}
	// Two runs a known gap apart: both numbers, and the gap in the sentence.
	in := base
	in.ReviewerRuns, in.ReviewerGap = 2, 45*mins
	s := only(t, in, SuggestReviewerWait)
	if !strings.Contains(s.Sentence, "about every 45 min") {
		t.Errorf("known gap: %q", s.Sentence)
	}
	if got := s.Numbers[len(s.Numbers)-2:]; got[0] != (Number{"Reviewer runs", "2"}) || got[1] != (Number{"Usual gap between runs", "45 min"}) {
		t.Errorf("known gap: numbers %v", s.Numbers)
	}
}

func TestMergeWait(t *testing.T) {
	base := SuggestInput{MergeWaits: Wait{Times: 5, Total: 225 * mins, Longest: 2 * hrs}, BuilderAgent: "builder"}
	s := only(t, base, SuggestMergeWait)
	if want := "Approved pull requests wait 45 min before they're merged: let Mergepace start a builder to merge them."; s.Sentence != want || s.Anchor != "#start-builder" {
		t.Errorf("no launcher: %q, %q", s.Sentence, s.Anchor)
	}
	if len(s.Numbers) != 3 || s.Numbers[2].Value != "2 h" {
		t.Errorf("numbers = %v", s.Numbers)
	}
	base.BuilderLauncherWorks = true
	s = only(t, base, SuggestMergeWait)
	if want := "Approved pull requests wait 45 min before they're merged: tell builders to merge their ready pull requests before taking new work."; s.Sentence != want || s.Anchor != AnchorInstructions {
		t.Errorf("otherwise: %q, %q", s.Sentence, s.Anchor)
	}
	in := base
	in.MergeWaits.Times = 4
	none(t, in)
	in = base
	in.MergeWaits.Total = 5*30*mins - 5
	none(t, in)
	in.MergeWaits.Total = 5 * 30 * mins
	only(t, in, SuggestMergeWait)
	in.CheckOff = true
	none(t, in)
}

func TestWaitsOnTask(t *testing.T) {
	tasks := []BlockedTask{{"#1", 2 * hrs}, {"#2", 3 * hrs}, {"#3", 30 * mins}} // 5.5 h
	task := SuggestInput{Blockers: []Blocker{{Ref: "#44", Tasks: tasks}}}
	s := only(t, task, SuggestWaitsOnTask)
	if want := "3 tasks waited on #44 for 5 h 30 min in total: get #44 done first."; s.Sentence != want ||
		s.HostLink != HostTask || s.HostRef != "#44" || s.Anchor != "" || len(s.Numbers) != 3 || s.TimeInvolved != 330*mins {
		t.Errorf("task: %+v", s)
	}
	pull := SuggestInput{Blockers: []Blocker{{Ref: "#44", IsPull: true, Tasks: tasks}}}
	s = only(t, pull, SuggestWaitsOnTask)
	if want := "3 tasks waited on pull request #44 for 5 h 30 min in total: get it reviewed and merged first."; s.Sentence != want || s.HostLink != HostPull {
		t.Errorf("pull: %+v", s)
	}
	// Under 3 tasks: not shown.
	none(t, SuggestInput{Blockers: []Blocker{{Ref: "#44", Tasks: tasks[:2]}}})
	// Only the blocker with the most waiting is shown.
	many := SuggestInput{Blockers: []Blocker{
		{Ref: "#50", Tasks: []BlockedTask{{"#1", mins}, {"#2", mins}, {"#3", mins}}},
		{Ref: "#44", Tasks: tasks},
	}}
	if s := only(t, many, SuggestWaitsOnTask); s.HostRef != "#44" {
		t.Errorf("blocker = %s, want #44", s.HostRef)
	}
}

func TestSuggestOrder(t *testing.T) {
	in := SuggestInput{
		MainTotals:         MainTotals{Merges: 1, RedAfterMerge: 30 * mins}, // the least time, still first
		PeopleWaits:        map[string]Wait{LineDefault: {Times: 3, Total: 7 * hrs}},
		CommitsWithResults: 10, CommitsFailed: 5, FixTests: 9 * hrs,
		PullsReviewed: 5, PullsChangesAsked: 5, FixReview: 2 * hrs,
	}
	want := []string{SuggestMainBreaks, SuggestTestsFail, SuggestPeopleWait, SuggestChangesAsked}
	if got := ids(Suggest(in)); !reflect.DeepEqual(got, want) {
		t.Errorf("order = %v, want %v", got, want)
	}

	// Rules 5, 9 and 11 join the same order by time involved.
	mixed := testsWaitInput() // 9 h waiting for tests
	mixed.MainTotals = MainTotals{Merges: 1, RedAfterMerge: 30 * mins}
	mixed.PeopleWaits = map[string]Wait{LineDefault: {Times: 3, Total: 7 * hrs}}
	mixed.CommitsFailed, mixed.FixTests = 15, 10*hrs
	mixed.Files = []FileUse{{Path: "go.sum", MostAtOnce: 5, TasksWaited: 3, Waited: 8 * hrs}}
	mixed.TasksTaken, mixed.TasksRanOut, mixed.ClaimLength = 6, 2, 2*hrs // 4 h
	mixed.PullsReviewed, mixed.PullsChangesAsked, mixed.FixReview = 5, 5, 2*hrs
	want = []string{SuggestMainBreaks, SuggestTestsFail, SuggestTestsWait, SuggestFileClash, SuggestPeopleWait, SuggestTasksDropped, SuggestChangesAsked}
	if got := ids(Suggest(mixed)); !reflect.DeepEqual(got, want) {
		t.Errorf("mixed order = %v, want %v", got, want)
	}

	// Rules 2, 4 and 10 join it too.
	mixed.ReviewerWaits = Wait{Times: 5, Total: 8*hrs + 30*mins} // 8.5 h
	mixed.MergeWaits = Wait{Times: 5, Total: 6 * hrs}
	mixed.Blockers = []Blocker{{Ref: "#44", Tasks: []BlockedTask{{"#1", 2 * hrs}, {"#2", 2 * hrs}, {"#3", hrs}}}} // 5 h
	want = []string{SuggestMainBreaks, SuggestTestsFail, SuggestTestsWait, SuggestReviewerWait, SuggestFileClash,
		SuggestPeopleWait, SuggestMergeWait, SuggestWaitsOnTask, SuggestTasksDropped, SuggestChangesAsked}
	if got := ids(Suggest(mixed)); !reflect.DeepEqual(got, want) {
		t.Errorf("mixed order with rules 2, 4, 10 = %v, want %v", got, want)
	}

	// Equal time keeps the rules' own order.
	in.MainTotals = MainTotals{}
	in.FixTests, in.FixReview = 7*hrs, 7*hrs
	want = []string{SuggestPeopleWait, SuggestTestsFail, SuggestChangesAsked}
	if got := ids(Suggest(in)); !reflect.DeepEqual(got, want) {
		t.Errorf("order with ties = %v, want %v", got, want)
	}
}

func TestSuggestSafety(t *testing.T) {
	for _, s := range Suggest(SuggestInput{
		MainTotals:  MainTotals{Merges: 1, RedAfterMerge: hrs},
		PeopleWaits: map[string]Wait{LineDefault: {Times: 5, Total: 20 * hrs}, LineRisky: {Times: 9, Total: 90 * hrs}},
	}) {
		low := strings.ToLower(s.Sentence)
		for _, word := range []string{"security alert", "fewer people", "skip the check", "without people"} {
			if strings.Contains(low, word) {
				t.Errorf("%s suggests looser rules: %q", s.ID, s.Sentence)
			}
		}
	}
}

func TestEnoughDataAndTexts(t *testing.T) {
	if EnoughData(4) || !EnoughData(5) || !EnoughData(40) {
		t.Error("EnoughData needs 5 or more ended agent pull requests")
	}
	if got, want := NothingToSuggest(), "Nothing to change right now. Mergepace checks again every 15 minutes."; got != want {
		t.Errorf("NothingToSuggest = %q, want %q", got, want)
	}
	if got, want := NotEnoughYet(3), "Not enough yet: suggestions need at least 5 pull requests from agents in a repository. So far: 3."; got != want {
		t.Errorf("NotEnoughYet = %q, want %q", got, want)
	}
	if Suggest(SuggestInput{}) != nil {
		t.Error("Suggest with no numbers should return nil")
	}
}

func TestIdleRuns(t *testing.T) {
	builder := func(runs, idle int, answers map[string]int) SuggestInput {
		return SuggestInput{MostAgentsToday: 2, Agents: []AgentRuns{{Name: "builder-b", Runs: runs, Idle: idle, Answers: answers}}}
	}
	for _, c := range []struct {
		name       string
		in         SuggestInput
		want       string
		wantAnchor string
	}{
		{"no ready task", builder(8, 6, map[string]int{AnswerNoFreeTask: 5, AnswerPaceReached: 1}),
			"builder-b took no task in 6 of 8 runs in the last 24 hours: there were no ready tasks. Add more ready tasks, or pause one builder.", AnchorYours},
		{"agents at the most allowed", builder(8, 6, map[string]int{AnswerPaceReached: 4, AnswerNoFreeTask: 2}),
			"builder-b took no task in 6 of 8 runs in the last 24 hours: 2 agents were already working, the most allowed. One builder is enough right now, or allow more at the same time.", AnchorPace},
		{"files in use", builder(4, 2, map[string]int{AnswerFilesInUse: 2}),
			"builder-b took no task in 2 of 4 runs in the last 24 hours: every ready task changes files already being changed. Split those tasks.", ""},
		{"reviewer", SuggestInput{Agents: []AgentRuns{{Name: "reviewer", Reviewer: true, Runs: 6, Idle: 5}}},
			"The reviewer found nothing to review in 5 of 6 runs in the last 24 hours: let Mergepace start it only when a pull request is ready.", "#start-reviewer"},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := only(t, c.in, SuggestIdleRuns)
			if s.Sentence != c.want || s.Anchor != c.wantAnchor {
				t.Errorf("got %q (%q), want %q (%q)", s.Sentence, s.Anchor, c.want, c.wantAnchor)
			}
		})
	}
	t.Run("not shown", func(t *testing.T) {
		none(t, builder(3, 3, map[string]int{AnswerNoFreeTask: 3}))                      // 3 runs
		none(t, builder(4, 1, map[string]int{AnswerNoFreeTask: 1}))                      // under half
		none(t, builder(8, 6, map[string]int{AnswerMainBroken: 4, AnswerNoFreeTask: 2})) // main failing hides it
		none(t, builder(8, 6, map[string]int{AnswerMainBroken: 3, AnswerNoFreeTask: 3})) // a tie hides it too
		none(t, builder(8, 6, nil))                                                      // no answer to word it by
	})
	t.Run("after the timed rules", func(t *testing.T) {
		in := builder(8, 6, map[string]int{AnswerNoFreeTask: 6})
		in.CommitsWithResults, in.CommitsFailed, in.FixTests = 10, 3, 0 // tests_fail with no time
		in.PullsReviewed, in.PullsChangesAsked, in.FixReview = 5, 2, time.Hour
		got := ids(Suggest(in))
		if want := []string{SuggestChangesAsked, SuggestIdleRuns, SuggestTestsFail}; !reflect.DeepEqual(got[:2], want[:2]) {
			t.Errorf("order = %v, want changes_asked first, idle_runs second", got)
		}
	})
}

func TestRoomForMore(t *testing.T) {
	ok := func() SuggestInput {
		return SuggestInput{
			AgentWaits:      Wait{Times: 5, Total: 5 * 126 * mins},
			MergeUsual:      20 * mins,
			MergeGoal:       2 * hrs,
			MainRedShare:    0.02,
			NoTaskAnswers:   map[string]int{AnswerPaceReached: 3, AnswerNoFreeTask: 3},
			MostAgentsToday: 2,
		}
	}
	s := only(t, ok(), SuggestRoomForMore)
	if want := "Tasks waited 2 h 6 min on average for an agent while work merged in 20 min: allow up to 3 agents at the same time."; s.Sentence != want || s.Anchor != AnchorPace {
		t.Errorf("got %q (%q), want %q", s.Sentence, s.Anchor, want)
	}
	for name, change := range map[string]func(*SuggestInput){
		"4 waits":                  func(in *SuggestInput) { in.AgentWaits.Times = 4 },
		"average just under 1 h":   func(in *SuggestInput) { in.AgentWaits.Total = 5*hrs - 5*time.Second },
		"merge over half the goal": func(in *SuggestInput) { in.MergeUsual = hrs + mins },
		"5% red":                   func(in *SuggestInput) { in.MainRedShare = 0.05 },
		"under half pace answers":  func(in *SuggestInput) { in.NoTaskAnswers = map[string]int{AnswerPaceReached: 2, AnswerNoFreeTask: 3} },
		"no answers":               func(in *SuggestInput) { in.NoTaskAnswers = nil },
		"check off":                func(in *SuggestInput) { in.CheckOff = true },
		"time to merge unknown":    func(in *SuggestInput) { in.MergeUsual = 0 },
		"time to merge negative":   func(in *SuggestInput) { in.MergeUsual = -mins },
	} {
		in := ok()
		change(&in)
		t.Run(name, func(t *testing.T) { none(t, in) })
	}
	t.Run("exactly at the limits", func(t *testing.T) {
		in := ok()
		in.AgentWaits.Total = 5 * hrs
		in.MergeUsual = hrs
		in.NoTaskAnswers = map[string]int{AnswerPaceReached: 3, AnswerFilesInUse: 3}
		only(t, in, SuggestRoomForMore)
	})
	t.Run("default goal", func(t *testing.T) {
		in := ok()
		in.MergeGoal = 0
		in.MergeUsual = 61 * mins
		none(t, in)
	})
}

func usageBase() SuggestInput {
	return SuggestInput{UsageRuns: 10, UsageRunsReported: 7, UsageTotal: 1_000_000}
}

func TestUsageReviews(t *testing.T) {
	t.Parallel()
	mk := func(f func(*SuggestInput)) SuggestInput {
		in := usageBase()
		in.PullsReviewed, in.ReviewRounds, in.ReviewUsage = 5, 5, 420_000
		f(&in)
		return in
	}
	for name, c := range map[string]struct {
		in   SuggestInput
		want string // "" = not shown
	}{
		"each, one review each": {mk(func(*SuggestInput) {}),
			"Reviews used 42% of usage, about 84k tokens each: tell the reviewer to read only the changed files and their tests."},
		"many rounds": {mk(func(in *SuggestInput) { in.ReviewRounds = 15 }),
			"Reviews used 42% of usage, mostly on pull requests reviewed 3 times or more: add what the reviewer usually asks for to what agents are told with each task."},
		"just under 2 rounds": {mk(func(in *SuggestInput) { in.ReviewRounds = 9 }),
			"Reviews used 42% of usage, about 47k tokens each: tell the reviewer to read only the changed files and their tests."},
		"4 pull requests":  {mk(func(in *SuggestInput) { in.PullsReviewed = 4 }), ""},
		"69% coverage":     {mk(func(in *SuggestInput) { in.UsageRuns, in.UsageRunsReported = 100, 69 }), ""},
		"70% coverage":     {mk(func(in *SuggestInput) { in.UsageRuns, in.UsageRunsReported = 100, 70 }), "x"},
		"just under 40%":   {mk(func(in *SuggestInput) { in.ReviewUsage = 399_999 }), ""},
		"exactly 40%":      {mk(func(in *SuggestInput) { in.ReviewUsage = 400_000 }), "x"},
		"nothing reported": {mk(func(in *SuggestInput) { in.UsageTotal = 0 }), ""},
	} {
		c := c
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := Suggest(c.in)
			if c.want == "" {
				if len(got) != 0 {
					t.Fatalf("shown: %v", ids(got))
				}
				return
			}
			s := only(t, c.in, SuggestUsageReviews)
			if c.want != "x" && s.Sentence != c.want {
				t.Errorf("sentence = %q, want %q", s.Sentence, c.want)
			}
			if s.Kind != KindAsk {
				t.Errorf("kind = %v", s.Kind)
			}
		})
	}
	s := only(t, mk(func(in *SuggestInput) { in.ReviewRounds = 15 }), SuggestUsageReviews)
	if s.Anchor != AnchorInstructions {
		t.Errorf("anchor = %q", s.Anchor)
	}
	s = only(t, mk(func(*SuggestInput) {}), SuggestUsageReviews)
	if s.Anchor != AnchorTwoTasks {
		t.Errorf("anchor = %q", s.Anchor)
	}
}

func TestTierMismatch(t *testing.T) {
	t.Parallel()
	mk := func(m ...TierMismatch) SuggestInput {
		return SuggestInput{TierMismatches: m}
	}
	s := only(t, mk(TierMismatch{"light", "strong", 12, 720_000}), SuggestTierMismatch)
	want := "12 light tasks ran on the strong launcher (no light launcher works). Light tasks here use about 60k tokens each on it: add a light launcher."
	if s.Sentence != want {
		t.Errorf("sentence = %q", s.Sentence)
	}
	if s.Anchor != AnchorStartBuilder {
		t.Errorf("anchor = %q", s.Anchor)
	}
	none(t, mk(TierMismatch{"light", "strong", 4, 1}))
	// Never the other way, and never the same tier.
	none(t, mk(TierMismatch{"strong", "light", 50, 1}, TierMismatch{"standard", "standard", 50, 1}, TierMismatch{"strong", "light", 9, 1}))
	// The tier with the most tasks.
	s = only(t, mk(TierMismatch{"light", "standard", 6, 6}, TierMismatch{"standard", "strong", 8, 8}), SuggestTierMismatch)
	if !strings.HasPrefix(s.Sentence, "8 standard tasks ran on the strong launcher") {
		t.Errorf("sentence = %q", s.Sentence)
	}
	// No usage known: no invented number.
	s = only(t, mk(TierMismatch{"light", "strong", 5, 0}), SuggestTierMismatch)
	if strings.Contains(s.Sentence, "tokens") {
		t.Errorf("sentence = %q", s.Sentence)
	}
}

func TestUsageThrown(t *testing.T) {
	t.Parallel()
	mk := func(total int64, k map[string]int64) SuggestInput {
		return SuggestInput{UsageTotal: total, ThrownUsage: k, ThrownTasks: 5}
	}
	for name, c := range map[string]struct {
		in   SuggestInput
		want string
	}{
		"given back": {mk(4_000_000, map[string]int64{ThrownGivenBack: 600_000, ThrownRanOut: 600_000, ThrownClosed: 100_000}),
			"33% of usage went on tasks given back or run out (5 tasks, about 1.2M): make tasks smaller and clearer."},
		"closed": {mk(4_000_000, map[string]int64{ThrownClosed: 600_000, ThrownDuplicate: 600_000, ThrownGivenBack: 100_000}),
			"33% of usage went on pull requests closed without merging: check tasks aren't done twice."},
		"idle": {mk(4_000_000, map[string]int64{ThrownIdle: 1_200_000, ThrownGivenBack: 100_000}),
			"33% of usage went on runs that did nothing: let Mergepace start agents only when there's work."},
		"under 500k":  {mk(1_000_000, map[string]int64{ThrownGivenBack: 499_999}), ""},
		"500k, 50%":   {mk(1_000_000, map[string]int64{ThrownGivenBack: 500_000}), "50% of usage went on tasks given back or run out (5 tasks, about 500k): make tasks smaller and clearer."},
		"under 20%":   {mk(5_000_000, map[string]int64{ThrownGivenBack: 999_999}), ""},
		"exactly 20%": {mk(5_000_000, map[string]int64{ThrownIdle: 1_000_000}), "20% of usage went on runs that did nothing: let Mergepace start agents only when there's work."},
	} {
		got := Suggest(c.in)
		if c.want == "" {
			if len(got) != 0 {
				t.Errorf("%s: shown: %v", name, ids(got))
			}
			continue
		}
		if len(got) != 1 || got[0].ID != SuggestUsageThrown || got[0].Sentence != c.want || got[0].Anchor != AnchorWaste {
			t.Errorf("%s: got %+v, want %q", name, got, c.want)
		}
	}
}

func TestBudgetHeld(t *testing.T) {
	t.Parallel()
	in := SuggestInput{BudgetHolds: 9, BudgetWindow: "5-hour", TasksWaiting: 6}
	s := only(t, in, SuggestBudgetHeld)
	want := "Mergepace held 9 starts because the 5-hour budget was used up, while 6 tasks waited: raise that budget, or spread it over the window."
	if s.Sentence != want || s.Anchor != AnchorBudget {
		t.Errorf("got %q, %q", s.Sentence, s.Anchor)
	}
	in.BudgetHolds = 4
	none(t, in)
	in.BudgetHolds, in.TasksWaiting = 5, 0
	none(t, in)
	in.ReviewsWaiting = 1
	if s := only(t, in, SuggestBudgetHeld); !strings.Contains(s.Sentence, "while 1 review waited") {
		t.Errorf("sentence = %q", s.Sentence)
	}
	in.TasksWaiting, in.ReviewsWaiting = 3, 2
	if s := only(t, in, SuggestBudgetHeld); !strings.Contains(s.Sentence, "while 5 tasks and reviews waited") {
		t.Errorf("sentence = %q", s.Sentence)
	}
}

func TestUsageRulesOrder(t *testing.T) {
	t.Parallel()
	in := usageBase()
	in.UsageTotal = 4_000_000
	in.UsageRunsReported = 10
	in.PullsReviewed, in.ReviewRounds, in.ReviewUsage = 5, 5, 1_700_000
	in.ThrownUsage = map[string]int64{ThrownGivenBack: 900_000}
	in.TierMismatches = []TierMismatch{{"light", "strong", 5, 100_000}}
	in.BudgetHolds, in.BudgetWindow, in.TasksWaiting = 5, "5-hour", 1
	// A rule with time, idle_runs (no time) and an alert-like main break.
	in.MainTotals = MainTotals{Merges: 1, RedAfterMerge: 40 * mins}
	in.Agents = []AgentRuns{{Name: "b", Runs: 4, Idle: 4, Answers: map[string]int{AnswerNoFreeTask: 4}}}
	got := ids(Suggest(in))
	want := []string{SuggestMainBreaks, SuggestIdleRuns, SuggestUsageReviews, SuggestUsageThrown, SuggestTierMismatch, SuggestBudgetHeld}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("order = %v, want %v", got, want)
	}
}

// totals is the merges and time of breaks that don't overlap.
func totals(bs []MainBreak) MainTotals {
	var t MainTotals
	for _, b := range bs {
		t.Merges++
		t.RedAfterMerge += b.Failed
	}
	return t
}

// Merges that broke main at the same time share the red time: it counts
// once, not once per merge (#2757).
func TestMainBreaksOverlappingCountOnce(t *testing.T) {
	t.Parallel()
	in := SuggestInput{
		MainBreaks: []MainBreak{{Pull: 1, Failed: 40 * mins}, {Pull: 2, Failed: 30 * mins}},
		MainTotals: MainTotals{Merges: 2, RedAfterMerge: 40 * mins},
	}
	s := only(t, in, SuggestMainBreaks)
	if s.TimeInvolved != 40*mins || !strings.Contains(s.Sentence, "2 merges broke the tests on main (40 min failing in total)") {
		t.Errorf("got %v %q, want 40 min once", s.TimeInvolved, s.Sentence)
	}
}

func TestMainTotalsSentence(t *testing.T) {
	t.Parallel()
	if got := (MainTotals{}).Sentence(); got != "No merge broke the tests on main." {
		t.Errorf("none = %q", got)
	}
	got := MainTotals{Merges: 14, RedAfterMerge: 324 * mins}.Sentence()
	if want := "14 merges broke the tests on main; main's tests failed for 5 h 24 min after them."; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// The rule line is called "Everything else" wherever people see it.
func TestPeopleWaitSaysEverythingElse(t *testing.T) {
	t.Parallel()
	s := only(t, SuggestInput{PeopleWaits: map[string]Wait{LineDefault: {Times: 3, Total: 9 * hrs}}}, SuggestPeopleWait)
	text := s.Sentence + " " + s.Why
	if strings.Contains(text, "Anything else") {
		t.Errorf("text says \"Anything else\": %q", text)
	}
	if !strings.Contains(s.Why, `"Everything else"`) {
		t.Errorf("why = %q, want it to name \"Everything else\"", s.Why)
	}
}

func TestTileSuggestion(t *testing.T) {
	t.Parallel()
	mk := func(id string, d time.Duration) Suggestion { return Suggestion{ID: id, TimeInvolved: d} }
	for _, c := range []struct {
		name, tile string
		list       []Suggestion
		want       string
	}{
		{"main red links", TileMainRed, []Suggestion{mk(SuggestMainBreaks, 0)}, SuggestMainBreaks},
		{"main red on track", TileMainRed, []Suggestion{mk(SuggestTestsWait, 1)}, ""},
		{"merge time: largest wait", TileTimeToMerge, []Suggestion{mk(SuggestReviewerWait, time.Hour), mk(SuggestMergeWait, 3*time.Hour), mk(SuggestPeopleWait, 2*time.Hour), mk(SuggestFileClash, 9*time.Hour)}, SuggestMergeWait},
		{"merge time: tests can win", TileTimeToMerge, []Suggestion{mk(SuggestReviewerWait, time.Hour), mk(SuggestTestsWait, 4*time.Hour)}, SuggestTestsWait},
		{"merge time on track", TileTimeToMerge, []Suggestion{mk(SuggestFileClash, time.Hour)}, ""},
		{"merged: file clash first", TileMerged, []Suggestion{mk(SuggestRoomForMore, 0), mk(SuggestFileClash, 0)}, SuggestFileClash},
		{"merged: pace line", TileMerged, []Suggestion{mk(SuggestRoomForMore, 0)}, SuggestRoomForMore},
		{"merged: merge limit", TileMerged, []Suggestion{mk(SuggestMergeLimit, 0)}, SuggestMergeLimit},
		{"merged on track", TileMerged, []Suggestion{mk(SuggestTestsWait, 1)}, ""},
		{"cancelled links", TileCancelled, []Suggestion{mk(SuggestTestsWait, 1)}, SuggestTestsWait},
		{"cancelled on track", TileCancelled, nil, ""},
		{"merge time: done wait is skipped", TileTimeToMerge, []Suggestion{{ID: SuggestReviewerWait, Kind: KindDone, TimeInvolved: 5 * time.Hour}, {ID: SuggestMergeWait, Kind: KindAsk, TimeInvolved: 3 * time.Hour}}, SuggestMergeWait},
		{"merge time: only done is on track", TileTimeToMerge, []Suggestion{{ID: SuggestReviewerWait, Kind: KindDone, TimeInvolved: 5 * time.Hour}}, ""},
		{"unknown tile", "nope", []Suggestion{mk(SuggestTestsWait, 1)}, ""},
	} {
		if got := TileSuggestion(c.tile, c.list); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

// Auto suggestions are applied (#4935): a screen that doesn't know the
// repository shows one as auto, with its page.
func TestAutoApplies(t *testing.T) {
	t.Parallel()
	if !AutoApplies {
		t.Fatal("AutoApplies is false: Mergepace makes no auto change")
	}
	s := Suggestion{Kind: KindAuto, Anchor: AnchorHot}
	if s.ShownKind() != KindAuto || s.Action() != ActionOpen {
		t.Errorf("auto shown as %q with action %q, want auto with open", s.ShownKind(), s.Action())
	}
}

// The root of the wait is named with Needs you's choices; a blocker that is
// closed with nothing open after it is never named (#5652).
func TestWaitsOnTaskRoot(t *testing.T) {
	tasks := []BlockedTask{{"#1", 2 * hrs}, {"#2", 3 * hrs}, {"#3", 30 * mins}}
	in := SuggestInput{Blockers: []Blocker{{Ref: "#4134", Root: "#5577", NotTask: true, Tasks: tasks}}}
	s := only(t, in, SuggestWaitsOnTask)
	want := "3 tasks waited on #4134 for 5 h 30 min in total, and #5577 isn't a task for agents. Do #5577, make it a task, or remove it from the After: line."
	if s.Sentence != want || s.HostRef != "#5577" {
		t.Errorf("got %q (ref %s)", s.Sentence, s.HostRef)
	}
	in = SuggestInput{Blockers: []Blocker{{Ref: "#4134", Root: "#5581", Tasks: tasks}}}
	if s := only(t, in, SuggestWaitsOnTask); s.HostRef != "#5581" || !strings.Contains(s.Sentence, "get #5581 done first") {
		t.Errorf("task root: %+v", s)
	}
	none(t, SuggestInput{Blockers: []Blocker{{Ref: "#4134", Gone: true, Tasks: tasks}}})
}

func TestMainBreaksPlanBlocked(t *testing.T) {
	two := []MainBreak{{Pull: 12, Failed: 48 * mins}, {Pull: 15, Failed: 90 * mins}}
	s := only(t, SuggestInput{MainBreaks: two, MainTotals: totals(two), CheckPlanBlocked: true}, SuggestMainBreaks)
	if s.Anchor != "" || strings.Contains(s.Sentence, "make Mergepace's check required") || !strings.Contains(s.Sentence, "doesn't let Mergepace's check be required") {
		t.Errorf("plan blocked: %+v", s)
	}
}

// The light first step is the one suggestion whose action is a pull request
// Mergepace opens; it keeps its guide link as the fallback. Every other
// suggestion keeps its action.
func TestLightFirstStepActionIsPullRequest(t *testing.T) {
	t.Parallel()
	s := only(t, testsWaitInput(), SuggestTestsWait)
	if s.Action() != ActionPullRequest || !s.OpenPullRequest || s.DocLink != DocLightFirstStep {
		t.Errorf("light first step: action %q, open %v, doc %q", s.Action(), s.OpenPullRequest, s.DocLink)
	}
	share := testsWaitInput()
	share.TestRunsStopped = 5
	if o := only(t, share, SuggestTestsWait); o.OpenPullRequest || o.Action() != ActionHost {
		t.Errorf("the other tests_wait variant: action %q, open %v", o.Action(), o.OpenPullRequest)
	}
}

func TestDurationReadsLongWaitsInDays(t *testing.T) {
	t.Parallel()
	cases := []struct {
		d    time.Duration
		want string
	}{
		{95*hrs + 30*mins, "3 days"},
		{4 * 24 * hrs, "4 days"},
		{1025 * hrs, "42 days"},
	}
	for _, c := range cases {
		if got := Duration(c.d); got != c.want {
			t.Errorf("Duration(%v) = %q, want %q", c.d, got, c.want)
		}
	}
}
