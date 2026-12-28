package route

// Usage limits on hand-outs (docs/design/usage/README.md, "Reservations",
// "Checking a budget", "When a budget is tight" and "What agents are told";
// build step U14). Every hand-out of a task (next_task or claim_task, a
// run's 2nd and 3rd task included) reserves the task's estimate (a fix
// round for requested changes), less what the run's start already
// reserved for it, in the claim's own transaction: the claim and its
// reservation are saved together or not at all. Work that doesn't fit is
// told to wait with one of the usage codes and its sentence; nothing is
// held on a page's cached numbers.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/usage"
)

// Why codes of the usage limits: no task is handed out now. An agent that
// gets one stops (as for every other Why code).
const (
	// UsageBudget: the task wouldn't fit a usage budget.
	UsageBudget = usage.WhyUsageBudget
	// UsagePace: a budget is spread over its window and the task is above
	// what is free now.
	UsagePace = usage.WhyUsagePace
	// QuietHours: no new work in the repository's quiet hours.
	QuietHours = "quiet_hours"
	// PlanLimit: a run reported its plan's usage limit nearly used.
	PlanLimit = "plan_limit"
	// RunLimit: the run reached its own limit (most minutes per run, most
	// usage per run, or a reviewer's most reviews per run): it stops,
	// whatever else is free.
	RunLimit = "run_limit"
)

// UsageCodes are the Why codes the usage limits answer with.
var UsageCodes = []string{UsageBudget, UsagePace, QuietHours, PlanLimit, RunLimit}

// RunLimitSentence is the run_limit sentence for a run that holds or takes
// tasks: minutes is its most minutes per run, usageLimit its most usage
// (0 or below: none in force).
func RunLimitSentence(minutes int, usageLimit int64) string {
	limit := fmt.Sprintf("%d min", minutes)
	if usageLimit > 0 {
		limit += " / about " + usage.Short(usageLimit) + " tokens"
	}
	return "This run reached its limit (" + limit + "). Push what you have, unless your pull request is open, give the task back with release_claim and a why that says what is left, and stop."
}

// ReviewRunLimit is the run_limit sentence of a reviewer run's can_merge
// and approve_pr.
const ReviewRunLimit = "This run reached its limit: finish the review you're on, then stop."

// ReviewsRunLimit is approve_pr's answer to a reviewer run past its most
// reviews per run (n): the approval isn't recorded.
func ReviewsRunLimit(n int) string {
	return fmt.Sprintf("This run reached its limit (%d reviews per run), so this approval isn't recorded. Stop now: another run reviews this pull request.", n)
}

// HeldNow is the wait for a hold on every hand-out at now (quiet hours, a
// plan limit), or false when none holds.
func (l UsageLimits) HeldNow(now time.Time) (Result, bool) {
	if q := l.QuietUntil; q.After(now) {
		return Result{Status: Wait, Why: QuietHours, Reason: quietSentence(q)}, true
	}
	if p := l.PlanHeldUntil; p.After(now) {
		return Result{Status: Wait, Why: PlanLimit, Reason: planSentence(l.PlanWindow, p)}, true
	}
	return Result{}, false
}

// heldNew is the wait for a new task of tier while a plan window is nearly
// used, or false when none waits: a fix, a review and the claims in hand go
// on (docs/design/resume/README.md, section 6; #1475).
func (h *handOut) heldNew(tier string) (Result, bool) {
	if h == nil {
		return Result{}, false
	}
	until, percent, held := h.limits.PlanSlow.HoldsNew(tier == TierStrong, h.now)
	if !held {
		return Result{}, false
	}
	what := "task"
	if percent == usage.SlowPercent {
		what = "big task"
	}
	return Result{Status: Wait, Why: PlanLimit, Reason: fmt.Sprintf("Your agents' plan is %d%% used, so no new %s is handed out and the work in progress can finish. Stop now; new work starts again at %s.", percent, what, clock(until))}, true
}

