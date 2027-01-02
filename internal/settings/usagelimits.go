package settings

import (
	"fmt"
	"slices"
	"strings"
)

// The usage limits a level can set (usage design, "5. Limits"; build step
// U11). They are level settings (internal/levels) and only people change
// them: nothing here writes them, and no agent key, shared token or /mcp
// tool reaches a settings write. The types and checks live here so the
// limits have one home; internal/levels registers them and adds budgets up.

// Limits of the usage settings.
const (
	// MaxBudgets is the most usage budgets one level sets.
	MaxBudgets = 4
	// MinBudgetAmount and MaxBudgetAmount bound a budget, in usage units
	// (tokens).
	MinBudgetAmount = 1_000
	MaxBudgetAmount = 1_000_000_000_000
	// MinRollingHours and MaxRollingHours bound a rolling window.
	MinRollingHours = 1
	MaxRollingHours = 168
	// DefaultReservePercent is the part of each budget only work in flight
	// may use.
	DefaultReservePercent = 15
	MaxReservePercent     = 50

	// DefaultRunMinutes is "most minutes per run" (today's loop rule).
	DefaultRunMinutes = 180
	MinRunMinutes     = 10
	MaxRunMinutes     = 24 * 60
	// DefaultRunReviews is "most reviews per run".
	DefaultRunReviews = 5
	MaxRunReviews     = 50
	// DefaultRunTasks is "most tasks per run" (a builder).
	DefaultRunTasks = 3
	MaxRunTasks     = 20
	// DefaultReviewRounds is "most review rounds" on one task.
	DefaultReviewRounds = 3
	MaxReviewRounds     = 20
	// DefaultPlanLimitPercent is the plan window use at which starts hold.
	DefaultPlanLimitPercent = 95
	MinPlanLimitPercent     = 1
	MaxPlanLimitPercent     = 100

	// RunUsageOff is a run usage value that turns the limit off. It is
	// refused once any budget is set.
	RunUsageOff int64 = -1
)

// Budget window kinds, repeats and weekdays.
const (
	WindowRolling = "rolling"
	WindowFixed   = "fixed"
	EveryDay      = "daily"
	EveryWeek     = "weekly"
)

// What a budget does when it is reached: hold new starts (the default), or
// only tell people (ReachedNotify, "only tell me").
const (
	ReachedHold   = "hold"
	ReachedNotify = "notify"
)

// Weekdays are the names quiet hours and weekly windows use, from Monday.
var Weekdays = []string{"mon", "tue", "wed", "thu", "fri", "sat", "sun"}

// RunRoles are the roles a per-run usage limit is set for.
var RunRoles = []string{"builder", "reviewer", "planner", "improver"}

// BudgetTiers are the tiers a budget can be for (empty: all work).
var BudgetTiers = []string{"light", "standard", "strong"}

// Budget is one usage budget: an amount over a window, optionally for one
// tier of work only.
type Budget struct {
	// Amount is the usage allowed in the window.
	Amount int64 `json:"amount"`
	// Window is WindowRolling (the last Hours hours) or WindowFixed (resets
	// each day, or each week on Day, at At, UTC).
	Window string `json:"window"`
	Hours  int    `json:"hours,omitempty"`
	Every  string `json:"every,omitempty"`
	Day    string `json:"day,omitempty"`
	At     string `json:"at,omitempty"` // "15:04", UTC
	// Tier is "light", "standard" or "strong"; empty counts all work.
	Tier string `json:"tier,omitempty"`
	// Reserve is the percent only work in flight may use; nil is
	// DefaultReservePercent.
	Reserve *int `json:"reserve,omitempty"`
	// Spread says whether new work follows the clock through the window;
	// nil is on for windows over 24 hours, off otherwise.
	Spread *bool `json:"spread,omitempty"`
	// Reached is what happens when the budget is full: ReachedHold (new
	// starts and hand-outs wait; empty means this) or ReachedNotify (work
	// goes on and Mergepace tells people). Anything else counts as hold.
	Reached string `json:"reached,omitempty"`
}

// Notifies says whether a full budget only tells people. Only the exact
// value "notify" does: an absent value, "hold" and a value Mergepace can't
// read all hold (fail closed).
func (b Budget) Notifies() bool { return b.Reached == ReachedNotify }

// ReservePercent is the reserve in force.
func (b Budget) ReservePercent() int {
	if b.Reserve == nil {
		return DefaultReservePercent
	}
	return *b.Reserve
}

// Spreads says whether new work is spread over the window.
func (b Budget) Spreads() bool {
	if b.Spread != nil {
		return *b.Spread
	}
	switch {
	case b.Window == WindowRolling:
		return false
	case b.Every == EveryWeek:
		return true
	default:
		return false
	}
}

