package dispatch

// Usage in the dispatcher (docs/design/usage/README.md, "The dispatcher"):
// the runner gathers the usage facts fresh for each run, so Decide stays
// pure, and records every start in the reserving transaction so two
// server copies can't both start work that fits only once.

import (
	"context"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/duework"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/usage"
)

const (
	// planReportsSince is how far back the runner reads reports that may
	// hold starts: a plan window is at most a week long.
	planReportsSince = time.Duration(settings.MaxRollingHours) * time.Hour
	// wakeSpread keeps repositories whose budgets free at the same moment
	// (a fixed window's reset) from all running at that instant: each wakes
	// up to this much later, by its Offset.
	wakeSpread = 5 * time.Second
	// maxWakes caps the pending wake-ups the runner remembers.
	maxWakes = 10000
)

// UsageChain is a repository's usage settings in force, read fresh by the
// caller for each run (nothing from a page cache). Its zero value means no
// usage limits: nothing is reserved and nothing is held for usage.
type UsageChain struct {
	// Off is true while usage limits aren't in force at all (settings at
	// levels are off): starts are recorded as before.
	Off bool
	// Budgets are every budget in the repository's chain, top first.
	Budgets []store.ReserveBudget
	// QuietHours are the UTC hours with no starts.
	QuietHours settings.QuietHours
	// PlanPercent is the plan window use at which starts hold (0: the
	// default). PlanLevels are the levels above the repository whose
	// repositories' reports hold this one too ("holds all").
	PlanPercent int
	PlanLevels  []store.BudgetLevel
}

// UsageStore is what the runner reads and writes for usage. *store.DB has
// these methods; wrap it to do more after a start is saved.
type UsageStore interface {
	// BudgetStates reads every budget's state now, fresh.
	BudgetStates(ctx context.Context, chain store.ReserveChain) ([]usage.BudgetState, error)
	// AddStartReserved records a start and its reservation in one
	// transaction; a reservation that doesn't fit records nothing
	// (Reserved.Held).
	AddStartReserved(ctx context.Context, s launcher.Start, chain store.ReserveChain, item store.ReserveItem) (store.Reserved, error)
	// PlanReports reads the reports with a plan window from repo and from
	// the repositories under levels, received since since.
	PlanReports(ctx context.Context, repo string, levels []store.BudgetLevel, since time.Time) ([]store.UsageReport, error)
	// UsageEstimates reads the stored estimates of repos.
	UsageEstimates(ctx context.Context, repos []string) ([]store.UsageEstimate, error)
}

// usageRun is one run's usage: the chain it reads, and the facts it
// gathered from it.
type usageRun struct {
	chain UsageChain
	facts UsageFacts
	// est is the estimate a start of each rule reserves (the facts'
	// Estimate), kept to reserve the same amount.
	est map[Rule]int64
}

// gatherUsage reads repo's usage chain and the facts Decide needs, fresh.
// It returns nil, nil when usage limits aren't in force. An error means
// something couldn't be read: the run starts nothing (fail closed).
func (r *Runner) gatherUsage(ctx context.Context, repo string, now time.Time) (*usageRun, error) {
	if r.UsageChain == nil || r.Usage == nil {
		return nil, nil
	}
	chain, err := r.UsageChain(ctx, repo)
	if err != nil {
		return nil, fmt.Errorf("Couldn't read the usage settings of %s: %w", repo, err)
	}
	if chain.Off {
		return nil, nil
	}
	// A budget that only tells people when it is full never holds a start:
	// it is left out of what starts are checked and reserved against.
	if hold, _, ok := SplitNotify(chain.Budgets, chain.Budgets); ok {
		chain.Budgets = hold
	}
	u := &usageRun{chain: chain}
	states, err := r.Usage.BudgetStates(ctx, store.ReserveChain{Repo: repo, Budgets: chain.Budgets, Now: now})
	if err != nil {
		return nil, fmt.Errorf("Couldn't read the usage budgets of %s: %w", repo, err)
	}
	for _, s := range states {
		u.facts.Budgets = append(u.facts.Budgets, BudgetState{Level: s.Level, Name: s.Name, Tier: s.Tier, Amount: s.Amount,
			Counted: s.Counted, PaceRoom: s.PaceRoom, Reserve: s.Reserve, FreesAt: s.FreesAt, Visible: s.Visible})
	}
	u.facts.QuietUntil = QuietUntil(chain.QuietHours, now)
	reports, err := r.Usage.PlanReports(ctx, repo, chain.PlanLevels, now.Add(-planReportsSince))
	if err != nil {
		return nil, fmt.Errorf("Couldn't read the plan reports of %s: %w", repo, err)
	}
	u.facts.PlanHeldUntil = planHeldUntil(repo, chain, reports, now)
	stops, _ := r.Usage.(StopReader)
	if u.facts.PlanSlow, err = PlanSlowOf(ctx, stops, repo, chain, reports, now); err != nil {
		return nil, fmt.Errorf("Couldn't read the earlier stops at the plan limit of %s: %w", repo, err)
	}
	rows, err := r.Usage.UsageEstimates(ctx, []string{repo})
	if err != nil {
		return nil, fmt.Errorf("Couldn't read the usage estimates of %s: %w", repo, err)
	}
	u.est = ruleEstimates(rows, now)
	u.facts.Estimate = u.est
	return u, nil
}

