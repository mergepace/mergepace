package levels

import (
	"fmt"
	"math"

	"github.com/mergepace/mergepace/internal/settings"
)

// The usage limit settings (docs/design/usage/README.md, "5. Limits"; build
// step U11). They are level settings like the others, with these
// differences:
//   - usage budgets add up: a repository's budgets are every budget at the
//     server, organization, shared and repository, not the nearest level's
//     (see Effective.Budgets). "Only stricter" lets lower levels add
//     budgets but not remove those above; "locked" stops lower levels
//     adding their own;
//   - once any budget is set, a per-run usage limit is required for every
//     role: it can be raised, not turned off.
//
// Only people change level settings. This package writes nothing; no agent
// key, shared token or /mcp tool reaches the settings writes.
const (
	UsageBudgets Setting = "usage_budgets"
	RunMinutes   Setting = "run_minutes"
	RunUsage     Setting = "run_usage"
	RunReviews   Setting = "run_reviews"
	RunTasks     Setting = "run_tasks"
	ReviewRounds Setting = "review_rounds"
	QuietHours   Setting = "quiet_hours"
	BiggestTask  Setting = "biggest_task"
	PlanLimit    Setting = "plan_limit"
	// UseLeftover is "use what's left before the reset": off is the
	// strictest.
	UseLeftover Setting = "use_leftover"
)

// LevelBudget is one budget in force for a repository and the level that
// set it.
type LevelBudget struct {
	Level  Ref             `json:"level"`
	Budget settings.Budget `json:"budget"`
}

// usageDefs are the usage settings, added to defs after the others.
var usageDefs = withWhy([]Def{
	{Setting: UsageBudgets, Name: "Budget", Today: "none: new",
		allowed:     "a list of usage budgets, each with an amount and a period",
		StricterWay: "budgets add up: repositories can add budgets but not remove those above",
		zero:        settings.Budgets(nil), refuse: true, sum: true,
		ok:     func(v any) bool { return v.(settings.Budgets).Validate() == nil },
		strict: func(v any) error { return v.(settings.Budgets).Validate() }},
	{Setting: RunMinutes, Name: "Longest run", Today: "none: new",
		allowed:     fmt.Sprintf("a whole number of minutes from %d to %d", settings.MinRunMinutes, settings.MaxRunMinutes),
		StricterWay: "fewer: repositories can only lower it", zero: 0,
		ok: func(v any) bool {
			n := v.(int)
			return n >= settings.MinRunMinutes && n <= settings.MaxRunMinutes
		},
		fix:     func(any) any { return settings.MinRunMinutes },
		combine: func(floor, v any) any { return min(floor.(int), v.(int)) }, unsetFloor: settings.DefaultRunMinutes},
	{Setting: RunUsage, Name: "Most tokens in one run", Today: "none: new",
		allowed:     "the most usage for each role, as numbers",
		StricterWay: "less for each role: repositories can only lower it", zero: settings.RunUsage(nil), refuse: true,
		ok:      func(v any) bool { return v.(settings.RunUsage).Validate() == nil },
		combine: func(floor, v any) any { return lowerRunUsage(floor.(settings.RunUsage), v.(settings.RunUsage)) }},
	fewerDef(RunReviews, "Reviews in one run", settings.MaxRunReviews, settings.DefaultRunReviews),
	fewerDef(RunTasks, "Tasks in one run", settings.MaxRunTasks, settings.DefaultRunTasks),
	fewerDef(ReviewRounds, "Review rounds", settings.MaxReviewRounds, settings.DefaultReviewRounds),
	{Setting: QuietHours, Name: "Hours", Today: "none: new",
		allowed:     "the hours of each weekday when no agents start, on the clock of a time zone (universal time when none is named)",
		StricterWay: "more hours: repositories can only add", zero: settings.QuietHours(nil), refuse: true,
		// A zone that can't be read is no reason to drop the hours: they
		// count as quiet all day (settings.QuietHours.QuietAt). Only a
		// saved value is checked for the zone's name (why).
		ok:         func(v any) bool { return v.(settings.QuietHours).ValidShape() },
		why:        func(v any) error { return v.(settings.QuietHours).Validate() },
		combine:    func(floor, v any) any { return floor.(settings.QuietHours).Add(v.(settings.QuietHours)) },
		unsetFloor: settings.QuietHours{}},
	{Setting: BiggestTask, Name: "Biggest task", Today: "none: new",
		allowed:     "the biggest task an agent may take, as an amount, and whether bigger tasks wait",
		StricterWay: "smaller, and holding big tasks once a level holds them", zero: settings.BiggestTask{}, refuse: true,
		ok: func(v any) bool { return v.(settings.BiggestTask).Validate() == nil },
		combine: func(floor, v any) any {
			f, b := floor.(settings.BiggestTask), v.(settings.BiggestTask)
			b.Amount = min(b.Amount, f.Amount)
			b.HoldBig = b.HoldBig || f.HoldBig
			return b
		}},
	{Setting: PlanLimit, Name: "Your AI plan limit", Today: "none: new",
		allowed:     "a percent from 1 to 100, and whether it holds all work",
		StricterWay: "a lower percent, and holding all once a level holds all", zero: settings.PlanLimit{}, refuse: true,
		unsetFloor: settings.PlanLimit{Percent: settings.DefaultPlanLimitPercent},
		ok:         func(v any) bool { return v.(settings.PlanLimit).Validate() == nil },
		combine: func(floor, v any) any {
			f, p := floor.(settings.PlanLimit), v.(settings.PlanLimit)
			p.Percent = min(p.Percent, f.Percent)
			p.HoldsAll = p.HoldsAll || f.HoldsAll
			return p
		}},
	{Setting: UseLeftover, Name: "Use what is left before the reset", Today: "none: new",
		allowed:     "true or false",
		StricterWay: "off: repositories can only turn it off", zero: false,
		combine: func(floor, v any) any { return floor.(bool) && v.(bool) }, unsetFloor: false},
}, map[Setting]func(any) error{
	UsageBudgets: func(v any) error { return v.(settings.Budgets).Validate() },
	RunMinutes: func(v any) error {
		return inRange(v.(int), settings.MinRunMinutes, settings.MaxRunMinutes, "Most minutes per run")
	},
	RunUsage:     func(v any) error { return v.(settings.RunUsage).Validate() },
	RunReviews:   func(v any) error { return inRange(v.(int), 1, settings.MaxRunReviews, "Reviews in one run") },
	RunTasks:     func(v any) error { return inRange(v.(int), 1, settings.MaxRunTasks, "Tasks in one run") },
	ReviewRounds: func(v any) error { return inRange(v.(int), 1, settings.MaxReviewRounds, "Review rounds") },
	BiggestTask:  func(v any) error { return v.(settings.BiggestTask).Validate() },
	PlanLimit:    func(v any) error { return v.(settings.PlanLimit).Validate() },
})

