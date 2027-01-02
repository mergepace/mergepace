package dispatch

import (
	"fmt"
	"hash/fnv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/config"
)

// planner is rule 3b: one planner for an issue whose newest question from
// an account with write access is newer than its last planner start, or,
// at questions_and_plans and up, for an issue whose plan label an account
// with write access added, or, at all, for an idea issue (ideas at
// decide) and for a merged pull request with open follow-ups. Planner
// starts are read from the start records, so a restart never repeats one.
// At most one planner runs at a time; questions go first (a builder waits
// for the answer), then plans, then ideas, then follow-ups. An issue gets
// at most MaxPlannerStartsPerIssue question starts, one plan start per
// time its plan label was added and per PlanEvery, one idea start, and a
// repository PlannerDaily planner starts a day. A question counts however
// long it has waited: question starts carry the issue's ref as their head,
// so earlier starts are known whatever their age.
func (d *decider) planner() {
	f := d.f
	if config.PlannerRank(f.PlannerLevel) < config.PlannerRank(config.PlannerQuestions) {
		return
	}
	plans := config.PlannerRank(f.PlannerLevel) >= config.PlannerRank(config.PlannerQuestionsAndPlans)
	all := config.PlannerRank(f.PlannerLevel) >= config.PlannerRank(config.PlannerAll)
	ideas := all && config.CleanIdeas(f.IdeasLevel) == config.IdeasDecide
	if f.Launchers[RolePlanner] <= 0 && len(f.Down[RolePlanner]) == 0 {
		d.holdCode(HoldNoLauncher, Hold{Why: NoPlannerWhy, Role: RolePlanner})
		return
	}
	if f.QuestionsUnread {
		d.holdReason(HeldFactsUnread, 0, "", "Couldn't read which questions wait for the planner, so none is started this run; Mergepace reads them again next run.")
		return
	}
	if len(f.Questions) == 0 && (!plans || (len(f.Plans) == 0 && !f.PlansUnread && len(f.PathsHeld) == 0 && !f.PathsUnread)) && (!ideas || (len(f.Ideas) == 0 && !f.IdeasUnread)) && (!all || (len(f.FollowUps) == 0 && !f.FollowUpsUnread && f.WaitingFollowUps == 0)) {
		return
	}
	daily := f.PlannerDaily
	if daily < config.MinPlannerDaily || daily > config.MaxPlannerDaily {
		daily = config.DefaultPlannerDaily
	}
	used := 0
	last := map[string]time.Time{}
	count := map[string]int{}
	lastPlan := map[string]time.Time{}
	filed := map[string]bool{}          // follow-up starts made, by pull request
	decided := map[string]bool{}        // idea starts made, by issue
	pathsDone := map[string]pathsRuns{} // paths starts made, by task
	for _, s := range f.Starts {
		if !isPlannerRule(s) {
			continue
		}
		if f.Now.Sub(s.At) < BudgetWindow && d.plannerCounts(s) {
			used++
		}
		switch s.Rule {
		case RulePlan:
			if s.At.After(lastPlan[s.Task]) {
				lastPlan[s.Task] = s.At
			}
		case RuleFollowUps:
			filed[s.Task] = true
		case RuleIdea:
			decided[s.Task] = true
		case RulePaths:
			r := pathsDone[s.Task]
			r.n++
			if !s.Ended {
				r.running = true
			}
			pathsDone[s.Task] = r
		case RuleRunway, RuleDesign:
			// counts toward the day and the running check only (a design
			// is started by a person's press, never by this rule)
		default:
			count[s.Task]++
			if s.At.After(last[s.Task]) {
				last[s.Task] = s.At
			}
		}
		if d.pending(s) || (calledIn(s) && d.running(s)) {
			on := "working on " + s.Task
			if s.Task == "" { // RuleRunway: started for no task in particular
				on = "writing tasks"
				if s.Rule == RuleFollowUps {
					on = "answering follow-up issues"
				}
			}
			d.holdReason(HeldAgentWorking, 0, "", "A planner is already "+on+": the next one waits for it.")
			return
		}
	}
	var pick *PlannerQuestion
	for i := range f.Questions {
		q := &f.Questions[i]
		if q.Ref == "" || !q.At.After(last[q.Ref]) || count[q.Ref] >= MaxPlannerStartsPerIssue {
			continue
		}
		if pick == nil || q.At.Before(pick.At) {
			pick = q // the longest waiting first
		}
	}
	if pick != nil {
		if used >= daily {
			d.holdReason(HeldDailyLimit, 0, "", fmt.Sprintf("%d planner runs today wrote no task (the most a day is %d): the question on %s waits.", used, daily, pick.Ref))
			return
		}
		d.start(StartRequest{
			Role:   RolePlanner,
			Rule:   RulePlanner,
			Task:   pick.Ref,
			Head:   pick.Ref, // so HeadStarts finds the issue's starts whatever their age
			Tier:   TierStandard,
			Reason: fmt.Sprintf("Mergepace started you: %s in %s has a question waiting for the planner.", pick.Ref, f.Repo),
		})
		return
	}
	if !plans {
		return
	}
	if d.paths(used, daily, pathsDone) {
		return
	}
	if f.PlansUnread {
		d.holdReason(HeldFactsUnread, 0, "", "Couldn't read which issues wait for the planner to plan them, so none is started this run; Mergepace reads them again next run.")
		return
	}
	if d.plan(used, daily, lastPlan) || !all {
		return
	}
	if ideas {
		if f.IdeasUnread {
			d.holdReason(HeldFactsUnread, 0, "", "Couldn't read which idea issues wait for the planner, so none is started for them this run; Mergepace reads them again next run.")
			return
		}
		if pick := once(f.Now, f.Ideas, f.IdeaStarts, f.IdeaStartsFrom, RuleIdea, decided); pick != nil {
			if used >= daily {
				d.holdReason(HeldDailyLimit, 0, "", fmt.Sprintf("%d planner runs today wrote no task (the most a day is %d): the idea %s waits.", used, daily, pick.Ref))
				return
			}
			d.start(StartRequest{
				Role:   RolePlanner,
				Rule:   RuleIdea,
				Task:   pick.Ref,
				Head:   pick.Ref,
				Tier:   TierStandard,
				Reason: fmt.Sprintf("Mergepace started you: %s in %s is an idea waiting for the planner to decide it.", pick.Ref, f.Repo),
			})
			return
		}
	}
	if f.FollowUpsUnread {
		d.holdReason(HeldFactsUnread, 0, "", "Couldn't read which merged pull requests have follow-ups waiting for the planner, so none is started for them this run; Mergepace reads them again next run.")
		return
	}
	d.followUps(used, daily, filed)
}

