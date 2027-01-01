package stuck

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
)

// Every kind, just under and just over its limit, and cleared when the
// condition ends.
func TestFindEveryKind(t *testing.T) {
	type tc struct {
		f    Facts
		want []string // kinds found
	}
	base := func(mod func(*Facts)) Facts {
		f := Facts{Now: now, Events: recent, LastAsked: at(tick), MainTests: TestsPassing, MainTestsSince: at(10 * time.Hour)}
		mod(&f)
		return f
	}
	pr := func(p PR) func(*Facts) { return func(f *Facts) { f.PRs = []PR{p} } }
	// quietThen is two days with nothing to do, then a task written d ago.
	quietThen := func(d time.Duration) Facts {
		return base(func(f *Facts) {
			f.Tasks, f.LastAsked, f.ReadySince = []Task{{Ref: "#1", Ready: true}}, at(50*time.Hour), at(d)
			f.Events = []events.Event{{At: at(50 * time.Hour), Kind: events.PRMerged}}
		})
	}
	none := []string(nil)
	cases := map[string]tc{
		"nothing stuck": {base(func(*Facts) {}), none},

		// review_waiting: 30 min (#627).
		"review: under":   {base(pr(waitingReview(ReviewWaitingAfter - tick))), none},
		"review: over":    {base(pr(waitingReview(ReviewWaitingAfter + tick))), []string{ReviewWaiting}},
		"review: exactly": {base(pr(waitingReview(ReviewWaitingAfter))), []string{ReviewWaiting}},

		// ci_stopped: CI stopped on the head and nobody ran it again.
		"ci stopped: under": {base(pr(PR{Number: 3, HeadPushed: at(CIStoppedAfter - tick), Tests: TestsStopped})), none},
		"ci stopped: over":  {base(pr(PR{Number: 3, HeadPushed: at(CIStoppedAfter + tick), Tests: TestsStopped})), []string{CIStopped}},
		"ci stopped: counted from when it stopped, not the push": {base(pr(PR{Number: 3, HeadPushed: at(5 * time.Hour), TestsSince: at(CIStoppedAfter - tick), Tests: TestsStopped})), none},
		"ci stopped: draft":         {base(pr(PR{Number: 3, HeadPushed: at(5 * time.Hour), Tests: TestsStopped, Draft: true})), none},
		"ci stopped: passing":       {base(pr(PR{Number: 3, HeadPushed: at(5 * time.Hour), Tests: TestsPassing, Needs: NeedsNever})), none},
		"ci stopped: failing":       {base(pr(PR{Number: 3, HeadPushed: at(5 * time.Hour), Tests: TestsFailing, FixerOn: true})), none},
		"ci stopped: running again": {base(pr(PR{Number: 3, HeadPushed: at(5 * time.Hour), Tests: TestsRunning})), none},

		// review_not_started replaces it while no reviewer has the head (#664).
		"not started: under": {base(pr(notStarted(ReviewWaitingAfter - tick))), none},
		"not started: over":  {base(pr(notStarted(ReviewWaitingAfter + tick))), []string{ReviewNotStarted}},
		"not started: cleared by the approval": {base(pr(func() PR {
			p := notStarted(2 * time.Hour)
			p.Approvals = 1
			return p
		}())), none},
		"not started: people's approvals stay review_waiting": {base(pr(func() PR {
			p := notStarted(2 * time.Hour)
			p.Needs = NeedsPeople
			return p
		}())), []string{ReviewWaiting}},
		"review: people": {base(pr(func() PR {
			p := waitingReview(2 * time.Hour)
			p.Needs, p.Needed = NeedsPeople, 2
			return p
		}())), []string{ReviewWaiting}},
		"review: 1 of 2 reviewer agents still waits": {base(pr(func() PR {
			p := waitingReview(2 * time.Hour)
			p.Needed, p.Approvals = 2, 1
			return p
		}())), []string{ReviewWaiting}},
		"review: cleared by the approval": {base(pr(func() PR {
			p := waitingReview(2 * time.Hour)
			p.Approvals = 1
			return p
		}())), none},
		"review: tests still running": {base(pr(func() PR {
			p := waitingReview(2 * time.Hour)
			p.Tests = TestsRunning
			return p
		}())), none},
		"review: the agent merges it": {base(pr(func() PR {
			p := waitingReview(2 * time.Hour)
			p.Needs = NeedsNothing
			return p
		}())), none},
		"review: draft": {base(pr(func() PR {
			p := waitingReview(2 * time.Hour)
			p.Draft = true
			return p
		}())), none},
		"review: counted from the push when tests passed before it": {base(pr(PR{Number: 3, HeadPushed: at(ReviewWaitingAfter - tick), Tests: TestsPassing, TestsSince: at(5 * time.Hour), Needs: NeedsReviewer})), none},

		// failing_not_fixed: 20 min with nobody on it (#965).
		"failing: under":                 {base(pr(PR{Number: 8, HeadPushed: at(5 * time.Hour), TestsSince: at(FailingNotFixedAfter - tick), Tests: TestsFailing})), none},
		"failing: over":                  {base(pr(PR{Number: 8, HeadPushed: at(5 * time.Hour), TestsSince: at(FailingNotFixedAfter + tick), Tests: TestsFailing})), []string{FailingNotFixed}},
		"failing: since the push":        {base(pr(PR{Number: 8, HeadPushed: at(FailingNotFixedAfter + tick), Tests: TestsFailing})), []string{FailingNotFixed}},
		"failing: since not known":       {base(pr(PR{Number: 8, Tests: TestsFailing})), none},
		"failing: an agent is on it":     {base(pr(PR{Number: 8, TestsSince: at(3 * time.Hour), Tests: TestsFailing, FixerOn: true})), none},
		"failing: builder started since": {base(pr(PR{Number: 8, TestsSince: at(3 * time.Hour), FixerTried: at(FailingNotFixedAfter - tick), Tests: TestsFailing})), none},
		"failing: builder stopped":       {base(pr(PR{Number: 8, TestsSince: at(3 * time.Hour), FixerTried: at(FailingNotFixedAfter + tick), Tests: TestsFailing})), []string{FailingNotFixed}},
		"failing: draft":                 {base(pr(PR{Number: 8, TestsSince: at(3 * time.Hour), Tests: TestsFailing, Draft: true})), none},
		"failing: CI didn't start":       {base(pr(PR{Number: 8, TestsSince: at(3 * time.Hour), Tests: TestsFailing, FailedEarly: CINotStartedRuns, FailedEarlySince: at(3 * time.Hour)})), []string{CINotStarted}},
		"failing: changes asked first":   {base(pr(PR{Number: 8, TestsSince: at(3 * time.Hour), ChangesAsked: at(ChangesNotFixedAfter + tick), Tests: TestsFailing})), []string{ChangesNotFixed}},

		// changes_not_fixed: 2 h.
		"changes: under":              {base(pr(PR{Number: 7, HeadPushed: at(3 * time.Hour), ChangesAsked: at(ChangesNotFixedAfter - tick), Tests: TestsPassing, Needs: NeedsReviewer})), none},
		"changes: over":               {base(pr(PR{Number: 7, HeadPushed: at(3 * time.Hour), ChangesAsked: at(ChangesNotFixedAfter + tick), Tests: TestsPassing, Needs: NeedsReviewer})), []string{ChangesNotFixed}},
		"changes: unchecked outsider": {base(pr(PR{Number: 7, HeadPushed: at(3 * time.Hour), ChangesAsked: at(ChangesNotFixedAfter + tick), ChangesUnchecked: true, Tests: TestsPassing, Needs: NeedsReviewer})), []string{ChangesUnchecked}},
		"changes: cleared by a new push": {base(pr(PR{Number: 7, HeadPushed: at(10 * time.Minute), ChangesAsked: at(ChangesNotFixedAfter + tick), Tests: TestsRunning, Needs: NeedsReviewer})),
			none},

		// #401: changes asked on the head come before "could be merged".
		"changes on the head of an allowed one: under":  {base(pr(PR{Number: 9, MergeAllowed: true, AllowedSince: at(5 * time.Hour), HeadPushed: at(6 * time.Hour), ChangesAsked: at(ChangesNotFixedAfter - tick), Tests: TestsPassing, Needs: NeedsNothing})), none},
		"changes on the head of an allowed one: over":   {base(pr(PR{Number: 9, MergeAllowed: true, AllowedSince: at(5 * time.Hour), HeadPushed: at(6 * time.Hour), ChangesAsked: at(ChangesNotFixedAfter + tick), Tests: TestsPassing, Needs: NeedsNothing})), []string{ChangesNotFixed}},
		"changes on an older head of an allowed one":    {base(pr(PR{Number: 9, MergeAllowed: true, AllowedSince: at(ApprovedNotMergedAfter + tick), HeadPushed: at(time.Hour), ChangesAsked: at(3 * time.Hour), Tests: TestsPassing, Needs: NeedsNothing})), []string{ApprovedNotMerged}},
		"changes on the head of one waiting for review": {base(pr(PR{Number: 9, HeadPushed: at(6 * time.Hour), TestsSince: at(6 * time.Hour), ChangesAsked: at(ChangesNotFixedAfter + tick), Tests: TestsPassing, Needs: NeedsReviewer, Needed: 2})), []string{ChangesNotFixed}},

		// approved_not_merged: 30 min.
		"checks missing: under":            {base(pr(PR{Number: 9, Tests: TestsPassing, Needs: NeedsNothing, ChecksMissing: true, ChecksMissingSince: at(ChecksMissingAfter - tick), HeadPushed: at(time.Hour)})), none},
		"checks missing: over":             {base(pr(PR{Number: 9, Tests: TestsPassing, Needs: NeedsNothing, ChecksMissing: true, ChecksMissingSince: at(ChecksMissingAfter + tick), HeadPushed: at(time.Hour)})), []string{ChecksMissing}},
		"checks missing: draft":            {base(pr(PR{Number: 9, Draft: true, Tests: TestsPassing, Needs: NeedsNothing, ChecksMissing: true, ChecksMissingSince: at(ChecksMissingAfter + tick), HeadPushed: at(time.Hour)})), none},
		"checks missing: not flagged":      {base(pr(PR{Number: 9, Tests: TestsPassing, Needs: NeedsNothing, ChecksMissingSince: at(ChecksMissingAfter + tick), HeadPushed: at(time.Hour)})), none},
		"approved: under":                  {base(pr(PR{Number: 9, MergeAllowed: true, AllowedSince: at(ApprovedNotMergedAfter - tick)})), none},
		"approved: over":                   {base(pr(PR{Number: 9, MergeAllowed: true, AllowedSince: at(ApprovedNotMergedAfter + tick)})), []string{ApprovedNotMerged}},
		"approved: cleared once it merged": {base(func(*Facts) {}), none},
		"approved, others merge: under":    {base(pr(PR{Number: 9, MergeAllowed: true, OthersMerge: true, AllowedSince: at(ApprovedNotMergedAfter - tick)})), none},
		"approved, others merge: over":     {base(pr(PR{Number: 9, MergeAllowed: true, OthersMerge: true, AllowedSince: at(ApprovedNotMergedAfter + tick)})), []string{ApprovedNotMerged}},

		// merge_conflict: 30 min, before anything else about the pull request.
		"conflict: under": {base(pr(PR{Number: 14, HeadPushed: at(3 * time.Hour), Conflict: at(MergeConflictAfter - tick), Base: "main"})), none},
		"conflict: over":  {base(pr(PR{Number: 14, HeadPushed: at(3 * time.Hour), Conflict: at(MergeConflictAfter + tick), Base: "main"})), []string{MergeConflict}},
		"conflict: before could be merged": {base(pr(PR{Number: 14, MergeAllowed: true, AllowedSince: at(5 * time.Hour), HeadPushed: at(6 * time.Hour), Conflict: at(MergeConflictAfter + tick), Base: "main"})),
			[]string{MergeConflict}},
		"conflict: before changes asked": {base(pr(PR{Number: 14, HeadPushed: at(6 * time.Hour), ChangesAsked: at(5 * time.Hour), Conflict: at(MergeConflictAfter + tick), Base: "main", Needs: NeedsReviewer})),
			[]string{MergeConflict}},
		"held by a moved base: says the hold": {base(pr(PR{Number: 14, MergeAllowed: true, AllowedSince: at(5 * time.Hour), HoldWhy: "Main moved.", HoldFix: "Update this branch with main.", HoldSince: at(ApprovedNotMergedAfter + tick), HeadPushed: at(6 * time.Hour), Base: "main"})),
			[]string{ApprovedNotMerged}},
		"held by a moved base: counted from the hold": {base(pr(PR{Number: 14, MergeAllowed: true, AllowedSince: at(5 * time.Hour), HoldWhy: "Main moved.", HoldFix: "Update this branch with main.", HoldSince: at(ApprovedNotMergedAfter - tick), HeadPushed: at(6 * time.Hour), Base: "main"})),
			none},
		"conflict: under, could be merged": {base(pr(PR{Number: 14, MergeAllowed: true, AllowedSince: at(5 * time.Hour), HeadPushed: at(6 * time.Hour), Conflict: at(MergeConflictAfter - tick), Base: "main"})),
			[]string{ApprovedNotMerged}},
		"conflict: draft": {base(pr(PR{Number: 14, Draft: true, HeadPushed: at(3 * time.Hour), Conflict: at(2 * time.Hour), Base: "main"})), none},

		// claim_quiet: 30 min.
		"claim: under":           {base(func(f *Facts) { f.Claims = []Claim{{"#40", "o/builder-a", at(ClaimQuietAfter - tick)}} }), none},
		"claim: over":            {base(func(f *Facts) { f.Claims = []Claim{{"#40", "o/builder-a", at(ClaimQuietAfter + tick)}} }), []string{ClaimQuiet}},
		"claim: cleared by news": {base(func(f *Facts) { f.Claims = []Claim{{"#40", "o/builder-a", at(tick)}} }), none},

		// no_agent: 2 h with a task ready.
		"no agent: under":         {base(func(f *Facts) { f.Tasks, f.LastAsked = []Task{{Ref: "#1", Ready: true}}, at(NoAgentAfter-tick) }), none},
		"no agent: over":          {base(func(f *Facts) { f.Tasks, f.LastAsked = []Task{{Ref: "#1", Ready: true}}, at(NoAgentAfter+tick) }), []string{NoAgent}},
		"no agent: no task ready": {base(func(f *Facts) { f.Tasks, f.LastAsked = []Task{{Ref: "#1"}}, at(NoAgentAfter+tick) }), none},
		"no agent: from when Mergepace started watching": {base(func(f *Facts) {
			f.Tasks, f.LastAsked, f.WatchedSince = []Task{{Ref: "#1", Ready: true}}, time.Time{}, at(NoAgentAfter+tick)
		}), []string{NoAgent}},
		"no agent: nothing known": {base(func(f *Facts) { f.Tasks, f.LastAsked = []Task{{Ref: "#1", Ready: true}}, time.Time{} }), none},
		// The first task after quiet days counts from when it was written,
		// not from the last request and merge days before it.
		"quiet days, then a task: just written":      {quietThen(NoAgentAfter - tick), none},
		"quiet days, then a task: no agent since":    {quietThen(NoAgentAfter + tick), []string{NoAgent}},
		"quiet days, then a task: under for a merge": {quietThen(NoMergesAfter - tick), []string{NoAgent}},
		"quiet days, then a task: no merge since":    {quietThen(NoMergesAfter + tick), []string{NoAgent, NoMerges}},
		"no agent: an old task, asked for since": {base(func(f *Facts) {
			f.Tasks, f.LastAsked, f.ReadySince = []Task{{Ref: "#1", Ready: true}}, at(NoAgentAfter-tick), at(50*time.Hour)
		}), none},
		"no agent: nothing known but the task": {base(func(f *Facts) {
			f.Tasks, f.LastAsked, f.ReadySince = []Task{{Ref: "#1", Ready: true}}, time.Time{}, at(50*time.Hour)
		}), none},

		// waiting_done: as soon as everything waited for is done.
		"waiting: one still open": {base(func(f *Facts) {
			f.Tasks = []Task{{Ref: "#44", After: []Dep{{"#43", true, at(time.Hour)}, {"#45", false, time.Time{}}}}}
		}), none},
		"waiting: all done": {base(func(f *Facts) {
			f.Tasks = []Task{{Ref: "#44", After: []Dep{{"#43", true, at(time.Hour)}, {"#45", true, at(2 * time.Hour)}}}}
		}), []string{WaitingDone}},
		"waiting: done, not known when": {base(func(f *Facts) { f.Tasks = []Task{{Ref: "#44", After: []Dep{{"#43", true, time.Time{}}}}} }),
			[]string{WaitingDone}},
		"waiting: cleared once ready": {base(func(f *Facts) {
			f.Tasks = []Task{{Ref: "#44", Ready: true, After: []Dep{{"#43", true, at(time.Hour)}}}}
		}), none},

		// main_red: 10 min.
		"main: under":                    {base(func(f *Facts) { f.MainTests, f.MainTestsSince = TestsFailing, at(MainRedAfter-tick) }), none},
		"main: over":                     {base(func(f *Facts) { f.MainTests, f.MainTestsSince = TestsFailing, at(MainRedAfter+tick) }), []string{MainRed}},
		"main: 21 min (1 Nov 2026)":      {base(func(f *Facts) { f.MainTests, f.MainTestsSince = TestsFailing, at(21*time.Minute) }), []string{MainRed}},
		"main: cleared when green again": {base(func(f *Facts) { f.MainTests, f.MainTestsSince = TestsPassing, at(tick) }), none},

		// no_merges: 6 h with a task ready.
		"merges: under": {base(func(f *Facts) {
			f.Tasks = []Task{{Ref: "#1", Ready: true}}
			f.Events = []events.Event{{At: at(NoMergesAfter - tick), Kind: events.PRMerged}, {At: at(tick), Kind: events.CIPassed}}
		}), none},
		"merges: over": {base(func(f *Facts) {
			f.Tasks = []Task{{Ref: "#1", Ready: true}}
			f.Events = []events.Event{{At: at(tick), Kind: events.CIPassed}, {At: at(NoMergesAfter + tick), Kind: events.PRMerged}, {At: at(9 * time.Hour), Kind: events.PRMerged}}
		}), []string{NoMerges}},
		"merges: no merge among the events, oldest is over": {base(func(f *Facts) {
			f.Tasks = []Task{{Ref: "#1", Ready: true}}
			f.Events = []events.Event{{At: at(tick), Kind: events.CIPassed}, {At: at(NoMergesAfter + tick), Kind: events.ClaimGranted}}
		}), []string{NoMerges}},
		"merges: no events, watched for less": {base(func(f *Facts) {
			f.Tasks, f.Events, f.WatchedSince = []Task{{Ref: "#1", Ready: true}}, nil, at(NoMergesAfter-tick)
		}), none},
		"merges: no events, watched for longer": {base(func(f *Facts) {
			f.Tasks, f.Events, f.WatchedSince = []Task{{Ref: "#1", Ready: true}}, nil, at(NoMergesAfter+tick)
		}), []string{NoMerges}},
		"merges: cleared by a merge": {base(func(f *Facts) {
			f.Tasks = []Task{{Ref: "#1", Ready: true}}
			f.Events = append([]events.Event{{At: at(NoMergesAfter + tick), Kind: events.ClaimGranted}}, recent...)
		}), none},
		"merges: nothing ready": {base(func(f *Facts) { f.Events = []events.Event{{At: at(9 * time.Hour), Kind: events.PRMerged}} }), none},
	}
	for name, c := range cases {
		got := Find(c.f)
		if k := kindsOf(got); !slices.Equal(k, c.want) {
			t.Errorf("%s: got %q, want %q", name, k, c.want)
		}
		for _, it := range got {
			if it.Why == "" || it.Fix == "" || it.Since.IsZero() {
				t.Errorf("%s: incomplete item %+v", name, it)
			}
		}
	}
}