// withoutHeld is tasks without those that wait for a plan window that is
// nearly used (heldNew). wait is the answer when that leaves none.
func (h *handOut) withoutHeld(tasks []Task) (left []Task, wait Result, none bool) {
	if h == nil || h.limits.PlanSlow == (usage.PlanSlow{}) {
		return tasks, Result{}, false
	}
	for _, t := range tasks {
		res, held := h.heldNew(t.Tier)
		if !held {
			left = append(left, t)
			continue
		}
		wait = res
	}
	return left, wait, len(left) == 0 && len(tasks) > 0
}

// HoldAnswer is the wait for a hand-out of w that doesn't fit hold: its
// code (usage_budget or usage_pace) and sentence, with no amounts for a
// shared budget.
func (l UsageLimits) HoldAnswer(hold usage.Hold, w Reservation) Result {
	b := BudgetLimit{BudgetState: hold.Budget}
	for _, x := range l.Budgets {
		if x.Level == hold.Budget.Level && x.Name == hold.Budget.Name && x.Tier == hold.Budget.Tier {
			b = x
			break
		}
	}
	why := cmp.Or(hold.Why, UsageBudget)
	if why == UsagePace {
		return Result{Status: Wait, Why: UsagePace, Reason: paceSentence(b, hold.Until)}
	}
	return Result{Status: Wait, Why: UsageBudget, Reason: budgetSentence(b, w, hold.Until)}
}

// States are the budgets' states, as usage.Fits takes them.
func (l UsageLimits) States() []usage.BudgetState {
	out := make([]usage.BudgetState, len(l.Budgets))
	for i, b := range l.Budgets {
		out[i] = b.BudgetState
	}
	return out
}

// ReviewReservation is what a reviewer run's review hand-out of pull
// request pr reserves (docs/design/usage/README.md, "A review hand-out"):
// one review estimate at the asking agent's tier (MaxTierFrom ctx), the
// stored estimate's high end, or the fixed default when none is kept or
// the estimates can't be read. A review is work in flight (Finishing).
func (r *Router) ReviewReservation(ctx context.Context, repo, agent string, pr int) Reservation {
	now := r.now()
	tier := usage.WorkTier(MaxTierFrom(ctx), TierStandard)
	high := usage.EstimateFor(usage.Features{Role: usage.RoleReview, Tier: tier}, nil, now).High
	if r.Estimates != nil {
		rctx, cancel := context.WithTimeout(ctx, estimateRead)
		defer cancel()
		if rows, err := r.Estimates(rctx, repo); err == nil {
			for _, row := range rows {
				if row.Role == usage.RoleReview && row.Tier == tier && row.Group == stats.EstimateByTier {
					high = row.Estimate.High
					break
				}
			}
		}
	}
	return Reservation{Agent: agent, PR: pr, Kind: usage.ReserveReview, Tier: tier, HighEnd: high, Finishing: true}
}

// IsUsageCode says whether why is one of UsageCodes.
func IsUsageCode(why string) bool { return slices.Contains(UsageCodes, why) }

// SkipBudget is the Skip.Kind of a ready task passed over while a usage
// budget is tight because it wouldn't fit and a smaller one does: it is
// recorded as task_held "budget".
const SkipBudget = "budget"

// HandOutUsage is what the router reads and writes for the usage limits
// on hand-outs. The server sets it (Router.Usage) when usage is kept in
// the database; nil hands out as before.
type HandOutUsage interface {
	// Limits reads the usage limits in force for repo at now, fresh (never
	// from a page's copy). A zero UsageLimits (On false) is no limit in
	// force. An error hands nothing out (fail closed).
	Limits(ctx context.Context, repo string, now time.Time) (UsageLimits, error)
	// Reserve reserves want for its claim inside the claim's own
	// transaction tx (lease.Within), checking every budget of limits'
	// Chain fresh under the budget levels' locks. When it doesn't fit, held
	// is true with the hold and nothing is written; the router then refuses
	// the claim.
	Reserve(ctx context.Context, tx any, repo string, limits UsageLimits, want Reservation) (hold usage.Hold, held bool, err error)
}

