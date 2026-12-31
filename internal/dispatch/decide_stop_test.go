package dispatch

import (
	"testing"
	"time"
)

func TestDecideStops(t *testing.T) {
	runDecideCases(t, []decideCase{
		{
			name: "nothing to do",
			edit: func(f *Facts) {},
			want: want{none: true},
		},

		// Stop conditions.
		{
			name: "paused starts nothing",
			edit: func(f *Facts) {
				f.Paused = true
				f.MainRed = true
				f.FreeTask = true
			},
			want: want{held: []string{"paused for acme/app"}},
		},
		{
			name: "budget used up starts nothing, not even a fixer",
			edit: func(f *Facts) {
				f.StartsToday = 24
				f.MainRed = true
			},
			want: want{held: []string{"All 24 agent starts of the last 24 hours are used."}},
		},
		{
			name: "budget of zero starts nothing",
			edit: func(f *Facts) {
				f.Budget = 0
				f.StartsToday = 0
				f.FreeTask = true
			},
			want: want{held: []string{"daily start budget is 0"}},
		},
		{
			name: "last start of the budget is used by the first rule only",
			edit: func(f *Facts) {
				f.StartsToday = 23
				f.WaitingReview = []PRHead{{PR: 7, Head: "aaa"}}
				f.ReadyToMerge = []PRHead{{PR: 8, Head: "bbb"}}
			},
			want: want{rules: []Rule{RuleReview}, held: []string{"All 24 agent starts of the last 24 hours are used."}},
		},
		{
			name: "main red starts the fixer first, then reviewers and builders by the usual rules, but no merger (#3939)",
			edit: func(f *Facts) {
				f.MainRed = true
				f.FreeTask = true
				f.WaitingReview = []PRHead{{PR: 7, Head: "aaa"}}
				f.ReadyToMerge = []PRHead{{PR: 8, Head: "bbb"}}
				f.ChangesRequested = []ChangeRequest{{PR: 9, ReviewID: "r1", Task: "#3"}}
			},
			want: want{rules: []Rule{RuleFixMain, RuleReview, RuleChanges}, held: []string{"Main is broken: merges wait for the fix. Agents keep working."}},
		},
		{
			name: "main red only because CI lost its runner starts no fixer and says to re-run (#957)",
			edit: func(f *Facts) {
				f.MainRed = true
				f.MainRunnerLost = "https://ci.example/acme/app/runs/42"
				f.FreeTask = true
				f.WaitingReview = []PRHead{{PR: 7, Head: "aaa"}}
			},
			want: want{rules: []Rule{RuleReview, RuleNewWork}, held: []string{"CI on main lost its runner: re-run the run (https://ci.example/acme/app/runs/42). Merges wait until then; agents keep working."}, notHeld: []string{"Main is broken", "fixer"}},
		},
		{
			name: "main red with CI running on a newer commit starts no fixer yet (#1482)",
			edit: func(f *Facts) {
				f.MainRed = true
				f.MainCIRunning = true
			},
			want: want{held: []string{"CI is still running on main", "Main is broken"}},
		},
		{
			name: "main red with CI running on a newer commit still reviews the fix-main pull request (#1482)",
			edit: func(f *Facts) {
				f.MainRed = true
				f.MainCIRunning = true
				f.FixMainHeld = true
				f.WaitingReview = []PRHead{{PR: 12, Head: "fff", FixMain: true}}
			},
			want: want{rules: []Rule{RuleReview}},
		},
		{
			name: "main red with a lost runner still reviews the fix-main pull request (#957)",
			edit: func(f *Facts) {
				f.MainRed = true
				f.MainRunnerLost = "run 42"
				f.FixMainHeld = true
				f.WaitingReview = []PRHead{{PR: 12, Head: "fff", FixMain: true}}
			},
			want: want{rules: []Rule{RuleReview}, held: []string{"re-run the run (run 42)"}},
		},
		{
			name: "main red still reviews the fix-main pull request first (#693); other fixes go on but no merger, and no builder for main's failure (#3939, #4738)",
			edit: func(f *Facts) {
				f.MainRed = true
				f.FixMainHeld = true
				f.FreeTask = true
				f.WaitingReview = []PRHead{{PR: 7, Head: "aaa", WaitingSince: ago(time.Hour)}, {PR: 12, Head: "fff", FixMain: true, WaitingSince: ago(time.Minute)}}
				f.ReadyToMerge = []PRHead{{PR: 8, Head: "bbb"}}
				f.ChangesRequested = []ChangeRequest{{PR: 9, ReviewID: "r1", Task: "#3"}}
				f.MainFailed = mainsTestA
				f.CIFailing = []CIFailure{{PR: 10, Head: "ccc", Task: "#4", Failed: mainsTestA}}
			},
			want: want{rules: []Rule{RuleReview, RuleChanges}, held: []string{"Waits for main to be fixed", "Main is broken"}},
		},
		{
			name: "main red merges the fix-main pull request when it is ready (#693)",
			edit: func(f *Facts) {
				f.MainRed = true
				f.FixMainHeld = true
				f.ReadyToMerge = []PRHead{{PR: 8, Head: "bbb"}, {PR: 12, Head: "fff", FixMain: true}}
			},
			want: want{rules: []Rule{RuleMerge}, held: []string{"Main is broken"}},
		},
		{
			name: "main red with only other pull requests waiting starts their reviewer but no merger (#3939)",
			edit: func(f *Facts) {
				f.MainRed = true
				f.FixMainHeld = true
				f.WaitingReview = []PRHead{{PR: 7, Head: "aaa"}}
				f.ReadyToMerge = []PRHead{{PR: 8, Head: "bbb"}}
			},
			want: want{rules: []Rule{RuleReview}, held: []string{"Main is broken"}},
		},
		{
			name: "main red: the fix-main pull request whose task is still claimed gets no reviewer",
			edit: func(f *Facts) {
				f.MainRed = true
				f.FixMainHeld = true
				f.WaitingReview = []PRHead{{PR: 7, Head: "aaa"}, {PR: 12, Head: "fff", FixMain: true, TaskHeld: true}}
			},
			want: want{rules: []Rule{RuleReview}, held: []string{"#12's task is still claimed", "Main is broken"}},
		},
		{
			name: "no reviewer connection starts no reviewer and says so",
			edit: func(f *Facts) {
				f.Launchers = map[Role]int{RoleBuilder: 1}
				f.WaitingReview = []PRHead{{PR: 7, Head: "aaa"}}
			},
			want: want{held: []string{"No reviewer can be started for acme/app"}},
		},
		{
			name: "no reviewer connection names each connection and its state, without error text",
			edit: func(f *Facts) {
				f.Launchers = map[Role]int{RoleBuilder: 1}
				f.Down = map[Role][]string{RoleReviewer: {"Reviewer (strong) is failing since 10:12 UTC", "Reviewer is paused"}}
				f.WaitingReview = []PRHead{{PR: 7, Head: "aaa"}}
			},
			want: want{held: []string{"No reviewer can be started for acme/app: Reviewer (strong) is failing since 10:12 UTC; Reviewer is paused. Resume or fix one on the Agents page."}},
		},
		{
			name: "no reviewer connection: a reason with its own next step gets no generic one (#2016)",
			edit: func(f *Facts) {
				f.Launchers = map[Role]int{RoleBuilder: 1}
				f.Down = map[Role][]string{RoleReviewer: {"Reviewer is " + SameAccountWhy}}
				f.WaitingReview = []PRHead{{PR: 7, Head: "aaa"}}
			},
			want: want{held: []string{"No reviewer can be started for acme/app: Reviewer is " + SameAccountWhy + "."}, notHeld: []string{"Resume or fix one"}},
		},
		{
			name: "no reviewer connection: one reason without its own next step keeps the generic one",
			edit: func(f *Facts) {
				f.Launchers = map[Role]int{RoleBuilder: 1}
				f.Down = map[Role][]string{RoleReviewer: {"Reviewer is " + SameAccountWhy, "Reviewer (strong) is paused"}}
				f.WaitingReview = []PRHead{{PR: 7, Head: "aaa"}}
			},
			want: want{held: []string{"Reviewer (strong) is paused. Resume or fix one on the Agents page."}},
		},
		{
			name: "no reviewer connection: more than 5 are named five, then and N more",
			edit: func(f *Facts) {
				f.Launchers = map[Role]int{RoleBuilder: 1}
				f.Down = map[Role][]string{RoleReviewer: {"a is paused", "b is paused", "c is paused", "d is paused", "e is paused", "f is paused", "g is paused"}}
				f.WaitingReview = []PRHead{{PR: 7, Head: "aaa"}}
			},
			want: want{held: []string{"e is paused; and 2 more. Resume"}, notHeld: []string{"f is paused"}},
		},
		{
			name: "no builder connection starts no builder but still a reviewer",
			edit: func(f *Facts) {
				f.Launchers = map[Role]int{RoleReviewer: 1}
				f.WaitingReview = []PRHead{{PR: 7, Head: "aaa"}}
				f.ReadyToMerge = []PRHead{{PR: 8, Head: "bbb"}}
				f.FreeTask = true
			},
			want: want{rules: []Rule{RuleReview}, held: []string{"No builder can be started for acme/app"}},
		},
		{
			name: "nil connections start nothing",
			edit: func(f *Facts) {
				f.Launchers = nil
				f.MainRed = true
			},
			want: want{held: []string{"No builder can be started", "Main is broken"}},
		},
	})
}