// SplitNotify splits items, which go one for one with chain's budgets, into
// those of the budgets that hold new starts when full and those that only
// tell people ("only tell me", settings.ReachedNotify). Only a budget that
// says notify exactly is left out of the holding ones: anything else holds.
// ok is false when items and chain don't match one for one; nothing is then
// left out, so a mismatch holds (fail closed).
func SplitNotify[T any](chain []store.ReserveBudget, items []T) (hold, notify []T, ok bool) {
	if len(chain) != len(items) {
		return items, nil, false
	}
	for i, b := range chain {
		if b.Budget.Budget.Notifies() {
			notify = append(notify, items[i])
		} else {
			hold = append(hold, items[i])
		}
	}
	return hold, notify, true
}

// ReachedStates are the budgets of states that are full: all of the
// budget's amount is counted (reports, assumed usage and open
// reservations).
func ReachedStates(states []usage.BudgetState) []usage.BudgetState {
	var out []usage.BudgetState
	for _, s := range states {
		if s.Amount > 0 && s.Counted >= s.Amount {
			out = append(out, s)
		}
	}
	return out
}

// QuietUntil is when quiet hours q end, counting from now: zero when now
// is not in a quiet hour. Hours are UTC. When every hour of the week is
// quiet it is a week away (starts don't resume until someone changes it).
func QuietUntil(q settings.QuietHours, now time.Time) time.Time {
	now = now.UTC()
	hour := now.Truncate(time.Hour)
	quiet := func(t time.Time) bool {
		return q.Quiet(settings.Weekdays[(int(t.Weekday())+6)%7], t.Hour())
	}
	if !quiet(hour) {
		return time.Time{}
	}
	for i := 1; i <= 7*24; i++ {
		if t := hour.Add(time.Duration(i) * time.Hour); !quiet(t) {
			return t
		}
	}
	return hour.Add(7 * 24 * time.Hour)
}

// planScope is the scope a repository's own plan holds are filed under;
// level scopes are the level's kind and key.
func planScope(repo string) string { return "repo:" + strings.ToLower(repo) }

func levelScope(l store.BudgetLevel) string { return l.Kind + ":" + strings.ToLower(l.Key) }

// planHeldUntil is until when reported plan windows hold repo's starts:
// the reports of repo itself, and those of repositories under a level of
// the chain's PlanLevels (that level holds all of its repositories).
func planHeldUntil(repo string, c UsageChain, reports []store.UsageReport, now time.Time) time.Time {
	percent := c.PlanPercent
	if percent == 0 {
		percent = settings.DefaultPlanLimitPercent
	}
	scopes := []string{planScope(repo)}
	for _, l := range c.PlanLevels {
		scopes = append(scopes, levelScope(l))
	}
	var holds []usage.PlanHold
	for _, rep := range reports {
		own := strings.EqualFold(rep.Report.Repo, repo)
		held := scopes
		if !own {
			held = scopes[1:] // another repository holds only through a shared level
		}
		if h, ok := usage.NewPlanHold(rep.Report, rep.ReceivedAt, percent, held); ok {
			holds = append(holds, h)
		}
	}
	return usage.PlanHeldUntil(holds, scopes, now)
}