// UsageLimits are a repository's usage limits in force now.
type UsageLimits struct {
	// On is true when usage limits are in force (settings at levels on):
	// every hand-out reserves, even with no budget set (its reservation is
	// still counted).
	On bool
	// QuietUntil is when quiet hours end; zero when now isn't quiet.
	QuietUntil time.Time
	// PlanHeldUntil is until when a reported plan window holds hand-outs
	// (zero: none does), and PlanWindow that window's name as reported
	// (e.g. five_hour).
	PlanHeldUntil time.Time
	PlanWindow    string
	// PlanSlow is until when new tasks wait for a plan window that is nearly
	// used (dispatch.PlanSlowOf); work in flight goes on.
	PlanSlow usage.PlanSlow
	// Budgets are every budget in the repository's chain, as read now;
	// Chain the same budgets as the reserving transaction checks them
	// again (in the same order).
	Budgets []BudgetLimit
	Chain   []store.ReserveBudget
	// At is when they were read: the time of the decision.
	At time.Time
}

// Holding is l without the budgets that only tell people when they
// are full (settings.ReachedNotify): they hold no hand-out and reserve
// nothing, so neither the check nor the reserving transaction sees them.
// Budgets and Chain go one for one; when they don't, nothing is left out
// (fail closed).
func (l UsageLimits) Holding() UsageLimits {
	if len(l.Budgets) != len(l.Chain) {
		return l
	}
	hold, notify, _ := dispatch.SplitNotify(l.Chain, l.Chain)
	if len(notify) == 0 {
		return l
	}
	l.Budgets, _, _ = dispatch.SplitNotify(l.Chain, l.Budgets)
	l.Chain = hold
	return l
}

// BudgetLimit is one budget of a repository's chain as read now.
type BudgetLimit struct {
	usage.BudgetState
	// Of names the level of a shared budget for people, e.g. "organization
	// mergepace"; empty for the repository's own budget.
	Of string
}

// Reservation is what one hand-out reserves.
type Reservation struct {
	// Agent is the asking agent's name; its start ID, when it ends with
	// one, is its run's.
	Agent string
	// ClaimID is the new claim's; TakeOver the claims it takes over (their
	// open reservations move to it).
	ClaimID  string
	TakeOver []string
	// Task is the task's ref; PR the pull request of a review hand-out
	// (0 for a task).
	Task string
	PR   int
	// Kind is usage.ReserveTask, or usage.ReserveFix for a fix round
	// (requested changes, failing CI, the fix-main task).
	Kind string
	// Tier is the tier of the work (usage.WorkTier).
	Tier string
	// HighEnd is the estimate's high end.
	HighEnd int64
	// Finishing is work in flight (a fix round): it may use a budget's
	// reserve and isn't spread.
	Finishing bool
}

// tightLeft is when a budget counts as tight: under a quarter of it left.
const tightLeft = 4

// readyLong is how long a task has to be ready to keep its normal order
// while a budget is tight, so big tasks aren't starved.
const readyLong = 24 * time.Hour

// handOut is what one next_task or claim_task call knows about the usage
// limits: read once, outside the repository's lock.
type handOut struct {
	limits UsageLimits
	// rows are the repository's stored estimates; nil when none are kept
	// (each task then has the fixed default).
	rows  []stats.EstimateRow
	agent string
	// maxTier is the asking agent's launcher tier ("" when not known).
	maxTier string
	now     time.Time
	// unread: the limits couldn't be read, so nothing new is handed out
	// (a claim already held is still renewed).
	unread bool
}

// errUsageHeld refuses a claim whose reservation didn't fit, inside its
// change, so nothing is saved.
type errUsageHeld struct{ hold usage.Hold }

func (e *errUsageHeld) Error() string { return "the hand-out doesn't fit a usage budget" }