// The words of each item.
func TestFindWords(t *testing.T) {
	f := Facts{
		Now:            now,
		Host:           "Forge",
		MainTests:      TestsFailing,
		MainTestsSince: at(40 * time.Minute),
		Events:         []events.Event{{At: at(7 * time.Hour), Kind: events.PRMerged}},
		LastAsked:      at(3 * time.Hour),
		PRs: []PR{
			{Number: 12, HeadPushed: at(3 * time.Hour), Tests: TestsPassing, TestsSince: at(time.Hour + 20*time.Minute), Needs: NeedsReviewer, ReviewerOn: true},
			{Number: 13, HeadPushed: at(5 * time.Hour), Tests: TestsPassing, TestsSince: at(5 * time.Hour), Needs: NeedsPeople, Needed: 2, Approvals: 1},
			{Number: 7, HeadPushed: at(4 * time.Hour), ChangesAsked: at(2*time.Hour + 10*time.Minute)},
			{Number: 9, MergeAllowed: true, AllowedSince: at(45 * time.Minute)},
		},
		Claims: []Claim{{"#40", "o/builder-a", at(35 * time.Minute)}},
		Tasks: []Task{
			{Ref: "#1", Ready: true}, {Ref: "#2", Ready: true},
			{Ref: "#44", After: []Dep{{"#43", true, at(50 * time.Minute)}, {"#41", true, at(2 * time.Hour)}}},
		},
	}
	want := []Item{
		{MainRed, "main", at(40 * time.Minute), "Tests have been failing on main for 40 min.", "Fix main first: until its tests pass, merges wait for the fix. Agents keep working.", false, "", nil, "", "", "", false},
		{NoMerges, "", at(7 * time.Hour), "2 tasks are ready, and nothing has merged for 7 h.", "Look at the other items under Needs you: nothing merges until they are done.", false, "", nil, "", "", "", false},
		{ReviewWaiting, "PR #13", at(5 * time.Hour), "Tests passed on PR #13 5 h ago, and it still needs 2 people's approvals (1 so far).", "Start the reviewer, or check it's running.", false, "", nil, "", "", "", false},
		{NoAgent, "", at(3 * time.Hour), "2 tasks are ready, and no agent has asked for work for 3 h.", "Check that your builders are scheduled or that Mergepace can start them.", false, "", nil, "", "", "", false},
		{ChangesNotFixed, "PR #7", at(2*time.Hour + 10*time.Minute), "Changes were asked on PR #7 2 h 10 min ago, and nothing has been pushed since.", "Start a builder; it fixes requested changes first.", false, "", nil, "", "", "", false},
		{ReviewWaiting, "PR #12", at(time.Hour + 20*time.Minute), "Tests passed on PR #12 1 h 20 min ago, and it still needs a reviewer agent's approval (0 so far).", "Start the reviewer, or check it's running.", false, "", nil, "", "", "", false},
		{WaitingDone, "#44", at(50 * time.Minute), "#44 waits for #43 and #41, which are done, but it isn't ready to hand out.", "Add the task label: it was left off when the issue was written.", false, "", nil, "", "", "", false},
		{ApprovedNotMerged, "PR #9", at(45 * time.Minute), "PR #9 could be merged 45 min ago and still isn't.", "Merge it, or tell the reviewer to merge after approving. If the agent's own tool refused the merge command, check on Merging, under “Who merges”, that Mergepace merges, and that the Forge App has Contents and Pull requests: Read and write, or merge it yourself.", false, "", nil, "", "", "", false},
		{ClaimQuiet, "#40", at(35 * time.Minute), "#40 is held by o/builder-a, which is quiet for 35 min.", "The agent may have stopped; the task goes back on the list by itself when its time runs out, and another agent can take it.", false, "", nil, "", "", "", false},
	}
	got := Find(f)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got:")
		for _, it := range got {
			t.Errorf("  %+v", it)
		}
	}
	// Main comes first even when something else is stuck longer.
	if got[0].Kind != MainRed {
		t.Errorf("first is %s", got[0].Kind)
	}
}

