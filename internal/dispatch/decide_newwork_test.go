package dispatch

import (
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/pace"
)

func TestDecideNewWork(t *testing.T) {
	runDecideCases(t, []decideCase{
		// Rule 6: new work.
		{
			name: "free task under the pace target starts one builder",
			edit: func(f *Facts) {
				f.FreeTask = true
				f.ActiveAgents = 1
			},
			want: want{rules: []Rule{RuleNewWork}},
		},
		{
			name: "no free task starts nothing",
			edit: func(f *Facts) {
				f.ActiveAgents = 0
			},
			want: want{none: true},
		},
		{
			name: "pace target reached by active agents",
			edit: func(f *Facts) {
				f.FreeTask = true
				f.ActiveAgents = 2
			},
			want: want{held: []string{"Enough agents are working or starting (2, target 2)"}},
		},
		// #2379: a builder started for new work that is still on its way
		// and holds no claim will take a free task; no second builder is
		// started for the same task, even after a merge.
		{
			name: "one free task, a builder on its way: a merge starts no other",
			edit: func(f *Facts) {
				f.FreeTask, f.FreeTasks = true, 1
				f.PaceTarget = 5
				f.LastMerge = ago(30 * time.Second)
				f.Starts = []Start{{ID: "s-00000000b1", Role: RoleBuilder, Rule: RuleNewWork, At: ago(2 * time.Minute)}}
			},
			want: want{held: []string{"A builder already started for the free tasks hasn't taken one yet"}},
		},
		{
			name: "one free task, a builder called in without a claim yet: none other",
			edit: func(f *Facts) {
				f.FreeTask, f.FreeTasks = true, 1
				f.PaceTarget = 5
				f.LastMerge = ago(30 * time.Second)
				f.Starts = []Start{{ID: "s-00000000b1", Role: RoleBuilder, Rule: RuleNewWork, At: ago(2 * time.Minute), CalledIn: true, LastSeen: ago(time.Minute)}}
			},
			want: want{held: []string{"A builder already started for the free tasks hasn't taken one yet"}},
		},
		{
			name: "one free task, the builder on its way holds a claim: the next starts",
			edit: func(f *Facts) {
				f.FreeTask, f.FreeTasks = true, 1
				f.PaceTarget = 5
				f.ActiveAgents = 1
				f.LastMerge = ago(30 * time.Second)
				f.Starts = []Start{{ID: "s-00000000b1", Role: RoleBuilder, Rule: RuleNewWork, At: ago(2 * time.Minute), CalledIn: true, LastSeen: ago(time.Minute)}}
				f.Claiming = map[string]bool{"s-00000000b1": true}
			},
			want: want{rules: []Rule{RuleNewWork}},
		},
		{
			name: "two free tasks, one builder on its way: a merge starts the next",
			edit: func(f *Facts) {
				f.FreeTask, f.FreeTasks = true, 2
				f.PaceTarget = 5
				f.LastMerge = ago(30 * time.Second)
				f.Starts = []Start{{ID: "s-00000000b1", Role: RoleBuilder, Rule: RuleNewWork, At: ago(2 * time.Minute)}}
			},
			want: want{rules: []Rule{RuleNewWork}},
		},
		{
			name: "two free tasks needing a stronger agent than the one on its way: none other (#3981)",
			edit: func(f *Facts) {
				f.FreeTask, f.FreeTasks = true, 2
				f.FreeTiers = map[Tier]int{TierStrong: 1, TierStandard: 1}
				f.FreeTaskTier = TierStrong
				f.PaceTarget = 5
				f.LastMerge = ago(30 * time.Second)
				f.Starts = []Start{{ID: "s-00000000b1", Role: RoleBuilder, Rule: RuleNewWork, At: ago(2 * time.Minute)}}
			},
			want: want{held: []string{"A builder already started for the free tasks hasn't taken one yet"}},
		},
		{
			name: "only strong tasks free: the builder started is a strong one (#3981)",
			edit: func(f *Facts) {
				f.FreeTask, f.FreeTasks = true, 1
				f.FreeTiers = map[Tier]int{TierStrong: 1}
				f.FreeTaskTier = TierStrong
				f.LauncherTiers = map[Role]map[Tier]int{RoleBuilder: {TierLight: 1, TierStrong: 1}}
				f.PaceTarget = 5
				f.LastMerge = ago(30 * time.Second)
			},
			want: want{rules: []Rule{RuleNewWork}},
		},
		{
			name: "two free tasks, two builders on their way: none other",
			edit: func(f *Facts) {
				f.FreeTask, f.FreeTasks = true, 2
				f.PaceTarget = 5
				f.LastMerge = ago(30 * time.Second)
				f.Starts = []Start{
					{ID: "s-00000000b1", Role: RoleBuilder, Rule: RuleNewWork, At: ago(3 * time.Minute)},
					{ID: "s-00000000b2", Role: RoleBuilder, Rule: RuleNewWork, At: ago(2 * time.Minute), CalledIn: true, LastSeen: ago(time.Minute)},
				}
			},
			want: want{held: []string{"A builder already started for the free tasks hasn't taken one yet"}},
		},
		// #1474: a builder whose run stopped before its task was done
		// (out of credits) holds back neither the free task it left nor
		// the "one builder per merge" pace, though its last call was a
		// moment ago and an agent's pull request is open; the usual limits
		// and the tier still decide the one that takes over.
		{
			name: "a stopped run's task free, a pull request open, no merge since: another builder takes it over",
			edit: stoppedRun(nil),
			want: want{rules: []Rule{RuleNewWork}},
		},
		{
			name: "the same builder not stopped: one builder per merge, as before",
			edit: stoppedRun(func(f *Facts) { f.StoppedRuns = nil; f.Starts[0].LastSeen = ago(IdleGrace + time.Minute) }),
			want: want{held: []string{"A builder was already started since the last merge"}},
		},
		{
			name: "taking over keeps the pace target",
			edit: stoppedRun(func(f *Facts) { f.ActiveAgents = 5 }),
			want: want{held: []string{"Enough agents are working or starting (5, target 5)"}},
		},
		{
			name: "taking over keeps the starts a day",
			edit: stoppedRun(func(f *Facts) { f.Budget, f.StartsToday = 10, 10 }),
			want: want{held: []string{"All 10 agent starts of the last 24 hours are used"}},
		},
		{
			name: "taking over keeps the tier the task needs",
			edit: stoppedRun(func(f *Facts) {
				f.FreeTaskTier, f.FreeTiers = TierStrong, map[Tier]int{TierStrong: 1}
				f.LauncherTiers = map[Role]map[Tier]int{RoleBuilder: {TierStandard: 1}}
			}),
			want: want{held: []string{"the work needs a strong agent"}},
		},
		{
			name: "taking over once: a second builder isn't started for the same task",
			edit: stoppedRun(func(f *Facts) {
				f.Starts = append(f.Starts, Start{ID: "s-00000000b2", Role: RoleBuilder, Rule: RuleNewWork, At: ago(time.Minute)})
			}),
			want: want{held: []string{"A builder already started for the free tasks hasn't taken one yet"}},
		},
		// #2586: a builder that called in and holds no claim has ended
		// once it hasn't called for IdleGrace: it gave its claim back and
		// stopped, or never took a task. It no longer holds the free task
		// or counts as working, so the next builder starts.
		{
			name: "one free task, a builder that gave its claim back and stopped calling: the next starts",
			edit: func(f *Facts) {
				f.FreeTask, f.FreeTasks = true, 1
				f.PaceTarget = 5
				f.LastMerge = ago(30 * time.Second)
				f.Starts = []Start{{ID: "s-00000000b1", Role: RoleBuilder, Rule: RuleNewWork, At: ago(40 * time.Minute), CalledIn: true, LastSeen: ago(IdleGrace)}}
			},
			want: want{rules: []Rule{RuleNewWork}},
		},
		{
			name: "one free task, a builder that never took a task and stopped calling: the next starts",
			edit: func(f *Facts) {
				f.FreeTask, f.FreeTasks = true, 1
				f.PaceTarget = 5
				f.Starts = []Start{{ID: "s-00000000b1", Role: RoleBuilder, Rule: RuleNewWork, At: ago(8 * time.Minute), CalledIn: true, LastSeen: ago(IdleGrace + time.Minute)}}
			},
			want: want{rules: []Rule{RuleNewWork}},
		},
		{
			name: "one free task, a builder without a claim that called within IdleGrace: none other",
			edit: func(f *Facts) {
				f.FreeTask, f.FreeTasks = true, 1
				f.PaceTarget = 5
				f.LastMerge = ago(30 * time.Second)
				f.Starts = []Start{{ID: "s-00000000b1", Role: RoleBuilder, Rule: RuleNewWork, At: ago(40 * time.Minute), CalledIn: true, LastSeen: ago(IdleGrace - time.Second)}}
			},
			want: want{held: []string{"A builder already started for the free tasks hasn't taken one yet"}},
		},
		{
			name: "one free task, a builder fixing a pull request doesn't take it",
			edit: func(f *Facts) {
				f.FreeTask, f.FreeTasks = true, 1
				f.PaceTarget = 5
				f.LastMerge = ago(30 * time.Second)
				f.Starts = []Start{{ID: "s-00000000b1", Role: RoleBuilder, Rule: RuleChanges, PR: 7, At: ago(2 * time.Minute)}}
			},
			want: want{rules: []Rule{RuleNewWork}},
		},
		{
			name: "one free task, the builder on its way ended: the next starts",
			edit: func(f *Facts) {
				f.FreeTask, f.FreeTasks = true, 1
				f.PaceTarget = 5
				f.LastMerge = ago(30 * time.Second)
				f.Starts = []Start{{ID: "s-00000000b1", Role: RoleBuilder, Rule: RuleNewWork, At: ago(2 * time.Minute), CalledIn: true, LastSeen: ago(time.Minute), Ended: true}}
			},
			want: want{rules: []Rule{RuleNewWork}},
		},
		{
			name: "pending starts count toward the pace",
			edit: func(f *Facts) {
				f.FreeTask = true
				f.FreeTasks = 5 // more than the builders on their way: other holds decide
				f.ActiveAgents = 1
				// Started before the merge, so only the pace can hold it back.
				f.Starts = []Start{{Role: RoleBuilder, Rule: RuleNewWork, At: ago(2 * time.Minute)}}
				f.LastMerge = ago(90 * time.Second)
			},
			want: want{held: []string{"Enough agents are working or starting (2, target 2)"}},
		},
		{
			name: "a start that called in no longer counts as pending",
			edit: func(f *Facts) {
				f.FreeTask = true
				f.ActiveAgents = 1
				f.Starts = []Start{{Role: RoleBuilder, Rule: RuleNewWork, At: ago(2 * time.Hour), CalledIn: true, LastSeen: ago(2 * time.Hour)}}
			},
			want: want{rules: []Rule{RuleNewWork}},
		},
		{
			name: "a one-minute tick can't add a second builder before a merge",
			edit: func(f *Facts) {
				f.FreeTask = true
				f.FreeTasks = 2 // fewer than the gap to the target: one per merge
				f.PaceTarget = 5
				f.ActiveAgents = 1
				f.LastMerge = ago(time.Hour)
				f.Starts = []Start{{Role: RoleBuilder, Rule: RuleNewWork, At: ago(11 * time.Minute), CalledIn: true, LastSeen: ago(time.Minute)}}
			},
			want: want{held: []string{"since the last merge: the next one waits for a merge"}},
		},
		{
			name: "below the target with a free task for every missing agent, a builder starts without a merge",
			edit: func(f *Facts) {
				f.FreeTask = true
				f.FreeTasks = 4
				f.PaceTarget = 5
				f.ActiveAgents = 1
				f.LastMerge = ago(time.Hour)
				f.Starts = []Start{{Role: RoleBuilder, Rule: RuleNewWork, At: ago(11 * time.Minute), CalledIn: true, LastSeen: ago(time.Minute)}}
			},
			want: want{rules: []Rule{RuleNewWork}},
		},
		{
			name: "below the target with enough free tasks, a builder started 5 s ago holds the next for a minute",
			edit: func(f *Facts) {
				f.FreeTask = true
				f.FreeTasks = 6
				f.PaceTarget = 5
				f.ActiveAgents = 1
				f.LastMerge = ago(time.Hour)
				f.Starts = []Start{{Role: RoleBuilder, Rule: RuleNewWork, At: ago(5 * time.Second)}}
			},
			want: want{held: []string{"less than a minute ago"}},
		},
		{
			name: "below the fewest-agents setting, a builder starts without waiting for a merge",
			edit: func(f *Facts) {
				f.FreeTask = true
				f.FreeTasks = 5 // more than the builders on their way: other holds decide
				f.PaceTarget = 5
				f.MinAgents = 3
				f.ActiveAgents = 1
				f.LastMerge = ago(time.Hour)
				f.Starts = []Start{{Role: RoleBuilder, Rule: RuleNewWork, At: ago(11 * time.Minute), CalledIn: true, LastSeen: ago(time.Minute)}}
			},
			want: want{rules: []Rule{RuleNewWork}},
		},
		{
			name: "at the fewest-agents setting, the next builder waits for a merge again",
			edit: func(f *Facts) {
				f.FreeTask = true
				f.FreeTasks = 2 // fewer than the gap to the target: one per merge
				f.PaceTarget = 6
				f.MinAgents = 3
				f.ActiveAgents = 2
				f.LastMerge = ago(time.Hour)
				// A start not called in yet counts as working: 2 + 1 = 3.
				f.Starts = []Start{{Role: RoleBuilder, Rule: RuleNewWork, At: ago(2 * time.Minute)}}
			},
			want: want{held: []string{"since the last merge"}},
		},
		{
			name: "at the default fewest of 1, nobody working still waits for a merge",
			edit: func(f *Facts) {
				f.FreeTask = true
				f.PaceTarget = 5
				f.MinAgents = 1
				f.LastMerge = ago(5 * time.Hour)
				f.AgentPulls = 1
				f.Starts = []Start{{Role: RoleBuilder, Rule: RuleNewWork, At: ago(2 * time.Hour), CalledIn: true, LastSeen: ago(90 * time.Minute)}}
			},
			want: want{held: []string{"since the last merge"}},
		},
		{
			name: "below the floor, a builder started 5 s ago holds the next one for a minute",
			edit: func(f *Facts) {
				f.FreeTask = true
				f.FreeTasks = 5 // more than the builders on their way: other holds decide
				f.PaceTarget = 5
				f.MinAgents = 4
				f.Starts = []Start{{Role: RoleBuilder, Rule: RuleNewWork, At: ago(5 * time.Second)}}
			},
			want: want{held: []string{"less than a minute ago"}},
		},
		{
			name: "below the floor, a builder started 61 s ago lets the next one start",
			edit: func(f *Facts) {
				f.FreeTask = true
				f.FreeTasks = 5 // more than the builders on their way: other holds decide
				f.PaceTarget = 5
				f.MinAgents = 4
				f.Starts = []Start{{Role: RoleBuilder, Rule: RuleNewWork, At: ago(61 * time.Second)}}
			},
			want: want{rules: []Rule{RuleNewWork}},
		},
		{
			name: "below the floor, still one builder per run",
			edit: func(f *Facts) {
				f.FreeTask = true
				f.PaceTarget = 5
				f.MinAgents = 4
				f.ReadyToMerge = []PRHead{{PR: 8, Head: "bbb"}}
			},
			want: want{rules: []Rule{RuleMerge}, held: []string{"since the last merge"}},
		},
		{
			name: "after a merge the next builder may be added",
			edit: func(f *Facts) {
				f.FreeTask = true
				f.PaceTarget = 5
				f.ActiveAgents = 2
				f.LastMerge = ago(time.Minute)
				f.Starts = []Start{{Role: RoleBuilder, Rule: RuleNewWork, At: ago(20 * time.Minute), CalledIn: true}}
			},
			want: want{rules: []Rule{RuleNewWork}},
		},
		{
			name: "no merge known: a first builder whose run ended without a pull request holds nothing",
			edit: func(f *Facts) {
				f.FreeTask = true
				f.PaceTarget = 5
				f.LastMerge = time.Time{}
				f.Starts = []Start{{Role: RoleBuilder, Rule: RuleNewWork, At: ago(5 * time.Hour)}}
			},
			want: want{rules: []Rule{RuleNewWork}},
		},
		{
			name: "no merge known: a first builder still running holds the next",
			edit: func(f *Facts) {
				f.FreeTask = true
				f.FreeTasks = 2 // fewer than the gap to the target: one per merge
				f.PaceTarget = 5
				f.LastMerge = time.Time{}
				f.Starts = []Start{{Role: RoleBuilder, Rule: RuleNewWork, At: ago(time.Minute)}}
			},
			want: want{held: []string{"the next one waits for the first merge"}},
		},
		{
			name: "after a merge: a builder that ended without a pull request holds nothing",
			edit: func(f *Facts) {
				f.FreeTask = true
				f.PaceTarget = 5
				f.LastMerge = ago(5 * time.Hour)
				f.Starts = []Start{{Role: RoleBuilder, Rule: RuleNewWork, At: ago(4 * time.Hour)}}
			},
			want: want{rules: []Rule{RuleNewWork}},
		},
		{
			name: "no merge known: the first builder start counts as the last merge",
			edit: func(f *Facts) {
				f.FreeTask = true
				f.PaceTarget = 5
				f.ActiveAgents = 1
				f.AgentPulls = 1
				f.LastMerge = time.Time{}
				f.Starts = []Start{{Role: RoleBuilder, Rule: RuleNewWork, At: ago(5 * time.Hour), CalledIn: true}}
			},
			want: want{held: []string{"the next one waits for the first merge"}},
		},
		{
			name: "no merge known and no start yet: one builder",
			edit: func(f *Facts) {
				f.FreeTask = true
				f.LastMerge = time.Time{}
			},
			want: want{rules: []Rule{RuleNewWork}},
		},
		{
			name: "a merger started this run holds back new work until a merge",
			edit: func(f *Facts) {
				f.FreeTask = true
				f.PaceTarget = 5
				f.ReadyToMerge = []PRHead{{PR: 8, Head: "bbb"}}
			},
			want: want{rules: []Rule{RuleMerge}, held: []string{"since the last merge"}},
		},
	})
}