// Validate says in plain words what is wrong with the budget.
func (b Budget) Validate() error {
	if b.Amount < MinBudgetAmount || b.Amount > MaxBudgetAmount {
		return fmt.Errorf("A usage budget must be from %d to %d. Change the amount.", MinBudgetAmount, int64(MaxBudgetAmount))
	}
	switch b.Window {
	case WindowRolling:
		if b.Hours < MinRollingHours || b.Hours > MaxRollingHours {
			return fmt.Errorf("A rolling budget covers the last %d to %d hours. Change the hours.", MinRollingHours, MaxRollingHours)
		}
		if b.Every != "" || b.Day != "" || b.At != "" {
			return fmt.Errorf("A rolling budget has no reset time. Remove the day and time, or make the budget fixed.")
		}
	case WindowFixed:
		if b.Hours != 0 {
			return fmt.Errorf("A fixed budget has no hours. Remove them, or make the budget rolling.")
		}
		if !validClock(b.At) {
			return fmt.Errorf("A fixed budget resets at a time of day like 09:00 (UTC). Set the time.")
		}
		switch b.Every {
		case EveryDay:
			if b.Day != "" {
				return fmt.Errorf("A daily budget has no day. Remove it, or make the budget weekly.")
			}
		case EveryWeek:
			if !slices.Contains(Weekdays, b.Day) {
				return fmt.Errorf("A weekly budget resets on a day (%s). Set the day.", strings.Join(Weekdays, ", "))
			}
		default:
			return fmt.Errorf("A fixed budget resets daily or weekly. Choose one.")
		}
	default:
		return fmt.Errorf("A budget's window is rolling or fixed. Choose one.")
	}
	if b.Window == WindowRolling && b.Spread != nil && *b.Spread {
		return fmt.Errorf("A rolling budget can't be spread over its window: spreading is for fixed budgets. Turn it off, or make the budget fixed.")
	}
	if b.Tier != "" && !slices.Contains(BudgetTiers, b.Tier) {
		return fmt.Errorf("A budget's tier is light, standard or strong, or empty for all work. Choose one.")
	}
	if b.Reached != "" && b.Reached != ReachedHold && b.Reached != ReachedNotify {
		return fmt.Errorf("What a budget does when it is reached is %q (hold new starts) or %q (only tell people). Choose one.", ReachedHold, ReachedNotify)
	}
	if b.Reserve != nil && (*b.Reserve < 0 || *b.Reserve > MaxReservePercent) {
		return fmt.Errorf("The reserve is from 0%% to %d%% of a budget. Change it.", MaxReservePercent)
	}
	return nil
}

func validClock(s string) bool {
	if len(s) != 5 || s[2] != ':' {
		return false
	}
	h, m := atoi2(s[:2]), atoi2(s[3:])
	return h >= 0 && h <= 23 && m >= 0 && m <= 59
}

// atoi2 reads two digits, or -1.
func atoi2(s string) int {
	if len(s) != 2 || s[0] < '0' || s[0] > '9' || s[1] < '0' || s[1] > '9' {
		return -1
	}
	return int(s[0]-'0')*10 + int(s[1]-'0')
}

// Budgets is the budgets one level sets.
type Budgets []Budget

// Validate checks each budget and that there are at most MaxBudgets.
func (bs Budgets) Validate() error {
	if len(bs) > MaxBudgets {
		return fmt.Errorf("A level has at most %d usage budgets, not %d. Remove some.", MaxBudgets, len(bs))
	}
	for i, b := range bs {
		if err := b.Validate(); err != nil {
			return fmt.Errorf("Budget %d: %s", i+1, err.Error())
		}
	}
	return nil
}

// RunUsage is the most usage one run may use, per role: tokens, or
// RunUsageOff. A role left out follows the default (twice what the run
// reserved once any budget is set).
type RunUsage map[string]int64

// Validate checks the roles and amounts. Off is allowed here; Required
// refuses it once any budget is set.
func (r RunUsage) Validate() error {
	for _, role := range sortedKeys(r) {
		n := r[role]
		if !slices.Contains(RunRoles, role) {
			return fmt.Errorf("The most usage per run is set per role (%s), not %q. Remove it.", strings.Join(RunRoles, ", "), role)
		}
		if n != RunUsageOff && (n < MinBudgetAmount || n > MaxBudgetAmount) {
			return fmt.Errorf("The most usage for a %s run must be from %d to %d, or off. Change it.", role, MinBudgetAmount, int64(MaxBudgetAmount))
		}
	}
	return nil
}

// Required says what is wrong once any usage budget is set: a per-run
// usage limit can be raised but not turned off for any role.
func (r RunUsage) Required() error {
	for _, role := range sortedKeys(r) {
		if r[role] == RunUsageOff {
			return fmt.Errorf("Usage per run can't be turned off for %s runs while a usage budget is set. Raise it instead, or remove it to use the default of twice what the run reserved.", role)
		}
	}
	return nil
}

// QuietHours are the hours, per weekday, when Mergepace starts no agent and
// hands out no task. The keys "mon" to "sun" are hours of universal time (what
// was always saved). Hours on another clock are kept under "Zone|day" (see
// quiethours_zone.go), so levels in different zones add up without a
// conversion, and each is checked on its own clock.
type QuietHours map[string][]int

// BiggestTask is "Biggest task": a task whose estimate is above Amount is
// shown as too big; with HoldBig next_task skips it too.
type BiggestTask struct {
	Amount  int64 `json:"amount"`
	HoldBig bool  `json:"hold_big,omitempty"`
}

// Validate checks the amount.
func (b BiggestTask) Validate() error {
	if b.Amount < MinBudgetAmount || b.Amount > MaxBudgetAmount {
		return fmt.Errorf("The biggest task must be from %d to %d. Change the amount.", MinBudgetAmount, int64(MaxBudgetAmount))
	}
	return nil
}

// PlanLimit is "Plan limits": starts and hand-outs hold when a plan window
// is reported at Percent or more; with HoldsAll the hold reaches every
// repository of the level that sets it.
type PlanLimit struct {
	Percent  int  `json:"percent"`
	HoldsAll bool `json:"holds_all,omitempty"`
}

// Validate checks the percent.
func (p PlanLimit) Validate() error {
	if p.Percent < MinPlanLimitPercent || p.Percent > MaxPlanLimitPercent {
		return fmt.Errorf("The plan limit is from %d%% to %d%%. Change it.", MinPlanLimitPercent, MaxPlanLimitPercent)
	}
	return nil
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