// One task waiting for one done item: singular words.
func TestFindWaitingOne(t *testing.T) {
	got := Find(Facts{Now: now, Tasks: []Task{{Ref: "#44", After: []Dep{{"#43", true, at(time.Hour)}}}}, Events: recent, LastAsked: now})
	if len(got) != 1 || got[0].Why != "#44 waits for #43, which is done, but it isn't ready to hand out." {
		t.Errorf("%+v", got)
	}
	got = Find(Facts{Now: now, Tasks: []Task{{Ref: "#1", Ready: true}}, LastAsked: at(3 * time.Hour), Events: recent})
	if len(got) != 1 || got[0].Why != "1 task is ready, and no agent has asked for work for 3 h." {
		t.Errorf("%+v", got)
	}
	got = Find(Facts{Now: now, Tasks: []Task{{Ref: "#1", Ready: true}}, LastAsked: at(50 * time.Hour), ReadySince: at(3 * time.Hour), Events: recent})
	if len(got) != 1 || got[0].Why != "1 task is ready, and no agent has asked for work for 3 h." || !got[0].Since.Equal(at(3*time.Hour)) {
		t.Errorf("a task written 3 h ago: %+v", got)
	}
}

// At most MaxItems, the longest stuck kept.
func TestFindBounded(t *testing.T) {
	f := Facts{Now: now, Events: recent, LastAsked: now}
	for i := range MaxItems + 20 {
		f.Claims = append(f.Claims, Claim{fmt.Sprintf("#%d", i), "a", at(time.Hour + time.Duration(i)*time.Minute)})
	}
	got := Find(f)
	if len(got) != MaxItems {
		t.Fatalf("%d items", len(got))
	}
	if got[0].Ref != fmt.Sprintf("#%d", MaxItems+19) || got[MaxItems-1].Ref != "#20" {
		t.Errorf("kept %s … %s", got[0].Ref, got[MaxItems-1].Ref)
	}
}

