package dispatch

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/pace"
)

// newWork is rule 7: one builder for a free task, while the pace target is
// above the agents working or starting, and only one per merge once at
// least MinAgents are working or starting (below it, one per run, so the
// repository reaches its "fewest agents" setting a run at a time).
func (d *decider) newWork() {
	f := d.f
	if !f.FreeTask {
		if f.NothingStartable != "" {
			d.out.Held = append(d.out.Held, Hold{Why: f.NothingStartable, Reason: HeldWaiting, Role: RoleBuilder})
		}
		return
	}
	if f.Now.Before(f.CodeHostLow) {
		d.holdCode(HoldCodeHostLimit, Hold{Why: fmt.Sprintf("The code host is limiting Mergepace's requests until %s.", resetAt(f.CodeHostLow, f.Now)), Role: RoleBuilder, Resets: f.CodeHostLow})
		return
	}
	if d.orgCapHeld() {
		return
	}
	if f.CIHold != "" {
		d.holdCode(HoldCINotStarted, Hold{Why: f.CIHold, Role: RoleBuilder})
		return
	}
	if f.RunnerWait > pace.RunnerWaitMax {
		// Whole minutes in the sentence, so it keys the hold's "since" like
		// the others do: it must not restart with every new reading.
		d.out.Held = append(d.out.Held, Hold{Why: fmt.Sprintf("No new builder: CI jobs wait about %d min for a runner.", int(f.RunnerWait.Round(time.Minute)/time.Minute)),
			Reason: HeldRunnerWait, Role: RoleBuilder})
		return
	}
	tier := d.newWorkTier()
	if d.planSlows(tier) {
		return
	}
	// The watchdog's builder (WatchdogStart) isn't held for the builders
	// started before it: none of them is working.
	watchdog := f.WatchdogStart
	if watchdog && f.freeTasksOf(tier)-f.StartHeld[tier] <= 0 {
		// Every free task is held for a start on its way: the watchdog's
		// builder would find none, as next_task passes those over (#6034).
		d.holdReason(HeldAgentWorking, 0, "", "A builder already started for the free tasks hasn't taken one yet: no other builder is started for them.")
		return
	}
	if !watchdog && d.newWorkPromised(tier) >= f.freeTasksOf(tier) {
		// Each builder started for new work that is still running and
		// holds no claim yet will take a free task: one more would find
		// none (#2379).
		d.holdReason(HeldAgentWorking, 0, "", "A builder already started for the free tasks hasn't taken one yet: no other builder is started for them.")
		return
	}
	working := d.buildersWorking()
	if f.PaceTarget <= working {
		if f.MaxAgents > 0 && f.PaceTarget >= f.MaxAgents {
			// No working count in the sentence: it keys the hold's
			// "since", which must not restart as agents come and go.
			d.out.Held = append(d.out.Held, Hold{Why: fmt.Sprintf("%s has as many agents working or starting as “Agents at once” allows (%d): the free task waits for one of them to finish.", f.Repo, f.MaxAgents),
				Reason: HeldMostAgents, Role: RoleBuilder})
			return
		}
		if f.MergesPerHour > 0 {
			// The rate, not the working count, is in the sentence: it
			// keys the hold's "since", which must not restart as agents
			// come and go.
			d.out.Held = append(d.out.Held, Hold{Why: fmt.Sprintf("About %d changes merge an hour here, so more agents would only wait to merge.", f.MergesPerHour),
				Reason: HeldMergeLimit, Role: RoleBuilder})
			return
		}
		d.holdReason(HeldWaiting, 0, "", fmt.Sprintf("Enough agents are working or starting (%d, target %d): no new builder is started.", working, f.PaceTarget))
		return
	}
	// After the holds above, so their more specific reasons (most agents,
	// merging is the limit) are the ones people see.
	if d.newWorkPaceReached() || d.placesTaken() || d.placeKeptForFix(working) {
		return
	}
	if f.OpenLimit.Reached() {
		// The pace target allows one more, but landing, not agents, is
		// the limit: more pull requests would only wait, whatever "Fewest
		// agents at once" says. It holds the watchdog's builder too (#6418).
		// Same code as the merge pace's hold: the fix is the same.
		d.out.Held = append(d.out.Held, Hold{Why: f.OpenLimit.Hold(), Reason: HeldMergeLimit, Role: RoleBuilder})
		return
	}
	thisRun := false
	for _, s := range d.out.Starts {
		thisRun = thisRun || s.Role == RoleBuilder
	}
	// The floor counts only above the default of 1 (#505: "with the
	// default of 1 nothing changes"): one per merge as before.
	belowFloor := f.MinAgents > 1 && working < f.MinAgents && !thisRun
	// Below the target with a free task for every missing agent: climb
	// back to the target a minute apart instead of one per merge (#3080).
	// Few free tasks keep one per merge.
	gap := !thisRun && f.freeTasks() >= f.PaceTarget-working
	spaced := belowFloor || gap
	reason := fmt.Sprintf("Mergepace started you: there's a free task in %s. Ask Mergepace for your next task.", f.Repo)
	if watchdog {
		reason = fmt.Sprintf("Mergepace started you (%s): there's a free task in %s and no agent is working on it. Ask Mergepace for your next task.", WatchdogMark, f.Repo)
	}
	// The watchdog's builder goes past the two holds below: they wait for
	// an earlier builder, and none is working.
	if !watchdog && spaced && d.builderWithin(FloorSpacing) {
		// Runs come within a second of each event, so "one per run" alone
		// could start the floor's builders seconds apart (#505: a minute
		// apart).
		d.holdReason(HeldWaiting, 0, "", "A builder was started less than a minute ago: the next one starts in a minute.")
		return
	}
	if !watchdog && !spaced && d.builderSinceMerge() {
		if f.LastMerge.IsZero() {
			d.holdReason(HeldWaiting, 0, "", "A builder was already started: the next one waits for the first merge.")
		} else {
			d.holdReason(HeldWaiting, 0, "", "A builder was already started since the last merge: the next one waits for a merge.")
		}
		return
	}
	req := StartRequest{
		Role:   RoleBuilder,
		Rule:   RuleNewWork,
		Tier:   tier,
		Reason: reason,
	}
	d.connectionFirst(&req)
	d.start(req)
}