// readHandOut reads repo's usage limits for one hand-out. nil, nil when
// none are in force (Router.Usage unset, or limits off): hand out as
// before. An error when they can't be read: nothing is handed out.
func (r *Router) readHandOut(ctx context.Context, repo, agent string) (*handOut, error) {
	if r.Usage == nil {
		return nil, nil
	}
	now := r.now()
	l, err := r.Usage.Limits(ctx, repo, now)
	if err != nil {
		return nil, err
	}
	if !l.On {
		return nil, nil
	}
	if l.At.IsZero() {
		l.At = now
	}
	l = l.Holding()
	h := &handOut{limits: l, agent: agent, maxTier: MaxTierFrom(ctx), now: now}
	if r.Estimates != nil {
		rctx, cancel := context.WithTimeout(ctx, estimateRead)
		defer cancel()
		// Without them each task reserves its tier's fixed default, as its
		// answer's estimate would show.
		if rows, err := r.Estimates(rctx, repo); err == nil {
			h.rows = rows
		} else {
			r.logger().Warn("route: couldn't read the usage estimates; hand-outs reserve the fixed defaults", "repo", repo, "err", err)
		}
	}
	return h, nil
}

// usageUnread is the answer when the usage limits can't be read: nothing
// is handed out until they are.
func usageUnread() Result {
	return Result{Status: Wait, Reason: "Mergepace couldn't read this repository's usage limits just now. Try again in a minute."}
}

// held is the answer for a hold that applies to every hand-out (quiet
// hours, a plan limit), or false when none does.
func (h *handOut) held() (Result, bool) {
	if h == nil {
		return Result{}, false
	}
	if h.unread {
		return usageUnread(), true
	}
	return h.limits.HeldNow(h.now)
}

// workTier is the tier work on a task of taskTier counts under.
func (h *handOut) workTier(taskTier string) string {
	return usage.WorkTier(h.maxTier, cmp.Or(taskTier, TierStandard))
}

// taskHigh is what a hand-out of a task of tier with paths reserves: the
// high end of the estimate its answer shows.
func (h *handOut) taskHigh(tier string, paths []string) int64 {
	return pickEstimate(h.rows, cmp.Or(tier, TierStandard), paths, h.now).High
}

// fixHigh is what a fix round of a task of tier reserves: the stored
// estimate of a fix round at that tier, or the fixed default.
func (h *handOut) fixHigh(tier string) int64 {
	tier = cmp.Or(tier, TierStandard)
	for _, row := range h.rows {
		if row.Role == usage.RoleFix && row.Tier == tier && row.Group == stats.EstimateByTier {
			return row.Estimate.High
		}
	}
	return usage.EstimateFor(usage.Features{Role: usage.RoleFix, Tier: tier}, nil, h.now).High
}

// forTask is the reservation a hand-out of t makes: a fix round
// (Finishing) when fix is true, else new work.
func (h *handOut) forTask(t Task, fix bool) Reservation {
	w := Reservation{Agent: h.agent, Task: t.Ref, Kind: usage.ReserveTask, Tier: h.workTier(t.Tier), HighEnd: h.taskHigh(t.Tier, t.Paths)}
	if fix {
		w.Kind, w.HighEnd, w.Finishing = usage.ReserveFix, h.fixHigh(t.Tier), true
	}
	return w
}

// states is the budgets' states.
func (h *handOut) states() []usage.BudgetState { return h.limits.States() }

// tight says whether a budget work of tier must fit has under a quarter
// of it left.
func (h *handOut) tight(tier string) bool {
	for _, b := range h.limits.Budgets {
		if b.Amount <= 0 || !budgetCovers(b.Tier, tier) {
			continue
		}
		if float64(b.Amount-b.Counted) < float64(b.Amount)/tightLeft {
			return true
		}
	}
	return false
}

// budgetCovers says whether work of tier must fit a budget for want ("":
// all work), as usage.Fits matches them: work of a tier that isn't known
// must fit every budget.
func budgetCovers(want, tier string) bool {
	if want == "" || want == tier {
		return true
	}
	switch tier {
	case TierLight, TierStandard, TierStrong:
		return false
	}
	return true
}

