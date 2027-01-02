package dispatch

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/mergepace/mergepace/internal/launcher"
)

// RuleSetup is the rule of the improver start a person's press of the
// button on Setup makes (#6200, launch design, "Setup suggestions"): one run
// that reads the repository and proposes settings. Mergepace never makes
// this start on its own: no Decide rule, no timer, no first-connect start.
// It is the same word as prompts.SetupRule, which picks the run's text
// (TestRuleSetupIsThePromptsRule).
const RuleSetup Rule = "setup"

// SetupStatus is how a press of the Setup button ended.
type SetupStatus string

const (
	// SetupStarted: one setup run was started and recorded.
	SetupStarted SetupStatus = "started"
	// SetupIsWorking: a setup run is still working, so nothing was started.
	SetupIsWorking SetupStatus = "working"
	// SetupBudget: the day's starts are used up; Next says when one is
	// allowed again (zero when that isn't known).
	SetupBudget SetupStatus = "budget"
	// SetupNoConnection: no connection can take the improver role now.
	SetupNoConnection SetupStatus = "no_connection"
	// SetupPaused: starting agents is paused or Watch only; Detail says why.
	SetupPaused SetupStatus = "paused"
	// SetupBusy: another run of the dispatcher holds the repository's lock;
	// pressing again in a minute works.
	SetupBusy SetupStatus = "busy"
	// SetupNotStarted: the start didn't go out (a usage budget, the
	// connection refused it, or nothing could be read). Nothing is lost:
	// pressing again tries again. Detail says why.
	SetupNotStarted SetupStatus = "not_started"
)

// SetupResult is what StartSetup answers.
type SetupResult struct {
	Status SetupStatus
	// StartID is the new start's ID, for SetupStarted.
	StartID string
	// Next is when the day's budget allows a start again (SetupBudget).
	Next time.Time
	// Detail is plain words for SetupPaused and SetupNotStarted.
	Detail string
}

// SetupWorking reports whether one of starts is a setup run that is still
// working at now: recorded, not refused, and either not yet called in
// (within CallInWindow) or called in and still running. It is decided from
// the saved starts alone, so a restart or a second server copy agrees.
func SetupWorking(starts []Start, now time.Time) bool {
	return oneWorking(starts, now, RoleImprover, RuleSetup, "")
}

// oneWorking reports whether one of starts is a run of role with rule (and,
// when task isn't empty, that task) that is still working at now, as
// SetupWorking says.
func oneWorking(starts []Start, now time.Time, role Role, rule Rule, task string) bool {
	for _, s := range starts {
		if s.Role != role || s.Rule != rule || (task != "" && s.Task != task) {
			continue
		}
		if !StartCalledIn(s) && !s.Ended && now.Sub(s.At) < CallInWindow {
			return true
		}
		if StartCalledIn(s) && StartRunning(s, now) {
			return true
		}
	}
	return false
}

// SetupNext is when the day's starts allow one more: the zero time while
// fewer than budget were made in the last BudgetWindow, else when the
// oldest counted one leaves the window. unknown is true when the budget is
// used up but the times aren't known (a list cut at its limit).
func SetupNext(times []time.Time, used, budget int) (next time.Time, unknown bool) {
	if used < budget {
		return time.Time{}, false
	}
	if len(times) == 0 {
		return time.Time{}, true
	}
	sorted := slices.Clone(times)
	slices.SortFunc(sorted, func(a, b time.Time) int { return a.Compare(b) })
	// The start that frees room is the (used-budget+1)th oldest.
	i := used - budget
	if i >= len(sorted) {
		i = len(sorted) - 1
	}
	return sorted[i].Add(BudgetWindow), false
}

// StartSetup is a person's press of Setup's button: it starts one improver
// run with rule setup through the same start path as the dispatcher's own
// starts (a connection that serves the improver role, the day's budget,
// usage limits, the hourly limit, one record per start). It starts nothing
// when one is already working, when the day's starts are used up, when
// starts are paused, or when no connection can take the role: each answer
// says which. The repository's lock is held meanwhile, so two presses (or a
// press and a dispatcher run, in this copy or another) never both start.
func (r *Runner) StartSetup(ctx context.Context, repo string) (SetupResult, error) {
	return r.startOne(ctx, repo, oneStart{Role: RoleImprover, Rule: RuleSetup, Reason: fmt.Sprintf("Mergepace started you: a person pressed Setup's button to have %s read and suggest settings.", repo)})
}

// oneStart is the one run a person's press starts (startOne): its role,
// rule, task (empty when it has none) and the reason it is told.
type oneStart struct {
	Role   Role
	Rule   Rule
	Task   string
	Reason string
}