// buildersWorking is how many builders work or are starting: agents with
// claims, builders started and not yet calling in, and this run's starts.
func (d *decider) buildersWorking() int {
	working := d.f.ActiveAgents
	for _, s := range d.f.Starts {
		if s.Role == RoleBuilder && d.pending(s) {
			working++
		}
	}
	for _, s := range d.out.Starts {
		if s.Role == RoleBuilder {
			working++
		}
	}
	return working
}

// waitingForTasks adds the line for a quiet team (#5531): fewer free tasks
// than builder slots free (pace target minus builders working). It counts
// free tasks as RuleRunway does (FreeTasks, saved facts: no new reads). None
// with a pace target of 0 or enough tasks. run returns before this when
// something stops every start (paused, budget, quiet hours, plan limit),
// and it adds nothing when another hold was said this run: that line
// explains why agents wait.
func (d *decider) waitingForTasks() {
	f := d.f
	if f.PaceTarget <= 0 || len(d.out.Held) > 0 {
		return // another line already says why agents wait
	}
	free := f.PaceTarget - d.buildersWorking()
	if free <= 0 || f.FreeTasks >= free {
		return
	}
	d.holdReason(HeldWaiting, 0, "", fmt.Sprintf("Agents are waiting for tasks: %d ready, %d agents free. Label more issues agent-ready, or set the planner to Questions and plans.", max(f.FreeTasks, 0), free))
}

// freeTasks is how many tasks next_task would hand out: FreeTasks, and
// one when only FreeTask is known.
func (f RepoFacts) freeTasks() int {
	if !f.FreeTask {
		return 0
	}
	return max(f.FreeTasks, 1)
}