// order puts tasks in the order a tight budget hands them out in: among
// ready tasks of the same priority, those that fit go first, smallest
// estimate first, except tasks ready for readyLong or more, which keep
// their normal order (ahead, as the oldest). Order never crosses
// priorities and never changes a tier. A task held back because it
// wouldn't fit while one of its group does is in deferred (its group's key).
// With no tight budget, tasks are as they were.
func (h *handOut) order(tasks []Task) (out []Task, deferred map[string]string) {
	if h == nil || len(h.limits.Budgets) == 0 {
		return tasks, nil
	}
	states := h.states()
	out = make([]Task, 0, len(tasks))
	for i := 0; i < len(tasks); {
		j := i + 1
		for j < len(tasks) && sameGroup(tasks[i], tasks[j]) {
			j++
		}
		group := tasks[i:j]
		i = j
		tight := false
		for _, t := range group {
			if h.tight(h.workTier(t.Tier)) {
				tight = true
				break
			}
		}
		if !tight {
			out = append(out, group...)
			continue
		}
		var old, fit, rest []Task
		high := map[string]int64{}
		for _, t := range group {
			if !t.Order.IsZero() && h.now.Sub(t.Order) >= readyLong {
				old = append(old, t)
				continue
			}
			high[t.Ref] = h.taskHigh(t.Tier, t.Paths)
			if _, ok := usage.Fits(states, h.workTier(t.Tier), high[t.Ref], true, h.now); ok {
				fit = append(fit, t)
			} else {
				rest = append(rest, t)
			}
		}
		slices.SortStableFunc(fit, func(a, b Task) int { return cmp.Compare(high[a.Ref], high[b.Ref]) })
		if len(fit) > 0 {
			for _, t := range rest {
				if deferred == nil {
					deferred = map[string]string{}
				}
				deferred[t.Ref] = groupKey(t)
			}
		}
		out = append(append(append(out, old...), fit...), rest...)
	}
	return out, deferred
}

// sameGroup says whether a and b are ready tasks of the same priority and
// focus label (and both late or both not: docs and release-notes tasks go
// after the rest).
func sameGroup(a, b Task) bool {
	return a.Priority == b.Priority && a.focus == b.focus && a.late == b.late
}

func groupKey(t Task) string { return fmt.Sprintf("%d/%d/%t", t.Priority, t.focus, t.late) }

// eachGroup sorts tasks by sort within each run of one group (sameGroup),
// so no sort crosses a priority or the focus order. It returns a new list.
func eachGroup(tasks []Task, sort func(group []Task) []Task) []Task {
	out := make([]Task, 0, len(tasks))
	for i := 0; i < len(tasks); {
		j := i + 1
		for j < len(tasks) && sameGroup(tasks[i], tasks[j]) {
			j++
		}
		out = append(out, sort(tasks[i:j])...)
		i = j
	}
	return out
}

// budgetSkips are the task_held "budget" skips for handing out t: the
// tasks of its group held back because they wouldn't fit.
func budgetSkips(t Task, deferred map[string]string, tasks []Task) []Skip {
	if _, self := deferred[t.Ref]; self || len(deferred) == 0 {
		return nil
	}
	var out []Skip
	for _, d := range tasks {
		if g, ok := deferred[d.Ref]; ok && g == groupKey(t) {
			out = append(out, Skip{Task: d.Ref, With: "it wouldn't fit the usage budget now; a smaller task went first", Kind: SkipBudget})
		}
	}
	return out
}

// within is the lease.Within that reserves w for the claim being granted
// (or taking others over): a reservation that doesn't fit refuses the
// claim with errUsageHeld, so neither is saved.
func (r *Router) within(repo string, limits UsageLimits, w Reservation) lease.Within {
	return func(ctx context.Context, tx any, granted lease.Lease, from []lease.Lease) error {
		w.ClaimID = granted.ID
		w.TakeOver = nil
		for _, l := range from {
			w.TakeOver = append(w.TakeOver, l.ID)
		}
		hold, isHeld, err := r.Usage.Reserve(ctx, tx, repo, limits, w)
		if err != nil {
			return err
		}
		if isHeld {
			return &errUsageHeld{hold: hold}
		}
		return nil
	}
}