// startOne starts one run of one.Role with one.Rule for repo, as a person's
// press asks (StartSetup, StartKindFiles, StartDesign). It starts nothing
// while another run with that rule (and task) is working. A planner run
// also counts in the planner's daily limit.
func (r *Runner) startOne(ctx context.Context, repo string, one oneStart) (SetupResult, error) {
	if r.RepoFacts == nil || r.Store == nil || r.Kinds == nil || r.Sealer == nil {
		return SetupResult{}, errors.New("the dispatcher isn't set up: give the Runner its RepoFacts, Store, Kinds and Sealer")
	}
	ctx, cancel := context.WithTimeout(ctx, RunTimeout)
	defer cancel()
	lock := r.takeKept(ctx, repo)
	if lock == nil {
		var ok bool
		var err error
		lock, ok, err = r.Store.TryLockRepo(ctx, repo)
		if err != nil {
			return SetupResult{}, fmt.Errorf("Couldn't take the dispatcher's lock for %s: %w", repo, err)
		}
		if !ok {
			return SetupResult{Status: SetupBusy}, nil
		}
	}
	defer func() {
		if ctx.Err() != nil {
			lock.Unlock()
			return
		}
		r.keepLock(repo, lock)
	}()
	now := r.now()
	if r.Hold != nil {
		if why, _ := r.Hold(repo); why != "" {
			return SetupResult{Status: SetupPaused, Detail: why}, nil
		}
	}
	launchers, err := r.launchersFor(ctx, repo)
	if err != nil {
		return SetupResult{}, fmt.Errorf("Couldn't load the connections of %s: %w", repo, err)
	}
	since := now.Add(-BudgetWindow)
	starts, err := r.Store.RecentStarts(ctx, repo, since)
	if err != nil {
		return SetupResult{}, fmt.Errorf("Couldn't load the recent starts of %s: %w", repo, err)
	}
	poolStarts, err := r.withSharedStarts(ctx, launchers, starts, since)
	if err != nil {
		return SetupResult{}, fmt.Errorf("Couldn't load the starts of the connections %s uses from its organization or project: %w", repo, err)
	}
	decided := decideStarts(starts, r.lastSeen(repo))
	// A press while such a run works starts nothing, whatever else is true.
	if oneWorking(decided, now, one.Role, one.Rule, one.Task) {
		return SetupResult{Status: SetupIsWorking}, nil
	}
	p := r.newPool(repo, launchers, poolStarts, now)
	if r.CodeHostLimits != nil {
		limits, err := r.CodeHostLimits(ctx, repo, since)
		if err != nil {
			return SetupResult{}, fmt.Errorf("Couldn't read which runs of %s hit the code host's API limit: %w", repo, err)
		}
		p.codeHostLimits(starts, limits)
	}
	if err := r.sharedCodeHostLimits(ctx, p, launchers, since); err != nil {
		return SetupResult{}, fmt.Errorf("Couldn't read which runs of the connections %s uses hit the code host's API limit: %w", repo, err)
	}
	p.workersHeld(now)
	if p.usable(now)[one.Role] == 0 {
		return SetupResult{Status: SetupNoConnection}, nil
	}
	facts, err := r.RepoFacts(ctx, repo)
	if err != nil {
		return SetupResult{}, fmt.Errorf("Couldn't read the facts of %s: %w", repo, err)
	}
	budget := facts.DailyStarts
	if budget <= 0 {
		budget = DefaultBudget
	}
	used, times, err := UsedToday(ctx, r.Store, repo, since, starts, p.waitingIDs())
	if err != nil {
		return SetupResult{}, fmt.Errorf("Couldn't count the starts of %s in the last day, so none start now: %w", repo, err)
	}
	if used >= budget {
		next, _ := SetupNext(times, used, budget)
		return SetupResult{Status: SetupBudget, Next: next}, nil
	}
	if res, stop := plannerLimit(one.Role, facts, decided, now); stop {
		return res, nil
	}
	u, err := r.gatherUsage(ctx, repo, now)
	if err != nil {
		return SetupResult{}, err
	}
	req := StartRequest{Role: one.Role, Rule: one.Rule, Task: one.Task, Tier: TierStandard, Reason: one.Reason}
	s, ok := p.pickFor(req, now)
	if !ok {
		return SetupResult{Status: SetupNoConnection}, nil
	}
	held := r.heldLog(repo)
	r.start(ctx, repo, s, req, p, now, nil, u, held)
	// The start function reports nothing: what was saved says what came of it.
	after, err := r.Store.RecentStarts(ctx, repo, now.Add(-time.Minute))
	if err != nil {
		return SetupResult{}, fmt.Errorf("Couldn't read back the start for %s: %w", repo, err)
	}
	for _, st := range after {
		if st.Rule != string(one.Rule) || st.At.Before(now) || st.Role != launcher.Role(one.Role) || (one.Task != "" && st.Task != one.Task) {
			continue
		}
		if st.Result == launcher.ResultFailed || st.Result == launcher.ResultLimited {
			return SetupResult{Status: SetupNotStarted, Detail: "The connection didn't start the run. Agents shows why; fix that, then press the button again."}, nil
		}
		return SetupResult{Status: SetupStarted, StartID: st.ID}, nil
	}
	return SetupResult{Status: SetupNotStarted, Detail: "Nothing was started: a usage limit or the connection's hourly limit holds it back. Agents shows which. Press the button again later."}, nil
}