// freeTasksOf is freeTasks for tasks of tier t: no more builders of a tier
// than free tasks that tier takes (#3981). Without per-tier counts, or
// with none for t (the fix-main task has no tier), it is freeTasks.
func (f RepoFacts) freeTasksOf(t Tier) int {
	n := f.freeTasks()
	if c := f.FreeTiers[t]; c > 0 {
		return min(n, c)
	}
	return n
}

// newWorkPromised counts the builders started for new work that will take
// a free task: started this run, or still running (StartRunning: not ended,
// and called within CallInWindow, or started within it and not called yet)
// without a live claim (Claiming). A builder between tasks counts too: it
// asks for its next one. Builders started to fix or merge a pull request
// don't: their work is that pull request.
//
// For a start of tier t (#3981) the builders count only when they were
// for t: they take a task of their own tier. Those started this run carry
// their tier; those still running from earlier runs carry the tier saved
// with their start (#4089). One saved before the tier was kept has none,
// so it counts against every tier (the strict side). A run that stopped
// before its task was done (stopped) takes none: its own waits for another.
func (d *decider) newWorkPromised(t Tier) int {
	n := 0
	for _, s := range d.f.Starts {
		if s.Role == RoleBuilder && s.Rule == RuleNewWork && d.running(s) && !d.claiming(s) && !d.stopped(s) &&
			(s.Tier == "" || ParseTier(string(s.Tier)) == t) {
			n++
		}
	}
	for _, s := range d.out.Starts {
		if s.Role == RoleBuilder && s.Rule == RuleNewWork && ParseTier(string(s.Tier)) == t {
			n++
		}
	}
	return n
}

// stopped says whether the run of start s stopped before its task was done,
// and that task is free for another agent (RepoFacts.StoppedRuns;
// docs/design/resume/README.md, section 5): it doesn't hold back the builder
// that takes the task over, through a connection of another account or
// another agent tool. Every other limit still decides that start: the pace,
// the starts a day, "Most agents at once", the open pull request limit, and
// the tier and role the task needs.
func (d *decider) stopped(s Start) bool {
	return s.ID != "" && slices.ContainsFunc(d.f.StoppedRuns, func(id string) bool { return strings.EqualFold(id, s.ID) })
}

// start adds a start unless the role has no usable launcher or the budget
// is used up; either is said once in Held.
func (d *decider) start(s StartRequest) {
	if d.f.Launchers[s.Role] <= 0 {
		if !d.noLauncher[s.Role] {
			d.noLauncher[s.Role] = true
			why := fmt.Sprintf("No %s can be started for %s: no %s connection is working. Check its connection under Connections on the Agents page.", s.Role, d.f.Repo, s.Role)
			if down := d.f.Down[s.Role]; len(down) > 0 {
				why = fmt.Sprintf("No %s can be started for %s: %s.", s.Role, d.f.Repo, joinNamed(down))
				why += genericNextStep(down)
			}
			h := d.about(s, Hold{Why: why})
			code := HoldNoLauncher
			if d.f.NearLimit[s.Role] > 0 {
				code = HoldHourlyLimit
				h.Why = fmt.Sprintf("No %s can be started for %s: its connections are near their hourly limit. Starts resume as the hour passes.", s.Role, d.f.Repo)
			} else if until, ok := d.f.CodeHostHeld[s.Role]; ok {
				code = HoldCodeHostLimit
				h.Why = fmt.Sprintf("No %s can be started for %s: its connections' runs hit or came close to the code host's API limit. Starts resume at %s.", s.Role, d.f.Repo, resetAt(until, d.f.Now))
				h.Resets = until
			}
			d.holdCode(code, h)
		}
		return
	}
	s.Tier = ParseTier(string(s.Tier))
	if s.Launcher != "" {
		// One launcher picked by its ID (secondReviewer): its own tier,
		// whatever the work's.
		s.LauncherTier = ParseTier(string(s.LauncherTier))
		d.startAfterTier(s)
		return
	}
	counts := d.f.LauncherTiers[s.Role]
	if d.f.LauncherTiers == nil {
		counts = map[Tier]int{TierStandard: d.f.Launchers[s.Role]}
	}
	lt, ok := launcherTier(counts, s.Tier)
	if !ok {
		if until, held := codeHostHeldFrom(d.f.CodeHostHeldTiers[s.Role], s.Tier); held {
			d.holdCode(HoldCodeHostLimit, d.about(s, Hold{Why: fmt.Sprintf("No %s can be started for %s: the work needs a %s agent and the %s connections of that tier or stronger wait, because their runs hit or came close to the code host's API limit. Starts resume at %s.", s.Role, d.f.Repo, s.Tier, s.Role, resetAt(until, d.f.Now)), Resets: until}))
			return
		}
		d.holdCode(HoldNoLauncher, d.about(s, Hold{Why: fmt.Sprintf("No %s can be started for %s: the work needs a %s agent and no %s connection of that tier or stronger is working. Give a connection that tier on the Agents page.", s.Role, d.f.Repo, s.Tier, s.Role)}))
		return
	}
	s.LauncherTier = lt
	d.startAfterTier(s)
}