// withWhy gives each def its plain-words check, and an ok that agrees with
// it, so a limit has one home.
func withWhy(ds []Def, why map[Setting]func(any) error) []Def {
	for i := range ds {
		if f := why[ds[i].Setting]; f != nil {
			ds[i].why = f
			ds[i].ok = func(v any) bool { return f(v) == nil }
			ds[i].strict = nil
		}
	}
	return ds
}

func inRange(n, lo, hi int, what string) error {
	if n < lo || n > hi {
		return fmt.Errorf("%s must be from %d to %d. Change it.", what, lo, hi)
	}
	return nil
}

// lowerRunUsage is the per-role limits with the lower of each role's
// amounts; a role only one of them limits keeps that limit (off counts as
// no limit).
func lowerRunUsage(a, b settings.RunUsage) settings.RunUsage {
	out := settings.RunUsage{}
	for _, src := range []settings.RunUsage{a, b} {
		for role, n := range src {
			switch cur, ok := out[role]; {
			case !ok || cur == settings.RunUsageOff:
				out[role] = n
			case n != settings.RunUsageOff:
				out[role] = min(cur, n)
			}
		}
	}
	return out
}

// sumBudgets is every budget of the levels in ls that count: those at or
// above a lock (below it they are only kept), each with its level.
func sumBudgets(ls []at) []LevelBudget {
	var out []LevelBudget
	for _, a := range ls {
		if !a.set {
			continue
		}
		for _, b := range a.value.(settings.Budgets) {
			out = append(out, LevelBudget{Level: a.ref, Budget: b})
		}
	}
	return out
}

// Budgets are every usage budget in force for the repository: the server's,
// the organization's, the workspace budgets it counts in and the
// repository's own, top first.
// Work must fit every one. Unlike other settings they are added, never
// replaced by the nearest level's.
func (e Effective) Budgets() []LevelBudget {
	b, _ := e.Get(UsageBudgets).Value.([]LevelBudget)
	return b
}

// Limits are the usage limits in force with their defaults applied.
type Limits struct {
	// RunMinutes is the most minutes per run.
	RunMinutes int
	// RunUsage is the most usage per run for each role that has a limit.
	// Once any budget is set it is required for every role: a role with no
	// value here is limited to twice what its run reserved (RunUsageDefault)
	// and one turned off counts as not set.
	RunUsage settings.RunUsage
	// RunUsageRequired is true when any budget is set.
	RunUsageRequired bool
	// RunReviews is the most reviews per run, ReviewRounds the most review
	// rounds on one task.
	RunReviews, ReviewRounds int
	// RunTasks is the most tasks a builder takes per run.
	RunTasks   int
	QuietHours settings.QuietHours
	// BiggestTask is nil when no biggest task is set.
	BiggestTask *settings.BiggestTask
	PlanLimit   settings.PlanLimit
	UseLeftover bool
}