// PlannerRunLimit is how long a planner start's run can last: the 3 hours
// of every start (the launch design). A run that never reports ends then.
const PlannerRunLimit = 3 * time.Hour

// plannerCounts reports whether planner start s counts toward the day's
// PlannerDaily: only a run that wrote no task does (#4700). A run wrote one
// when a task was first seen in the ready list (task_seen) between its start
// and its end: its final report, else now while it runs, else its time
// limit. When those times couldn't be read, every start counts.
func (d *decider) plannerCounts(s Start) bool {
	f := d.f
	if f.PlannerSeenUnread {
		return true
	}
	end := s.At.Add(PlannerRunLimit)
	if f.Now.Before(end) {
		end = f.Now
	}
	if !s.EndedAt.IsZero() && s.EndedAt.Before(end) {
		end = s.EndedAt
	}
	for _, at := range f.PlannerSeen {
		if !at.Before(s.At) && !at.After(end) {
			return false
		}
	}
	return true
}

// RunwayEvery is the least time between two runway starts of a repository.
const RunwayEvery = 60 * time.Minute

// runway is rule 3b for a low runway: one planner when fewer tasks are free
// than the pace target and the planner is on, with a launcher. None while
// a planner start of any rule is starting or running, and none within
// RunwayEvery of the last runway start (read from the start records, so a
// restart or a second server copy never repeats it). It counts toward the
// day's planner starts and holds when they are used up.
func (d *decider) runway() {
	f := d.f
	if config.PlannerRank(f.PlannerLevel) < config.PlannerRank(config.PlannerQuestionsAndPlans) || f.PaceTarget <= 0 || f.FreeTasks >= f.PaceTarget {
		return
	}
	if f.Launchers[RolePlanner] <= 0 {
		return // planner() already says why when it is on and none works
	}
	daily := f.PlannerDaily
	if daily < config.MinPlannerDaily || daily > config.MaxPlannerDaily {
		daily = config.DefaultPlannerDaily
	}
	used := 0
	var lastRunway Start
	for _, s := range f.Starts {
		if s.Role != RolePlanner {
			continue
		}
		if f.Now.Sub(s.At) < BudgetWindow && d.plannerCounts(s) {
			used++
		}
		if s.Rule == RuleRunway && f.Now.Sub(s.At) < RunwayEvery {
			return
		}
		if s.Rule == RuleRunway && s.At.After(lastRunway.At) {
			lastRunway = s
		}
		if d.pending(s) || (calledIn(s) && d.running(s)) {
			return
		}
	}
	if d.runwayWaitsForChange(lastRunway) {
		return
	}
	if used >= daily {
		d.holdReason(HeldDailyLimit, 0, "", fmt.Sprintf("%d planner runs today wrote no task (the most a day is %d): the planner for the low free tasks waits.", used, daily))
		return
	}
	d.start(StartRequest{
		Role:   RolePlanner,
		Rule:   RuleRunway,
		Tier:   TierStandard,
		Reason: fmt.Sprintf("Mergepace started you: free tasks are running low in %s (%d free, %d agents wanted): write build tasks.", f.Repo, f.FreeTasks, f.PaceTarget),
	})
}