// A time in the future (another clock) isn't stuck.
func TestFindFutureTimes(t *testing.T) {
	f := Facts{Now: now, Events: recent, LastAsked: now,
		Claims:    []Claim{{"#1", "a", now.Add(time.Hour)}},
		MainTests: TestsFailing, MainTestsSince: now.Add(time.Hour)}
	if got := Find(f); len(got) != 0 {
		t.Errorf("%+v", got)
	}
}

func TestDuration(t *testing.T) {
	for d, want := range map[time.Duration]string{
		-time.Minute:                   "0 min",
		30 * time.Second:               "0 min",
		45 * time.Minute:               "45 min",
		time.Hour:                      "1 h",
		time.Hour + 20*time.Minute:     "1 h 20 min",
		47*time.Hour + 59*time.Minute:  "47 h 59 min",
		48 * time.Hour:                 "2 days",
		3*24*time.Hour + 4*time.Hour:   "3 days",
		3*24*time.Hour + 4*time.Minute: "3 days",
	} {
		if got := Duration(d); got != want {
			t.Errorf("Duration(%v) = %q, want %q", d, got, want)
		}
	}
}

// #1574: while paused, everything that waits only for the pause is one item,
// with the pull requests it holds and which pause to resume, never launchers,
// settings or the app's permissions. What waits for something else keeps its
// own item.
func TestFindWhilePaused(t *testing.T) {
	t.Parallel()
	hold := HeldReason{Why: "Everything is paused in acme/app by octo.", Since: at(time.Hour), Code: string(dispatch.HoldPaused)}
	mergeable := func(n int, since time.Duration) PR {
		return PR{Number: n, HeadPushed: at(5 * time.Hour), Tests: TestsPassing, TestsSince: at(5 * time.Hour), Needs: NeedsNothing,
			MergeAllowed: true, AllowedSince: at(since)}
	}
	asked := PR{Number: 7, HeadPushed: at(5 * time.Hour), ChangesAsked: at(4 * time.Hour), Tests: TestsPassing, TestsSince: at(5 * time.Hour)}
	refused := mergeable(8, time.Hour)
	refused.MergeFailed = at(time.Hour)
	for _, c := range []struct {
		name, paused string
		prs          []PR
		held         []HeldReason
		want         Item
		own          []string // the refs that keep their own item
	}{
		{"everything", PauseAll, []PR{notStarted(time.Hour), mergeable(15, 2*time.Hour), mergeable(16, 3*time.Hour), asked, refused}, []HeldReason{hold},
			Item{Refs: []string{"PR #16", "PR #15", "PR #12"}, Fix: ResumeFix,
				Why: "Everything is paused, so 3 pull requests wait, the oldest for 3 h. New work waits too."}, []string{"PR #7", "PR #8"}},
		{"only starts", PauseStarts, []PR{notStarted(time.Hour), mergeable(15, 2*time.Hour)}, nil,
			Item{Refs: []string{"PR #12"}, Fix: ResumeStartsFix, Why: "Starting agents is paused, so 1 pull request waits, the oldest for 1 h."}, []string{"PR #15"}},
		{"no pull request", PauseAll, nil, []HeldReason{hold}, Item{Fix: ResumeFix, Why: "Everything is paused, so no agent starts new work."}, nil},
	} {
		got := Find(Facts{Now: now, Host: "Forge", Repo: "acme/app", Events: recent, LastAsked: now, Starting: true, Paused: c.paused, PRs: c.prs, Held: c.held})
		var own []string
		n := 0
		for _, it := range got {
			if it.Kind != PausedWork {
				own = append(own, it.Ref)
				continue
			}
			n++
			if it.Ref != "acme/app" || it.Fix != c.want.Fix || it.Why != c.want.Why || !slices.Equal(it.Refs, c.want.Refs) {
				t.Errorf("%s: %+v, want %+v", c.name, it, c.want)
			}
		}
		slices.Sort(own)
		if n != 1 || !slices.Equal(own, c.own) {
			t.Errorf("%s: %d paused items and own items %q, want 1 and %q", c.name, n, own, c.own)
		}
	}
	if got := Find(Facts{Now: now, Host: "Forge", Repo: "acme/app", Events: recent, LastAsked: now, Starting: true, Paused: PauseAll}); len(got) != 0 {
		t.Errorf("a pause that holds nothing: %+v", got)
	}
}