// startAfterTier is start once s's launcher tier is known: within the
// day's start budget, the Low pace's when over the monthly cap, and the
// usage budgets.
func (d *decider) startAfterTier(s StartRequest) {
	if d.atMostAgents(s) || d.fixPaceReached(s) {
		if s.Role == RoleBuilder && fixRule(s.Rule) {
			d.fixHeld = append(d.fixHeld, s.Task)
		}
		return
	}
	if d.f.StartsToday+len(d.out.Starts) >= d.f.Budget {
		if !d.budgetOut {
			d.budgetOut = true
			used := d.f.StartsToday + len(d.out.Starts)
			d.holdCode(HoldBudget, d.budget(d.about(s, Hold{Why: fmt.Sprintf("All %d agent starts of the last 24 hours are used.", d.f.Budget)}), used, d.out.Starts))
		}
		return
	}
	if d.newWorkUsedUp(s) || !d.usageFits(s) {
		return
	}
	if s.Tier != TierStandard {
		s.Reason += fmt.Sprintf(" This is a %s task.", s.Tier)
	}
	s.Reason += " " + hint
	d.usageReserve(s)
	d.out.Starts = append(d.out.Starts, s)
}

// atMostAgents reports whether s must wait because as many agents are
// working or starting as "Most agents at once" allows (MaxAgents), fixers
// and reviewers included, starts of this run too (#5512). It says so once a
// run. The fixer for a broken main and the planner's and improver's runs
// aren't builders or reviewers for pull requests, so they stay outside.
func (d *decider) atMostAgents(s StartRequest) bool {
	f := d.f
	if f.MaxAgents <= 0 || s.Rule == RuleFixMain || (s.Role != RoleBuilder && s.Role != RoleReviewer) {
		return false
	}
	working := f.ActiveAgents // claims; their runs aren't counted again below
	for _, st := range f.Starts {
		if (st.Role == RoleBuilder || st.Role == RoleReviewer) && d.running(st) && !d.claiming(st) {
			working++
		}
	}
	for _, st := range d.out.Starts {
		if st.Role == RoleBuilder || st.Role == RoleReviewer {
			working++
		}
	}
	if working < f.MaxAgents {
		return false
	}
	if !d.mostAgentsOut {
		d.mostAgentsOut = true
		// No working count in the sentence: it keys the hold's "since".
		d.out.Held = append(d.out.Held, Hold{Why: fmt.Sprintf("%s has as many agents working or starting as “Agents at once” allows (%d): the work waits for one of them to finish.", f.Repo, f.MaxAgents),
			Reason: HeldMostAgents, Role: s.Role})
	}
	return true
}