// plan is rule 3b for plans: one planner for the issue whose plan label
// has waited longest, if it had no plan start since the label was added
// nor within PlanEvery. used is the planner starts made today, daily the
// most a day, and lastPlan the newest plan start by ref among f.Starts. It
// reports whether an issue waits to be planned (started or held), so
// follow-ups wait for it.
func (d *decider) plan(used, daily int, lastPlan map[string]time.Time) bool {
	f := d.f
	for _, s := range f.PlanStarts {
		if s.Role == RolePlanner && s.Rule == RulePlan && s.At.After(lastPlan[s.Task]) {
			lastPlan[s.Task] = s.At
		}
	}
	// Plan starts are known from here on: f.Starts holds the last day's,
	// f.PlanStarts older ones when they could be read.
	known := f.Now.Add(-BudgetWindow)
	if !f.PlanStartsFrom.IsZero() && f.PlanStartsFrom.Before(known) {
		known = f.PlanStartsFrom
	}
	var pick *PlannerQuestion
	for i := range f.Plans {
		p := &f.Plans[i]
		if p.Ref == "" || p.At.Before(known) {
			continue // no ref, or added before the starts known: can't tell
		}
		if was, ok := lastPlan[p.Ref]; ok && (!was.Before(p.At) || f.Now.Sub(was) < PlanEvery) {
			continue // planned since the label was added, or too recently
		}
		if pick == nil || p.At.Before(pick.At) {
			pick = p // the longest waiting first
		}
	}
	if pick == nil {
		return false
	}
	if used >= daily {
		d.holdReason(HeldDailyLimit, 0, "", fmt.Sprintf("%d planner runs today wrote no task (the most a day is %d): planning %s waits.", used, daily, pick.Ref))
		return true
	}
	d.start(StartRequest{
		Role:   RolePlanner,
		Rule:   RulePlan,
		Task:   pick.Ref,
		Head:   pick.Ref,
		Tier:   TierStandard,
		Reason: fmt.Sprintf("Mergepace started you: %s in %s has the plan label: turn it into task issues.", pick.Ref, f.Repo),
	})
	return true
}

// followUps is rule 3b for follow-ups, at all: one planner for the merged
// pull request with open follow-ups that merged longest ago and had no
// follow-up start yet (once). used is the planner starts made today, daily
// the most a day, and filed the pull requests with a follow-up start among
// f.Starts.
func (d *decider) followUps(used, daily int, filed map[string]bool) {
	f := d.f
	pick := once(f.Now, f.FollowUps, f.FollowUpStarts, f.FollowUpStartsFrom, RuleFollowUps, filed)
	if pick == nil {
		d.waitingFollowUps(used, daily)
		return
	}
	if used >= daily {
		d.holdReason(HeldDailyLimit, 0, "", fmt.Sprintf("%d planner runs today wrote no task (the most a day is %d): the follow-ups of %s wait.", used, daily, pick.Ref))
		return
	}
	d.start(StartRequest{
		Role:   RolePlanner,
		Rule:   RuleFollowUps,
		Task:   pick.Ref,
		Head:   pick.Ref,
		Tier:   TierStandard,
		Reason: fmt.Sprintf("Mergepace started you: %s in %s merged with follow-ups waiting: file them.", pick.Ref, f.Repo),
	})
}