// #1622: an allowed pull request Mergepace doesn't merge itself says so,
// with one next action.
func TestOthersMergeWords(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 12, 20, 0, 0, 0, time.UTC)
	got := Find(Facts{Now: now, Host: "Forge", Repo: "acme/app", LastAsked: now,
		PRs: []PR{{Number: 9, MergeAllowed: true, OthersMerge: true, AllowedSince: now.Add(-45 * time.Minute)}}})
	want := []Item{{Kind: ApprovedNotMerged, Ref: "PR #9", Since: now.Add(-45 * time.Minute),
		Why: "PR #9 could be merged 45 min ago and still isn't. Mergepace doesn't merge it itself, so the agent or a person with write access has to.",
		Fix: "Merge it on Forge."}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

// #3646: an open pull request whose task was done by a merged one shows as
// task_done_elsewhere with the fix line; incomplete facts show nothing.
func TestFindTaskDoneElsewhere(t *testing.T) {
	t.Parallel()
	f := Facts{Now: now, Repo: "acme/app", Done: []DoneElsewhere{
		{PR: 2688, Issue: 155, By: 2682, Since: at(time.Hour)},
		{PR: 9, Issue: 1, By: 2, Since: time.Time{}},
		{PR: 10, Issue: 0, By: 2, Since: at(time.Hour)},
	}}
	var got []Item
	for _, i := range Find(f) {
		if i.Kind == TaskDoneElsewhere {
			got = append(got, i)
		}
	}
	if len(got) != 1 {
		t.Fatalf("items %+v, want one task_done_elsewhere", got)
	}
	if i := got[0]; i.Ref != "PR #2688" || !strings.HasPrefix(i.Why, "Not needed: #2682 already did its task #155.") || !strings.HasPrefix(i.Fix, "Close #2688. If it adds something, ") {
		t.Errorf("item %+v, want PR #2688 with the fix line", i)
	}
}

// #2480: a person's pull request with passing tests that holds files tasks
// wait for is a pull_blocks_tasks item naming the tasks and the fix, the
// longest waiting first; one with no tasks or no time isn't listed.
func TestPullBlocksTasksItems(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	f := Facts{Now: at, Blocking: []PullBlocks{
		{PR: 9, Tasks: []string{"#5"}, Since: at.Add(-time.Hour)},
		{PR: 8, Tasks: []string{"#3", "#4"}, Since: at.Add(-3 * time.Hour)},
		{PR: 7, Since: at.Add(-time.Hour)},
		{PR: 6, Tasks: []string{"#2"}},
	}}
	var got []Item
	for _, it := range Find(f) {
		if it.Kind == PullBlocksTasks {
			got = append(got, it)
		}
	}
	if len(got) != 2 || got[0].Ref != "PR #8" || got[1].Ref != "PR #9" {
		t.Fatalf("items %+v, want PR #8 then PR #9", got)
	}
	if got[0].Why != "PR #8 (green CI) holds files that tasks #3 and #4 wait on." ||
		got[0].Fix != "Review or merge PR #8, or close it to free its files." {
		t.Errorf("item %+v, want the why and fix in plain words", got[0])
	}
	if got[1].Why != "PR #9 (green CI) holds files that task #5 waits on." {
		t.Errorf("why %q, want the singular", got[1].Why)
	}
}

// Items saved before the Agents tab carry the old " Agents: " marker: their
// link is still read (#3902).
func TestSplitLinksReadsOldAgentsMarker(t *testing.T) {
	t.Parallel()
	for marker, page := range map[string]string{
		" Team: ":   "/r/acme/app/agents?open=connections",
		" Agents: ": "/r/acme/app/agents",
	} {
		it := Item{Kind: Held, Fix: "Do this." + marker + page + " Rules: /r/acme/app/rules"}
		if it.AgentsPage() != page || it.PageFix() != "Do this." || it.RulesPage() != "/r/acme/app/rules" {
			t.Errorf("marker %q: page %q, fix %q, rules %q", marker, it.AgentsPage(), it.PageFix(), it.RulesPage())
		}
	}
}

// An agent's draft with no news for a claim's length shows as
// abandoned_draft, with the fix that its task is handed out again (#4285).
func TestFindAbandonedDraft(t *testing.T) {
	f := Facts{Now: now, Events: recent, LastAsked: at(tick), MainTests: TestsPassing, PRs: []PR{
		{Number: 21, Draft: true, AbandonedSince: at(3 * time.Hour)},
		{Number: 22, Draft: true},
	}}
	items := Find(f)
	if len(items) != 1 {
		t.Fatalf("items = %+v, want one", items)
	}
	it := items[0]
	if it.Kind != AbandonedDraft || it.Ref != "PR #21" || !strings.Contains(it.Fix, "Mergepace starts a builder to continue") {
		t.Errorf("item = %+v", it)
	}
}

// A task that waits only for open issues that aren't tasks is a
// waiting_not_task item with one fix (#4394), the longest waiting first.
func TestNotTaskItems(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	f := Facts{Now: now, NotTask: []NotTaskWait{
		{Ref: "#363", On: []string{"#360", "#356"}, Since: now.Add(-time.Hour)},
		{Ref: "#355", On: []string{"#352"}, Since: now.Add(-3 * time.Hour)},
		{Ref: "#7", On: []string{"#6"}},
	}}
	got := notTaskItems(f)
	if len(got) != 2 || got[0].Ref != "#355" || got[1].Ref != "#363" || got[0].Kind != WaitingNotTask {
		t.Fatalf("items %+v, want #355 then #363 as waiting_not_task", got)
	}
	if got[0].Why != "#355 waits for #352, which isn't a task for agents." || got[0].Fix != "Do #352, make it a task, or remove it from the After: line." {
		t.Fatalf("item %+v", got[0])
	}
	if !strings.Contains(got[1].Why, "#360 and #356, which aren't tasks") {
		t.Fatalf("item %+v, want both refs", got[1])
	}
	found := 0
	for _, it := range Find(f) {
		if it.Kind == WaitingNotTask {
			found++
		}
	}
	if found != 2 {
		t.Fatalf("Find listed %d items, want 2", found)
	}
}

// #4359: an open issue a merged pull request closed shows as
// issue_done_elsewhere with the fix line; incomplete facts show nothing.
func TestFindIssueDoneElsewhere(t *testing.T) {
	t.Parallel()
	f := Facts{Now: now, Repo: "acme/app", IssuesDone: []IssueDone{
		{Issue: 4324, By: 4341, Since: at(time.Hour)},
		{Issue: 9, By: 2, Since: time.Time{}},
		{Issue: 0, By: 2, Since: at(time.Hour)},
	}}
	var got []Item
	for _, i := range Find(f) {
		if i.Kind == IssueDoneElsewhere {
			got = append(got, i)
		}
	}
	if len(got) != 1 {
		t.Fatalf("items %+v, want one issue_done_elsewhere", got)
	}
	if i := got[0]; i.Ref != "#4324" || i.Fix != "Close #4324: #4341 already fixed it." || i.Why != "#4324 is still open, but #4341 already fixed it and merged." {
		t.Errorf("item %+v, want #4324 with the fix line", i)
	}
}

// #4738: a pull request whose failing tests all fail on main too shows
// "Waits for main to be fixed" where its failing CI would show, with
// nothing for a person to do; without the hold it is failing_not_fixed
// again.
func TestFindWaitsForMain(t *testing.T) {
	t.Parallel()
	if heldWaitsForMain != string(dispatch.HeldWaitsForMain) {
		t.Fatalf("stuck reads %q, the dispatcher holds with %q", heldWaitsForMain, dispatch.HeldWaitsForMain)
	}
	why := dispatch.WaitsForMainWhy(42)
	p := PR{Number: 42, HeadPushed: at(5 * time.Hour), TestsSince: at(5 * time.Hour), Tests: TestsFailing}
	f := Facts{Now: now, Repo: "acme/app", PRs: []PR{p},
		Held: []HeldReason{{Why: why, Since: at(time.Hour), Code: string(dispatch.HeldWaitsForMain), PR: "#42"}}}
	got := Find(f)
	if len(got) != 1 {
		t.Fatalf("items %+v, want only the waits-for-main item", got)
	}
	if i := got[0]; i.Ref != "PR #42" || i.Why != why || !strings.HasPrefix(i.Why, "Waits for main to be fixed") || !strings.HasPrefix(i.Fix, "Nothing to do for #42") {
		t.Errorf("item %+v, want PR #42 waiting for main to be fixed", i)
	}
	if fix := HeldFix(f.Held[0], now); fix != waitsForMainFix("#42") {
		t.Errorf("banner fix %q", fix)
	}
	f.Held = nil
	if got := Find(f); len(got) != 1 || got[0].Kind != FailingNotFixed {
		t.Errorf("without the hold: items %+v, want failing_not_fixed", got)
	}
}

// #84: CI that didn't finish shows as ci_stopped about the CI, not the
// tests, and says Mergepace runs it again once only while that is true.
func TestNotFinishedItem(t *testing.T) {
	p := PR{Number: 8, HeadPushed: at(3 * time.Hour), TestsSince: at(45 * time.Minute), Tests: TestsFailing, NotFinished: true}
	f := Facts{Now: now, Events: recent, LastAsked: at(tick), MainTests: TestsPassing, MainTestsSince: at(10 * time.Hour), RerunStoppedOn: true, PRs: []PR{p}}
	got := Find(f)
	if len(got) != 1 || got[0].Kind != CIStopped || !strings.Contains(got[0].Why, "no test failed") || !strings.Contains(got[0].Why, "Mergepace runs it again once.") {
		t.Fatalf("first: %+v", got)
	}
	f.PRs[0].RerunDone = true // re-run already, and it didn't finish again
	got = Find(f)
	if len(got) != 1 || got[0].Kind != CIStopped || !strings.HasSuffix(got[0].Why, "Run it again.") {
		t.Fatalf("second: %+v", got)
	}
	f.PRs[0].NotFinished = false
	if got := Find(f); len(got) != 1 || got[0].Kind != FailingNotFixed {
		t.Fatalf("a real failure: %+v, want failing_not_fixed", got)
	}
}