// At the open pull request limit the watchdog's builder isn't started for
// new work either (#6418); a fixer is.
func TestDecideOpenLimitHoldsTheWatchdogBuilder(t *testing.T) {
	f := base()
	f.FreeTask, f.FreeTasks, f.PaceTarget = true, 1, 3
	f.WatchdogStart = true
	f.OpenLimit = pace.OpenLimit{Limit: 18, PerHour: 2, Open: 18}
	got := Decide(f)
	for _, s := range got.Starts {
		if s.Rule == RuleNewWork {
			t.Fatalf("starts %+v, want no builder at the limit", got.Starts)
		}
	}
	found := false
	for _, h := range got.Held {
		found = found || h.Reason == HeldMergeLimit && h.Role == RoleBuilder
	}
	if !found {
		t.Fatalf("held %+v, want a hold naming the limit", got.Held)
	}
}

// stoppedRun is one free task whose builder's run stopped a minute ago, with
// an agent's pull request open and nothing merged since that builder
// started, then edit.
func stoppedRun(edit func(*Facts)) func(*Facts) {
	return func(f *Facts) {
		f.FreeTask, f.FreeTasks = true, 1
		f.PaceTarget, f.AgentPulls = 5, 1
		f.LastMerge = ago(3 * time.Hour)
		f.Starts = []Start{{ID: "s-00000000b1", Role: RoleBuilder, Rule: RuleNewWork, At: ago(time.Hour), CalledIn: true, LastSeen: ago(time.Minute), ClaimGranted: true}}
		f.StoppedRuns = []string{"S-00000000B1"}
		if edit != nil {
			edit(f)
		}
	}
}