// Limits reads the usage limits in force, with the design's defaults for
// what no level sets.
func (e Effective) Limits() Limits {
	l := Limits{RunMinutes: settings.DefaultRunMinutes, RunReviews: settings.DefaultRunReviews,
		RunTasks:     settings.DefaultRunTasks,
		ReviewRounds: settings.DefaultReviewRounds, PlanLimit: settings.PlanLimit{Percent: settings.DefaultPlanLimitPercent}}
	if r := e.Get(RunMinutes); r.Set {
		l.RunMinutes = r.Value.(int)
	}
	if r := e.Get(RunReviews); r.Set {
		l.RunReviews = r.Value.(int)
	}
	if r := e.Get(RunTasks); r.Set {
		l.RunTasks = r.Value.(int)
	}
	if r := e.Get(ReviewRounds); r.Set {
		l.ReviewRounds = r.Value.(int)
	}
	if r := e.Get(QuietHours); r.Set {
		l.QuietHours = r.Value.(settings.QuietHours)
	}
	if r := e.Get(BiggestTask); r.Set {
		b := r.Value.(settings.BiggestTask)
		l.BiggestTask = &b
	}
	if r := e.Get(PlanLimit); r.Set {
		l.PlanLimit = r.Value.(settings.PlanLimit)
	}
	if r := e.Get(UseLeftover); r.Set {
		l.UseLeftover = r.Value.(bool)
	}
	l.RunUsageRequired = len(e.Budgets()) > 0
	if r := e.Get(RunUsage); r.Set {
		l.RunUsage = settings.RunUsage{}
		for role, n := range r.Value.(settings.RunUsage) {
			if n != settings.RunUsageOff || !l.RunUsageRequired {
				l.RunUsage[role] = n
			}
		}
	}
	return l
}

// Without a usage budget, a role's most usage per run that no level sets
// follows that role and tier's past runs (docs/design/usage/README.md, "Per
// run"): off until RunUsageDefaultRuns of them reported, then
// RunUsageDefaultTimes times their median, read from their newest
// RunUsageDefaultSample runs at most (as the estimates bound their reads).
const (
	RunUsageDefaultRuns   = 10
	RunUsageDefaultTimes  = 5
	RunUsageDefaultSample = 500
)

// MedianDefault reports whether role's most usage per run follows its past
// runs (DefaultRunUsage): no budget is set, and no level sets a limit for
// role or turns it off. A role that isn't known ("") never does.
func (l Limits) MedianDefault(role string) bool {
	if l.RunUsageRequired || role == "" {
		return false
	}
	_, set := l.RunUsage[role]
	return !set
}

// DefaultRunUsage is the most usage per run MedianDefault gives, from the
// median usage of the runs that reported (runs of them): 0 (off) with fewer
// than RunUsageDefaultRuns or no usage, else RunUsageDefaultTimes times the
// median, rounded up.
func DefaultRunUsage(median float64, runs int) int64 {
	if runs < RunUsageDefaultRuns || median <= 0 || math.IsNaN(median) || math.IsInf(median, 0) {
		return 0
	}
	return int64(math.Ceil(RunUsageDefaultTimes * median))
}

// checkRunUsage is the save-time rule that a per-run usage limit is required
// once any budget is set: a level that sets budgets and turns a role's
// limit off is refused.
func checkRunUsage(l Level) error {
	b, ok := l.Settings[UsageBudgets]
	if !ok || !b.IsSet() {
		return nil
	}
	if bs, _ := b.Value.(settings.Budgets); len(bs) == 0 {
		return nil
	}
	r, ok := l.Settings[RunUsage]
	if !ok || !r.IsSet() {
		return nil
	}
	ru, _ := r.Value.(settings.RunUsage)
	if err := ru.Required(); err != nil {
		return fmt.Errorf("%s at %s: %s", RunUsage, where(l.Ref), err.Error())
	}
	return nil
}

// checkRunUsageChain is the same rule across the chain: budgets at any level
// make a run usage limit that any level turned off, as the setting in force,
// a refusal.
func checkRunUsageChain(c Chain, server Level) error {
	top := walk(c, &server)
	var budgets, ru *Resolved
	for _, d := range defs {
		switch d.Setting {
		case UsageBudgets:
			r, _, err := resolve(d, top)
			if err != nil {
				return err
			}
			budgets = &r
		case RunUsage:
			r, _, err := resolve(d, top)
			if err != nil {
				return err
			}
			ru = &r
		}
	}
	if budgets == nil || ru == nil || !budgets.Set || !ru.Set {
		return nil
	}
	if len(budgets.Value.([]LevelBudget)) == 0 {
		return nil
	}
	if err := ru.Value.(settings.RunUsage).Required(); err != nil {
		return fmt.Errorf("%s (set at %s)", err.Error(), where(ru.From))
	}
	return nil
}

// lowerSkipLimit is the stricter of two planner skip limits: the fewer
// skips, and 0 (the rule off) only when both are off.
func lowerSkipLimit(floor, v int) int {
	switch {
	case floor == 0:
		return v
	case v == 0:
		return floor
	}
	return min(floor, v)
}