// Follow-up issues nobody takes (RepoFacts.WaitingFollowUps).
const (
	// WaitingFollowUpsHead marks the starts made for them, in Start.Head.
	WaitingFollowUpsHead = "waiting-follow-ups"
	// MaxWaitingFollowUps is the most one start is given.
	MaxWaitingFollowUps = 10
	// waitingFollowUpsEvery is the least time between two such starts, and
	// waitingFollowUpsFull that while a full list waits: what a run leaves
	// (it couldn't tell) must not start another at once.
	waitingFollowUpsEvery = 24 * time.Hour
	waitingFollowUpsFull  = 6 * time.Hour
)

// waitingFollowUps is rule 3b for the follow-up issues nobody takes, after
// everything else a planner is started for: one planner answers them. The
// last such start is read from the start records, which hold a day.
func (d *decider) waitingFollowUps(used, daily int) {
	f := d.f
	if f.WaitingFollowUps <= 0 {
		return
	}
	every := waitingFollowUpsEvery
	if f.WaitingFollowUps >= MaxWaitingFollowUps {
		every = waitingFollowUpsFull
	}
	for _, s := range f.Starts {
		if s.Role == RolePlanner && s.Rule == RuleFollowUps && s.Head == WaitingFollowUpsHead && f.Now.Sub(s.At) < every {
			return
		}
	}
	if used >= daily {
		d.holdReason(HeldDailyLimit, 0, "", fmt.Sprintf("%d planner runs today wrote no task (the most a day is %d): the follow-up issues nobody takes wait.", used, daily))
		return
	}
	d.start(StartRequest{
		Role:   RolePlanner,
		Rule:   RuleFollowUps,
		Head:   WaitingFollowUpsHead,
		Tier:   TierStandard,
		Reason: fmt.Sprintf("Mergepace started you: follow-up issues in %s have waited over 48 hours with no label, so no agent takes them: answer them.", f.Repo),
	})
}

// once picks, among items, the one waiting longest that had no planner
// start by rule yet: done holds the refs started for among the last day's
// starts (Facts.Starts), older the starts by rule from before then, all
// known from from. An item from before the starts are all known starts
// nothing (fail closed), so a restart never repeats one. nil: none waits.
// done gets older's refs.
func once(now time.Time, items []PlannerQuestion, older []Start, from time.Time, rule Rule, done map[string]bool) *PlannerQuestion {
	for _, s := range older {
		if s.Role == RolePlanner && s.Rule == rule {
			done[s.Task] = true
		}
	}
	// Starts are known from here on: the last day's, and older ones when
	// they could be read.
	known := now.Add(-BudgetWindow)
	if !from.IsZero() && from.Before(known) {
		known = from
	}
	var pick *PlannerQuestion
	for i := range items {
		p := &items[i]
		if p.Ref == "" || p.At.Before(known) || done[p.Ref] {
			continue // no ref, from before the starts known, or started for
		}
		if pick == nil || p.At.Before(pick.At) {
			pick = p // the longest waiting first
		}
	}
	return pick
}

// NoImproverWhy is the hold while the improver is on and no launcher
// serves it.
const NoImproverWhy = "No agent can look at how the team is doing: turn on the improver role for a connection."

// improverPeriod is how long after an improver start the next may follow,
// by setting (the value is clean: config.CleanImprover).
func improverPeriod(level string) time.Duration {
	switch level {
	case config.ImproverEvery6Hours:
		return 6 * time.Hour
	case config.ImproverOnceADay:
		return 24 * time.Hour
	}
	return 0
}