// withinFor is within for h's hand-outs; nil when no limits are in force.
func (r *Router) withinFor(h *handOut, repo string, w Reservation) lease.Within {
	if h == nil {
		return nil
	}
	return r.within(repo, h.limits, w)
}

// usageRefused turns a claim refused for its reservation into the answer:
// wait with the hold's code and sentence. A claim on a database that can't
// reserve (claims kept in memory) waits too. ok is false for any other
// error.
func (h *handOut) usageRefused(err error, w Reservation) (Result, bool) {
	if h == nil {
		return Result{}, false
	}
	var e *errUsageHeld
	switch {
	case errors.As(err, &e):
		return h.holdAnswer(e.hold, w), true
	case errors.Is(err, lease.ErrNoTransaction):
		return Result{Status: Wait, Reason: "Mergepace can't reserve usage for this task until its database is connected. Try again in a minute."}, true
	}
	return Result{}, false
}

// holdAnswer is the wait for a hand-out of w that doesn't fit hold.
func (h *handOut) holdAnswer(hold usage.Hold, w Reservation) Result {
	return h.limits.HoldAnswer(hold, w)
}

// clock is a time in an answer: "14:20 UTC".
func clock(t time.Time) string { return t.UTC().Format("15:04") + " UTC" }

// startsAgain ends a hold's sentence: when work starts again.
func startsAgain(at time.Time, what string) string {
	if at.IsZero() {
		return "Stop now; " + what + " once work in progress finishes."
	}
	return "Stop now; " + what + " about " + clock(at) + "."
}

// budgetSentence is the usage_budget sentence: with amounts for the
// repository's own budget, none for a shared one (a level above the
// repository), whose amounts agents never see.
func budgetSentence(b BudgetLimit, w Reservation, until time.Time) string {
	again := startsAgain(until, "work starts again")
	if b.Of != "" || !b.Visible {
		return fmt.Sprintf("A shared usage budget of %s is nearly used. %s", cmp.Or(b.Of, "a level above this repository"), again)
	}
	left := b.Amount - b.Counted
	if !w.Finishing {
		left -= b.Reserve
	}
	next := "task"
	if w.Kind == usage.ReserveReview {
		next = "review"
	}
	return fmt.Sprintf("This repository's usage budget (%s) has about %s left; the next %s needs about %s. %s",
		b.Name, usage.Short(max(0, left)), next, usage.Short(max(0, w.HighEnd)), again)
}

// paceSentence is the usage_pace sentence. It names the budget's window,
// never its amounts.
func paceSentence(b BudgetLimit, until time.Time) string {
	over := "its window"
	switch b.Name {
	case "weekly":
		over = "the week"
	case "daily":
		over = "the day"
	}
	name := "The " + b.Name + " budget"
	if b.Of != "" || !b.Visible {
		name = "A shared usage budget of " + cmp.Or(b.Of, "a level above this repository")
	}
	return fmt.Sprintf("%s is being spread over %s. %s", name, over, startsAgain(until, "the next task can start"))
}

// quietSentence is the quiet_hours sentence.
func quietSentence(until time.Time) string {
	return "No new work until " + clock(until) + " (quiet hours). Stop now."
}

// planSentence is the plan_limit sentence.
func planSentence(window string, until time.Time) string {
	limit := "a usage limit"
	if window == usage.FiveHourWindow {
		limit = "its 5-hour limit"
	}
	return "Your agents' plan reported " + limit + " nearly used. Stop now; work starts again at " + clock(until) + "."
}

// handedOutTier is the tier of task ref for a claim_task: the cached task
// list's, standard when it isn't there.
func (r *Router) handedOutTier(repo, ref string) string {
	return cmp.Or(r.cachedTier(repo, ref), TierStandard)
}