// ruleEstimates is what the next start of each rule reserves: the setup
// plus the high end of the estimate for its kind of work (the stored
// estimate of its role at the standard tier, as the next task's would be
// without knowing it; the fixed default when none is kept).
func ruleEstimates(rows []store.UsageEstimate, now time.Time) map[Rule]int64 {
	tier := string(TierStandard)
	high := func(role string) int64 {
		for _, e := range rows {
			if e.Role == role && e.Tier == tier && e.Group == store.EstimateGroupTier {
				return int64(math.Ceil(e.P80))
			}
		}
		return usage.EstimateFor(usage.Features{Role: role, Tier: tier}, nil, now).High
	}
	setup := high(usage.RoleSetup)
	out := map[Rule]int64{}
	for _, rule := range []Rule{RuleFixMain, RuleReview, RuleReviewKind, RuleMerge, RuleChanges, RuleCIFailing, RuleConflict, RuleChecks, RuleNewWork,
		RulePlanner, RulePlan, RuleIdea, RuleFollowUps, RuleRunway, RulePaths, RuleImprover, RuleQA, RuleSecurity, RuleTriage} {
		out[rule] = setup + high(ruleRole(rule))
	}
	return out
}

// ruleRole is the kind of estimate a rule's start reserves.
func ruleRole(rule Rule) string {
	switch rule {
	case RuleReview, RuleReviewKind:
		return usage.RoleReview
	case RuleMerge:
		return usage.RoleMerger
	case RuleFixMain, RuleChanges, RuleCIFailing, RuleConflict, RuleChecks:
		return usage.RoleFix
	}
	return usage.RoleBuilder
}

// ruleKind is the kind a rule's reservation is filed under.
func ruleKind(rule Rule) string {
	switch rule {
	case RuleReview, RuleReviewKind:
		return usage.ReserveReview
	case RuleMerge:
		return usage.ReserveMerger
	case RuleFixMain, RuleChanges, RuleCIFailing, RuleConflict, RuleChecks:
		return usage.ReserveFix
	}
	return usage.ReserveTask
}

// finishing says whether a rule's start is work in flight, which may use a
// budget's reserve and isn't spread: everything but new work and the
// planner's and improver's starts.
func finishing(rule Rule) bool {
	switch rule {
	case RuleNewWork, RulePlanner, RulePlan, RuleIdea, RuleFollowUps, RuleRunway, RulePaths, RuleImprover, RuleQA, RuleSecurity, RuleTriage:
		return false
	}
	return true
}

// reservation is the item that reserves a start's estimate.
func (u *usageRun) reservation(req StartRequest, l launcher.Launcher) store.ReserveItem {
	return store.ReserveItem{
		Task: req.Task, PR: req.PR,
		Kind:      ruleKind(req.Rule),
		Tier:      usage.WorkTier(launcher.TierOf(l), string(req.Tier)),
		HighEnd:   u.est[req.Rule],
		Finishing: finishing(req.Rule),
	}
}

// heldAtWrite is the hold for a start Decide asked for that no longer fits
// when it was written: the same code and words Decide uses.
func heldAtWrite(repo string, req StartRequest, h usage.Hold) Hold {
	x := Hold{Role: req.Role, PR: req.PR, Task: req.Task, Resets: h.Until}
	name := h.Budget.Name
	if h.Why == usage.WhyUsagePace {
		x.Code = HoldUsagePace
		x.Why = fmt.Sprintf("No new builder is started for %s: the %s usage budget is spread over its window and this task is above what is free now.", repo, name)
		return x
	}
	x.Code = HoldUsageBudget
	x.Why = fmt.Sprintf("No %s is started for %s: it wouldn't fit the %s usage budget. Starts resume as the budget frees up.", req.Role, repo, name)
	return x
}

// startHint is the sentence about the estimate that goes with a start's
// reason, as a hint only ("about 120k tokens").
func startHint(estimate int64) string {
	if estimate <= 0 {
		return ""
	}
	return fmt.Sprintf("This task is estimated at about %s tokens.", usage.Short(estimate))
}