// improver is rule 7a (after finishing work, before builders for new
// work): one improver when its period has passed since its last start and
// a pull request merged or a Stuck now item appeared since. Starts are read
// from the start records, so a restart never repeats one. At most one runs
// at a time, at most ImproverDaily a day, inside the start budget (start
// holds it back like any start). Nothing starts while main is broken
// (run never gets here then). A run with nothing to look at stays quiet:
// there is nothing to wait for.
func (d *decider) improver() {
	f := d.f
	period := improverPeriod(config.CleanImprover(f.ImproverLevel))
	if period == 0 {
		return
	}
	if f.Launchers[RoleImprover] <= 0 && len(f.Down[RoleImprover]) == 0 {
		d.holdCode(HoldNoLauncher, Hold{Why: NoImproverWhy, Role: RoleImprover})
		return
	}
	if f.ImproverUnread {
		d.holdReason(HeldFactsUnread, 0, "", "Couldn't read what happened since the last improver run, so none is started this run; Mergepace reads it again next run.")
		return
	}
	daily := f.ImproverDaily
	if daily < config.MinImproverDaily || daily > config.MaxImproverDaily {
		daily = config.DefaultImproverDaily
	}
	used := 0
	last := f.ImproverLast
	for _, s := range f.Starts {
		if s.Role != RoleImprover || s.Rule != RuleImprover {
			continue
		}
		if f.Now.Sub(s.At) < BudgetWindow {
			used++
		}
		if s.At.After(last) {
			last = s.At
		}
		if d.pending(s) || (calledIn(s) && d.running(s)) {
			d.holdReason(HeldAgentWorking, 0, "", "An improver is already working: the next one waits for it.")
			return
		}
	}
	if !last.IsZero() && f.Now.Sub(last) < period {
		return
	}
	if !f.ImproverMergedAt.After(last) && !f.ImproverStuckAt.After(last) {
		return // nothing merged and nothing got stuck since
	}
	if used >= daily {
		d.holdReason(HeldDailyLimit, 0, "", fmt.Sprintf("%d improver starts were made today (the most a day is %d): the next waits.", used, daily))
		return
	}
	d.start(StartRequest{
		Role:   RoleImprover,
		Rule:   RuleImprover,
		Tier:   TierStandard,
		Reason: fmt.Sprintf("Mergepace started you: %s has had merges or stuck work since the last improver run.", f.Repo),
	})
}

// NoQAAddressWhy is the hold while the QA tester is on and the app has no
// address: its one next action.
const NoQAAddressWhy = "Add the app's address: the QA tester needs one to try the app. Agents shows where."

// NoQAWhy is the hold while the QA tester is on and no launcher serves it.
const NoQAWhy = "No agent can try the app: turn on the QA tester role for a connection."

// qaSlot is where in a day (UTC) repo's daily QA run is due: a fixed
// offset from the day's start taken from the repository's name, so many
// repositories spread over the day instead of all starting at midnight.
func qaSlot(repo string, now time.Time) time.Time {
	h := fnv.New32a()
	_, _ = h.Write([]byte(strings.ToLower(repo)))
	day := now.UTC().Truncate(24 * time.Hour)
	return day.Add(time.Duration(h.Sum32()%(24*60)) * time.Minute)
}

// qaWorking reports whether a QA start of this repository is still
// pending or running, and the time of the newest one that wasn't refused
// (the start records, so a restart never repeats one).
func (d *decider) qaWorking() (working bool, last time.Time) {
	last = d.f.QALast
	for _, s := range d.f.Starts {
		if s.Role != RoleQA || s.Rule != RuleQA {
			continue
		}
		if s.At.After(last) {
			last = s.At
		}
		if d.pending(s) || (calledIn(s) && d.running(s)) {
			working = true
		}
	}
	return working, last
}

// qa is rule 7b (after the improver, before builders for new work): one
// QA tester after each successful deploy of the default branch
// (after_deploy) or once a day, at the repository's own time of day
// (daily). It starts only when the app has an address, at most one runs
// at a time, inside the start budget, and never while the repository is
// paused or in Watch only (Decide returns before this then) or main is
// broken. It reads only saved facts: nothing here opens the address.
func (d *decider) qa() {
	f := d.f
	level := config.CleanQA(f.QALevel)
	if level == config.QAOff {
		return
	}
	if f.QAAddress == "" {
		d.holdReason(HeldWaiting, 0, "", NoQAAddressWhy)
		return
	}
	if f.Launchers[RoleQA] <= 0 && len(f.Down[RoleQA]) == 0 {
		d.holdCode(HoldNoLauncher, Hold{Why: NoQAWhy, Role: RoleQA})
		return
	}
	if f.QAUnread {
		d.holdReason(HeldFactsUnread, 0, "", "Couldn't read when the QA tester last ran, so none is started this run; Mergepace reads it again next run.")
		return
	}
	working, last := d.qaWorking()
	if working {
		d.holdReason(HeldAgentWorking, 0, "", "A QA tester is already working: the next one waits for it.")
		return
	}
	reason := ""
	switch level {
	case config.QAAfterDeploy:
		if f.QADeployedAt.IsZero() || !f.QADeployedAt.After(last) {
			return // no new successful deploy since the last run
		}
		reason = fmt.Sprintf("Mergepace started you: %s was deployed since the last QA run.", f.Repo)
	case config.QADaily:
		slot := qaSlot(f.Repo, f.Now)
		if f.Now.Before(slot) || !slot.After(last) {
			return // not yet today, or already ran since today's time
		}
		reason = fmt.Sprintf("Mergepace started you: it is time for %s's daily QA run.", f.Repo)
	}
	d.start(StartRequest{
		Role:   RoleQA,
		Rule:   RuleQA,
		Tier:   TierStandard,
		Reason: reason,
	})
}