// withHint adds the estimate's hint to reason, once.
func withHint(reason string, estimate int64) string {
	h := startHint(estimate)
	if h == "" || strings.Contains(reason, h) {
		return reason
	}
	if reason == "" {
		return h
	}
	return reason + " " + h
}

// wakeAt asks for a run of repo at at (jittered by the repository's
// Offset), besides the minute tick, so work held for usage resumes when a
// budget frees up, quiet hours end or a plan window resets. Only the
// earliest pending wake of a repository is kept. It does nothing while
// Loop isn't running.
func (r *Runner) wakeAt(repo string, at, now time.Time) {
	if at.IsZero() || !at.After(now) {
		return
	}
	at = at.Add(time.Duration(float64(wakeSpread) * float64(Offset(repo)) / float64(time.Minute)))
	key := strings.ToLower(repo)
	requests := r.Background == duework.Requests
	r.mu.Lock()
	if !requests && (r.loopCtx == nil || r.loopCtx.Err() != nil) {
		r.mu.Unlock()
		return
	}
	if cur, ok := r.wakes[key]; ok && !cur.at.After(at) {
		r.mu.Unlock()
		return // an earlier wake is already waiting
	}
	if r.wakes == nil {
		r.wakes = map[string]*wake{}
	}
	if len(r.wakes) >= maxWakes && r.wakes[key] == nil {
		r.mu.Unlock()
		return // the minute tick still runs the repository
	}
	if cur := r.wakes[key]; cur != nil && cur.timer != nil {
		cur.timer.Stop()
	}
	w := &wake{at: at}
	if !requests {
		w.timer = time.AfterFunc(at.Sub(now), func() {
			r.mu.Lock()
			if r.wakes[key] == w {
				delete(r.wakes, key)
			}
			r.mu.Unlock()
			r.schedule(repo, 0)
		})
	}
	r.wakes[key] = w
	r.mu.Unlock()
	if requests {
		r.wake(JobUsage, repo) // saved as a due time, not a timer
	}
}

// usageDue is JobUsage's run: runs repo once its pending wake-up (held
// usage freeing up) is due, and says when the next one is.
func (r *Runner) usageDue(ctx context.Context, repo string, now time.Time) (time.Time, error) {
	key := strings.ToLower(repo)
	r.mu.Lock()
	w := r.wakes[key]
	if w == nil {
		r.mu.Unlock()
		return time.Time{}, nil
	}
	if w.at.After(now) {
		r.mu.Unlock()
		return w.at, nil
	}
	delete(r.wakes, key)
	r.mu.Unlock()
	err := r.runNow(ctx, repo)
	r.wake(JobBackstop, repo) // its pace starts again from this run
	r.mu.Lock()
	var next time.Time
	if w := r.wakes[key]; w != nil {
		next = w.at // a new wake set by the run
	}
	r.mu.Unlock()
	return next, err
}

// wake is a pending wake-up of one repository.
type wake struct {
	at    time.Time
	timer *time.Timer
}

// stopWakes drops every pending wake-up (Loop is ending).
func (r *Runner) stopWakes() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for k, w := range r.wakes {
		if w.timer != nil {
			w.timer.Stop()
		}
		delete(r.wakes, k)
	}
}

// factsOrZero is the run's usage facts; the zero value (nothing limited)
// when usage limits aren't in force.
func (u *usageRun) factsOrZero() UsageFacts {
	if u == nil {
		return UsageFacts{}
	}
	return u.facts
}

// addStart records rec before it is sent. With usage limits in force it
// reserves the start's estimate in the same transaction, re-checked
// against every budget under the database's locks: a start that no longer
// fits records nothing and returns the hold. Without them it is
// Store.AddStart. A start ID already used gives store.ErrStartIDTaken.
func (r *Runner) addStart(ctx context.Context, rec launcher.Start, l launcher.Launcher, req StartRequest, u *usageRun) (*usage.Hold, error) {
	if u == nil {
		return nil, r.Store.AddStart(ctx, rec)
	}
	got, err := r.Usage.AddStartReserved(ctx, rec, store.ReserveChain{Repo: rec.Repo, Budgets: u.chain.Budgets, Now: r.now()}, u.reservation(req, l))
	if err != nil {
		return nil, err
	}
	if got.Held {
		return &got.Hold, nil
	}
	return nil, nil
}