// NoSecurityWhy is the hold while the security reviewer is on and no
// launcher serves it.
const NoSecurityWhy = "No agent can review for security: turn on the security reviewer role for a connection."

// SecurityBurst is how long after a risky merge the security reviewer
// waits, so a burst of merges makes one start.
const SecurityBurst = 10 * time.Minute

// securityWeek is the weekly setting's period.
const securityWeek = 7 * 24 * time.Hour

// securityDue is when repo's next weekly review is due: a week after the
// last one, or, with none known, at the repository's own time of the week
// (a fixed offset from Monday 00:00 UTC taken from its name), so many
// repositories spread over the week instead of starting together.
func securityDue(repo string, last, now time.Time) time.Time {
	if !last.IsZero() {
		return last.Add(securityWeek)
	}
	h := fnv.New32a()
	_, _ = h.Write([]byte(strings.ToLower(repo)))
	day := now.UTC().Truncate(24 * time.Hour)
	monday := day.AddDate(0, 0, -((int(day.Weekday()) + 6) % 7))
	return monday.Add(time.Duration(h.Sum32()%(7*24*60)) * time.Minute)
}

// security is rule 7c (after the QA tester, before builders for new
// work): one security reviewer after a merge that touched risky files
// (risky_merges, once SecurityBurst has passed since the newest, so a burst
// makes one start) or once a week if anything merged (weekly, at the
// repository's own time of the week). At most one runs at a time per
// repository. Like the other new-work rules it never runs while the
// repository is paused or in Watch only (Decide returns before this then)
// or main is broken. It reads only saved facts.
func (d *decider) security() {
	f := d.f
	level := config.CleanSecurity(f.SecurityLevel)
	if level == config.SecurityOff {
		return
	}
	if f.Launchers[RoleSecurity] <= 0 && len(f.Down[RoleSecurity]) == 0 {
		d.holdCode(HoldNoLauncher, Hold{Why: NoSecurityWhy, Role: RoleSecurity})
		return
	}
	if f.SecurityUnread {
		d.holdReason(HeldFactsUnread, 0, "", "Couldn't read when the security reviewer last ran, so none is started this run; Mergepace reads it again next run.")
		return
	}
	last := f.SecurityLast
	for _, s := range f.Starts {
		if s.Role != RoleSecurity || s.Rule != RuleSecurity {
			continue
		}
		if s.At.After(last) {
			last = s.At
		}
		if d.pending(s) || (calledIn(s) && d.running(s)) {
			d.holdReason(HeldAgentWorking, 0, "", "A security reviewer is already working: the next one waits for it.")
			return
		}
	}
	reason := ""
	switch level {
	case config.SecurityRiskyMerges:
		if !f.SecurityRiskyAt.After(last) || f.Now.Sub(f.SecurityRiskyAt) < SecurityBurst {
			return // no new risky merge since the last review, or more may still come
		}
		reason = fmt.Sprintf("Mergepace started you: a merge in %s touched risky files.", f.Repo)
	case config.SecurityWeekly:
		if !f.SecurityMergedAt.After(last) {
			return // nothing merged since the last review
		}
		if f.Now.Before(securityDue(f.Repo, last, f.Now)) {
			return // not due yet
		}
		reason = fmt.Sprintf("Mergepace started you: it is time for %s's weekly security review.", f.Repo)
	}
	d.start(StartRequest{
		Role:   RoleSecurity,
		Rule:   RuleSecurity,
		Tier:   TierStandard,
		Reason: reason,
	})
}

// isPlannerRule reports whether s is a planner start that counts toward the
// planner's daily limit and its running check: one of the planner's rules,
// or a design a person asked for.
func isPlannerRule(s Start) bool {
	if s.Role != RolePlanner {
		return false
	}
	switch s.Rule {
	case RulePlanner, RulePlan, RuleIdea, RuleFollowUps, RuleRunway, RulePaths, RuleDesign:
		return true
	}
	return false
}
