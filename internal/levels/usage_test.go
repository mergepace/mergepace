package levels

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/settings"
)

// plainServer is the server with no usage setting.
func plainServer() Level {
	l := server()
	for s := range usageSample {
		delete(l.Settings, s)
	}
	return l
}

func weekly() settings.Budget {
	return settings.Budget{Amount: 5_000_000, Window: settings.WindowFixed, Every: settings.EveryWeek, Day: "mon", At: "09:00"}
}

func rolling5() settings.Budget {
	return settings.Budget{Amount: 1_500_000, Window: settings.WindowRolling, Hours: 5}
}

// usageSample is a valid value of each usage setting.
var usageSample = map[Setting]any{
	UsageBudgets: settings.Budgets{rolling5()},
	RunMinutes:   120,
	RunUsage:     settings.RunUsage{"builder": 500_000},
	RunReviews:   3,
	RunTasks:     3,
	ReviewRounds: 2,
	QuietHours:   settings.QuietHours{"mon": {9, 10}},
	BiggestTask:  settings.BiggestTask{Amount: 900_000},
	PlanLimit:    settings.PlanLimit{Percent: 90},
	UseLeftover:  true,
}

func TestUsageSettingsValidate(t *testing.T) {
	t.Parallel()
	r := func(n int) *int { return &n }
	cases := []struct {
		name    string
		setting Setting
		value   any
		want    string // "" is valid
	}{
		{"budget ok", UsageBudgets, settings.Budgets{rolling5(), weekly()}, ""},
		{"budget none", UsageBudgets, settings.Budgets{}, ""},
		{"five budgets", UsageBudgets, settings.Budgets{rolling5(), rolling5(), rolling5(), rolling5(), rolling5()}, "at most 4"},
		{"budget amount low", UsageBudgets, settings.Budgets{{Amount: 5, Window: settings.WindowRolling, Hours: 5}}, "must be from"},
		{"rolling 0 hours", UsageBudgets, settings.Budgets{{Amount: 5000, Window: settings.WindowRolling}}, "last 1 to 168 hours"},
		{"rolling 169 hours", UsageBudgets, settings.Budgets{{Amount: 5000, Window: settings.WindowRolling, Hours: 169}}, "last 1 to 168 hours"},
		{"rolling with a time", UsageBudgets, settings.Budgets{{Amount: 5000, Window: settings.WindowRolling, Hours: 5, At: "09:00"}}, "no reset time"},
		{"fixed without time", UsageBudgets, settings.Budgets{{Amount: 5000, Window: settings.WindowFixed, Every: settings.EveryDay}}, "time of day"},
		{"fixed bad time", UsageBudgets, settings.Budgets{{Amount: 5000, Window: settings.WindowFixed, Every: settings.EveryDay, At: "24:00"}}, "time of day"},
		{"weekly without day", UsageBudgets, settings.Budgets{{Amount: 5000, Window: settings.WindowFixed, Every: settings.EveryWeek, At: "09:00"}}, "on a day"},
		{"daily ok", UsageBudgets, settings.Budgets{{Amount: 5000, Window: settings.WindowFixed, Every: settings.EveryDay, At: "00:00"}}, ""},
		{"fixed with hours", UsageBudgets, settings.Budgets{{Amount: 5000, Window: settings.WindowFixed, Every: settings.EveryDay, At: "09:00", Hours: 3}}, "no hours"},
		{"unknown window", UsageBudgets, settings.Budgets{{Amount: 5000, Window: "monthly"}}, "rolling or fixed"},
		{"unknown tier", UsageBudgets, settings.Budgets{{Amount: 5000, Window: settings.WindowRolling, Hours: 5, Tier: "huge"}}, "light, standard or strong"},
		{"reached notify ok", UsageBudgets, settings.Budgets{{Amount: 5000, Window: settings.WindowRolling, Hours: 5, Reached: "notify"}}, ""},
		{"reached hold ok", UsageBudgets, settings.Budgets{{Amount: 5000, Window: settings.WindowRolling, Hours: 5, Reached: "hold"}}, ""},
		{"reached unknown", UsageBudgets, settings.Budgets{{Amount: 5000, Window: settings.WindowRolling, Hours: 5, Reached: "ignore"}}, "hold new starts"},
		{"tier ok", UsageBudgets, settings.Budgets{{Amount: 5000, Window: settings.WindowRolling, Hours: 5, Tier: "strong"}}, ""},
		{"reserve too high", UsageBudgets, settings.Budgets{{Amount: 5000, Window: settings.WindowRolling, Hours: 5, Reserve: r(80)}}, "reserve"},
		{"reserve 0 ok", UsageBudgets, settings.Budgets{{Amount: 5000, Window: settings.WindowRolling, Hours: 5, Reserve: r(0)}}, ""},
		{"minutes low", RunMinutes, 5, "can't be saved"},
		{"minutes high", RunMinutes, 2000, "can't be saved"},
		{"minutes ok", RunMinutes, 180, ""},
		{"run usage unknown role", RunUsage, settings.RunUsage{"manager": 5000}, "can't be saved"},
		{"run usage low", RunUsage, settings.RunUsage{"builder": 5}, "can't be saved"},
		{"run usage off ok without budgets", RunUsage, settings.RunUsage{"builder": settings.RunUsageOff}, ""},
		{"tasks 0", RunTasks, 0, "can't be saved"},
		{"tasks 21", RunTasks, 21, "can't be saved"},
		{"reviews 0", RunReviews, 0, "can't be saved"},
		{"reviews 51", RunReviews, 51, "can't be saved"},
		{"rounds 0", ReviewRounds, 0, "can't be saved"},
		{"rounds ok", ReviewRounds, 3, ""},
		{"quiet bad day", QuietHours, settings.QuietHours{"funday": {1}}, "can't be saved"},
		{"quiet bad hour", QuietHours, settings.QuietHours{"mon": {24}}, "can't be saved"},
		{"quiet twice", QuietHours, settings.QuietHours{"mon": {3, 3}}, "can't be saved"},
		{"quiet ok", QuietHours, settings.QuietHours{"sat": {0, 23}}, ""},
		{"biggest 0", BiggestTask, settings.BiggestTask{}, "can't be saved"},
		{"biggest ok", BiggestTask, settings.BiggestTask{Amount: 900_000, HoldBig: true}, ""},
		{"plan 0", PlanLimit, settings.PlanLimit{Percent: 0}, "can't be saved"},
		{"plan 101", PlanLimit, settings.PlanLimit{Percent: 101}, "can't be saved"},
		{"plan ok", PlanLimit, settings.PlanLimit{Percent: 95, HoldsAll: true}, ""},
		{"leftover", UseLeftover, true, ""},
		{"wrong type", RunMinutes, "180", "must be a whole number of minutes"},
	}
	for _, c := range cases {
		l := Level{Ref: orgRef, Settings: one(c.setting, set(c.value))}
		err := l.Validate()
		if c.want == "" {
			if err != nil {
				t.Errorf("%s: %v", c.name, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: error %v, want it to say %q", c.name, err, c.want)
		}
	}
}

func TestUsageDefaults(t *testing.T) {
	t.Parallel()
	l := resolveOK(t, Chain{}, plainServer()).Limits()
	if l.RunMinutes != 180 || l.RunReviews != 5 || l.ReviewRounds != 3 || l.PlanLimit.Percent != 95 || l.PlanLimit.HoldsAll ||
		l.BiggestTask != nil || l.UseLeftover || len(l.QuietHours) != 0 || l.RunUsageRequired || len(l.RunUsage) != 0 {
		t.Errorf("defaults: %+v", l)
	}
	if b := resolveOK(t, Chain{}, plainServer()).Budgets(); len(b) != 0 {
		t.Errorf("no budget by default, got %v", b)
	}
	for _, b := range []settings.Budget{rolling5(), weekly(), {Amount: 5000, Window: settings.WindowFixed, Every: settings.EveryDay, At: "00:00"}} {
		if b.ReservePercent() != 15 {
			t.Errorf("reserve default %d", b.ReservePercent())
		}
	}
	if rolling5().Spreads() || !weekly().Spreads() {
		t.Error("spread: off for rolling, on for weekly")
	}
	if daily := (settings.Budget{Window: settings.WindowFixed, Every: settings.EveryDay}); daily.Spreads() {
		t.Error("spread: off for daily")
	}
	on := true
	if b := rolling5(); func() bool { b.Spread = &on; return !b.Spreads() }() {
		t.Error("spread can be turned on")
	}
}

func TestUsageSettingsInForce(t *testing.T) {
	t.Parallel()
	srv := plainServer()
	c := Chain{Repo: level(repoRef, map[Setting]Entry{
		RunMinutes: set(60), RunReviews: set(2), ReviewRounds: set(1), UseLeftover: set(true),
		BiggestTask: set(settings.BiggestTask{Amount: 900_000, HoldBig: true}),
		PlanLimit:   set(settings.PlanLimit{Percent: 80, HoldsAll: true}),
		QuietHours:  set(settings.QuietHours{"sun": {1, 2}}),
	})}
	l := resolveOK(t, c, srv).Limits()
	if l.RunMinutes != 60 || l.RunReviews != 2 || l.ReviewRounds != 1 || !l.UseLeftover ||
		l.BiggestTask == nil || l.BiggestTask.Amount != 900_000 || !l.BiggestTask.HoldBig ||
		l.PlanLimit.Percent != 80 || !l.PlanLimit.HoldsAll || !l.QuietHours.Quiet("sun", 2) || l.QuietHours.Quiet("sun", 3) {
		t.Errorf("limits: %+v", l)
	}
}

func TestStricterDirectionOfUsageLimits(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		setting   Setting
		org, repo any
		check     func(Limits) bool
	}{
		{"minutes lower", RunMinutes, 120, 200, func(l Limits) bool { return l.RunMinutes == 120 }},
		{"minutes repo lower", RunMinutes, 120, 60, func(l Limits) bool { return l.RunMinutes == 60 }},
		{"tasks", RunTasks, 3, 9, func(l Limits) bool { return l.RunTasks == 3 }},
		{"reviews", RunReviews, 3, 9, func(l Limits) bool { return l.RunReviews == 3 }},
		{"rounds", ReviewRounds, 2, 3, func(l Limits) bool { return l.ReviewRounds == 2 }},
		{"quiet hours add", QuietHours, settings.QuietHours{"mon": {1}}, settings.QuietHours{"mon": {2}, "tue": {3}},
			func(l Limits) bool {
				return l.QuietHours.Quiet("mon", 1) && l.QuietHours.Quiet("mon", 2) && l.QuietHours.Quiet("tue", 3)
			}},
		{"biggest lower and holding stays", BiggestTask, settings.BiggestTask{Amount: 500_000, HoldBig: true}, settings.BiggestTask{Amount: 900_000},
			func(l Limits) bool { return l.BiggestTask.Amount == 500_000 && l.BiggestTask.HoldBig }},
		{"plan percent lower, holds all stays", PlanLimit, settings.PlanLimit{Percent: 80, HoldsAll: true}, settings.PlanLimit{Percent: 99},
			func(l Limits) bool { return l.PlanLimit.Percent == 80 && l.PlanLimit.HoldsAll }},
		{"leftover stays off", UseLeftover, false, true, func(l Limits) bool { return !l.UseLeftover }},
		{"run usage lower per role", RunUsage, settings.RunUsage{"builder": 400_000}, settings.RunUsage{"builder": 900_000, "reviewer": 100_000},
			func(l Limits) bool { return l.RunUsage["builder"] == 400_000 && l.RunUsage["reviewer"] == 100_000 }},
	}
	for _, c := range cases {
		chain := Chain{Org: level(orgRef, one(c.setting, setLock(c.org, Stricter))), Repo: level(repoRef, one(c.setting, set(c.repo)))}
		if err := chain.Validate(plainServer()); err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if l := resolveOK(t, chain, plainServer()).Limits(); !c.check(l) {
			t.Errorf("%s: %+v", c.name, l)
		}
	}
}

func TestBudgetsAddUpAcrossLevels(t *testing.T) {
	t.Parallel()
	srv := plainServer()
	srv.Settings[UsageBudgets] = set(settings.Budgets{weekly()})
	srv.Settings[RunUsage] = set(settings.RunUsage{"builder": 500_000})
	c := Chain{
		Org:  level(orgRef, one(UsageBudgets, set(settings.Budgets{rolling5()}))),
		Repo: onRepo(one(UsageBudgets, set(settings.Budgets{rolling5(), rolling5()})), one(UsageBudgets, set(settings.Budgets{weekly()}))),
	}
	if err := c.Validate(srv); err != nil {
		t.Fatal(err)
	}
	eff := resolveOK(t, c, srv)
	got := eff.Budgets()
	var kinds []Kind
	for _, b := range got {
		kinds = append(kinds, b.Level.Kind)
	}
	// The workspace's values on the repository are named after it (Org).
	want := []Kind{Server, Org, Org, Org, Repo}
	if len(kinds) != len(want) {
		t.Fatalf("budgets from %v, want every level's: %v", kinds, want)
	}
	for i := range want {
		if kinds[i] != want[i] {
			t.Errorf("budget %d from %s, want %s", i, kinds[i], want[i])
		}
	}
	if !eff.Limits().RunUsageRequired {
		t.Error("budgets make the per-run usage limit required")
	}
	// A level with no budgets of its own adds none and removes none.
	c.Repo = level(repoRef, one(UsageBudgets, set(settings.Budgets{weekly()})))
	if n := len(resolveOK(t, c, srv).Budgets()); n != 3 {
		t.Errorf("%d budgets, want 3", n)
	}
	// An empty list adds nothing and does not replace those above.
	c.Repo = level(repoRef, one(UsageBudgets, set(settings.Budgets{})))
	if n := len(resolveOK(t, c, srv).Budgets()); n != 2 {
		t.Errorf("%d budgets, want 2", n)
	}
}

func TestBudgetLocks(t *testing.T) {
	t.Parallel()
	srv := plainServer()
	repoBudget := onRepo(one(UsageBudgets, set(settings.Budgets{rolling5()})), one(UsageBudgets, set(settings.Budgets{weekly()})))

	// "Only stricter": lower levels add theirs, those above stay.
	c := Chain{Org: level(orgRef, one(UsageBudgets, setLock(settings.Budgets{rolling5()}, Stricter))), Repo: repoBudget}
	if err := c.Validate(srv); err != nil {
		t.Fatalf("stricter allowed on budgets: %v", err)
	}
	r := resolveOK(t, c, srv).Get(UsageBudgets)
	if n := len(r.Value.([]LevelBudget)); n != 3 || r.LockedBy != nil {
		t.Errorf("stricter: %d budgets, locked by %v", n, r.LockedBy)
	}

	// "Locked": lower levels may not add their own: theirs are kept, not used.
	c.Org = level(orgRef, one(UsageBudgets, setLock(settings.Budgets{rolling5()}, Locked)))
	r = resolveOK(t, c, srv).Get(UsageBudgets)
	got := r.Value.([]LevelBudget)
	if len(got) != 1 || got[0].Level.Kind != Org || r.LockedBy == nil || len(r.Kept) != 2 {
		t.Errorf("locked: budgets %v, locked by %v, kept %d", got, r.LockedBy, len(r.Kept))
	}

	// A lock without budgets of its own still counts those above it.
	srv.Settings[UsageBudgets] = set(settings.Budgets{weekly()})
	c.Org = level(orgRef, one(UsageBudgets, Entry{Lock: Locked}))
	got = resolveOK(t, c, srv).Get(UsageBudgets).Value.([]LevelBudget)
	if len(got) != 1 || got[0].Level.Kind != Server {
		t.Errorf("locked without own: %v", got)
	}

	// A repository's lock is ignored.
	c = Chain{Repo: level(repoRef, one(UsageBudgets, setLock(settings.Budgets{weekly()}, Locked)))}
	if err := c.Validate(plainServer()); err == nil {
		t.Error("a repository can't lock")
	}
}

func TestBudgetThatCantBeUsedIsRefused(t *testing.T) {
	t.Parallel()
	// Dropping a budget Mergepace can't read would loosen: even at an open
	// level Resolve refuses and gives no Effective.
	bad := settings.Budgets{{Amount: 1, Window: "x"}}
	c := Chain{Repo: level(repoRef, one(UsageBudgets, set(bad)))}
	if _, err := Resolve(c, plainServer()); err == nil || !strings.Contains(err.Error(), "Budget at") {
		t.Errorf("error %v", err)
	}
	c = Chain{Org: level(orgRef, one(UsageBudgets, set("nope")))}
	if _, err := Resolve(c, plainServer()); err == nil {
		t.Error("a value of the wrong type is refused too")
	}
}

func TestRunUsageRequiredWithABudget(t *testing.T) {
	t.Parallel()
	off := settings.RunUsage{"builder": settings.RunUsageOff}
	srv := plainServer()

	// Same level.
	l := Level{Ref: orgRef, Settings: map[Setting]Entry{UsageBudgets: set(settings.Budgets{weekly()}), RunUsage: set(off)}}
	if err := l.Validate(); err == nil || !strings.Contains(err.Error(), "can't be turned off") {
		t.Errorf("same level: %v", err)
	}
	// Raised is fine; so is leaving it unset (the default applies).
	l.Settings[RunUsage] = set(settings.RunUsage{"builder": 2_000_000})
	if err := l.Validate(); err != nil {
		t.Errorf("raised: %v", err)
	}
	delete(l.Settings, RunUsage)
	if err := l.Validate(); err != nil {
		t.Errorf("default: %v", err)
	}
	// Off without any budget is fine.
	if err := (Level{Ref: orgRef, Settings: one(RunUsage, set(off))}).Validate(); err != nil {
		t.Errorf("off without budgets: %v", err)
	}
	// Across levels: a budget above, off below.
	c := Chain{Org: level(orgRef, one(UsageBudgets, set(settings.Budgets{weekly()}))), Repo: level(repoRef, one(RunUsage, set(off)))}
	if err := c.Validate(srv); err == nil || !strings.Contains(err.Error(), "can't be turned off") {
		t.Errorf("chain: %v", err)
	}
	// A budget below, off above.
	c = Chain{Org: level(orgRef, one(RunUsage, set(off))), Repo: level(repoRef, one(UsageBudgets, set(settings.Budgets{weekly()})))}
	if err := c.Validate(srv); err == nil {
		t.Error("chain, off above: want an error")
	}
	// Whatever was saved, an off limit never counts once a budget is set.
	l2 := resolveOK(t, c, srv).Limits()
	if !l2.RunUsageRequired || len(l2.RunUsage) != 0 {
		t.Errorf("off counts as not set: %+v", l2)
	}
}

func TestUsageSettingsAreOnlyInTheLevelSettings(t *testing.T) {
	t.Parallel()
	// Each usage setting is a level setting with a name people can read;
	// nothing registers a writer for them (only the Settings page writes).
	for s := range usageSample {
		d, ok := Lookup(s)
		if !ok || d.Name == "" || d.Today == "" {
			t.Errorf("%s: %+v", s, d)
		}
	}
}

func TestStricterLockWithoutValueFloorsAtDefault(t *testing.T) {
	t.Parallel()
	cases := []struct {
		setting Setting
		repo    any
		check   func(Limits) bool
	}{
		{RunMinutes, 1440, func(l Limits) bool { return l.RunMinutes == settings.DefaultRunMinutes }},
		{RunTasks, 20, func(l Limits) bool { return l.RunTasks == settings.DefaultRunTasks }},
		{RunReviews, 50, func(l Limits) bool { return l.RunReviews == settings.DefaultRunReviews }},
		{ReviewRounds, 20, func(l Limits) bool { return l.ReviewRounds == settings.DefaultReviewRounds }},
		{PlanLimit, settings.PlanLimit{Percent: 100}, func(l Limits) bool { return l.PlanLimit.Percent == settings.DefaultPlanLimitPercent }},
		{UseLeftover, true, func(l Limits) bool { return !l.UseLeftover }},
	}
	for _, c := range cases {
		chain := Chain{Org: level(orgRef, one(c.setting, Entry{Lock: Stricter})), Repo: level(repoRef, one(c.setting, set(c.repo)))}
		if l := resolveOK(t, chain, plainServer()).Limits(); !c.check(l) {
			t.Errorf("%s: looser than the default got through: %+v", c.setting, l)
		}
	}
}

func TestUnusableUsageValueIsRefused(t *testing.T) {
	t.Parallel()
	for s, v := range map[Setting]any{
		RunUsage:    settings.RunUsage{"manager": 5000},
		QuietHours:  settings.QuietHours{"funday": {1}},
		BiggestTask: settings.BiggestTask{Amount: 5},
		PlanLimit:   settings.PlanLimit{Percent: 0},
	} {
		c := Chain{Repo: level(repoRef, one(s, set(v)))}
		_, err := Resolve(c, plainServer())
		if err == nil {
			t.Errorf("%s: an unusable value must be refused, not dropped", s)
		} else if strings.Contains(err.Error(), "is open") || strings.Contains(err.Error(), "locked") {
			t.Errorf("%s: open level said locked: %v", s, err)
		}
	}
}

// usagePreview is the preview of a repository whose own value of s goes
// from b to a (nil: not set).
func usagePreview(t *testing.T, s Setting, b, a any) Preview {
	t.Helper()
	chain := func(v any) Chain {
		if v == nil {
			return Chain{Org: level(orgRef, nil), Repo: level(repoRef, nil)}
		}
		return Chain{Org: level(orgRef, nil), Repo: level(repoRef, one(s, set(v)))}
	}
	p, err := MovePreview(Move{Repo: "fabrikam/app", Before: chain(b), After: chain(a)}, plainServer())
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func looserLines(p Preview) []string {
	var out []string
	for _, l := range p.Lines {
		if strings.HasPrefix(l, "Looser:") {
			out = append(out, l)
		}
	}
	return out
}

func TestUsagePreviewLooserAndStricter(t *testing.T) {
	t.Parallel()
	r := func(n int) *int { return &n }
	on, off := true, false
	big := rolling5()
	big.Amount = 2_000_000
	lowReserve := rolling5()
	lowReserve.Reserve = r(5)
	notify, holdNamed := rolling5(), rolling5()
	notify.Reached, holdNamed.Reached = settings.ReachedNotify, settings.ReachedHold
	spread, noSpread := weekly(), weekly()
	spread.Spread, noSpread.Spread = &on, &off
	cases := []struct {
		name          string
		setting       Setting
		before, after any
		looser        bool
	}{
		{"budget removed", UsageBudgets, settings.Budgets{rolling5(), weekly()}, settings.Budgets{rolling5()}, true},
		{"all budgets removed", UsageBudgets, settings.Budgets{rolling5()}, settings.Budgets{}, true},
		{"budget amount raised", UsageBudgets, settings.Budgets{rolling5()}, settings.Budgets{big}, true},
		{"budget reserve lowered", UsageBudgets, settings.Budgets{rolling5()}, settings.Budgets{lowReserve}, true},
		{"budget spread off", UsageBudgets, settings.Budgets{spread}, settings.Budgets{noSpread}, true},
		{"budget holds to notify", UsageBudgets, settings.Budgets{rolling5()}, settings.Budgets{notify}, true},
		{"budget hold named to notify", UsageBudgets, settings.Budgets{holdNamed}, settings.Budgets{notify}, true},
		{"budget notify to hold", UsageBudgets, settings.Budgets{notify}, settings.Budgets{rolling5()}, false},
		{"budget amount lowered", UsageBudgets, settings.Budgets{big}, settings.Budgets{rolling5()}, false},
		{"budget added", UsageBudgets, settings.Budgets{rolling5()}, settings.Budgets{rolling5(), weekly()}, false},
		{"run minutes raised", RunMinutes, 120, 180, true},
		{"run minutes lowered", RunMinutes, 180, 120, false},
		{"run usage raised", RunUsage, settings.RunUsage{"builder": 500_000}, settings.RunUsage{"builder": 900_000}, true},
		{"run usage off", RunUsage, settings.RunUsage{"builder": 500_000}, settings.RunUsage{"builder": settings.RunUsageOff}, true},
		{"run usage role dropped", RunUsage, settings.RunUsage{"builder": 500_000}, settings.RunUsage{"planner": 500_000}, true},
		{"run usage lowered", RunUsage, settings.RunUsage{"builder": 500_000}, settings.RunUsage{"builder": 400_000, "planner": 1_000_000}, false},
		{"run tasks raised", RunTasks, 3, 4, true},
		{"run tasks lowered", RunTasks, 3, 1, false},
		{"run reviews raised", RunReviews, 3, 4, true},
		{"run reviews lowered", RunReviews, 4, 3, false},
		{"review rounds raised", ReviewRounds, 2, 3, true},
		{"review rounds lowered", ReviewRounds, 3, 2, false},
		{"quiet hour removed", QuietHours, settings.QuietHours{"mon": {9, 10}}, settings.QuietHours{"mon": {9}}, true},
		{"quiet hours removed all", QuietHours, settings.QuietHours{"mon": {9}}, settings.QuietHours{}, true},
		{"quiet hour added", QuietHours, settings.QuietHours{"mon": {9}}, settings.QuietHours{"mon": {9, 10}}, false},
		{"quiet hours moved to another zone", QuietHours, settings.QuietHours{"Europe/Paris|mon": {9}}, settings.QuietHours{"Europe/London|mon": {9}}, true},
		{"quiet hours written on another clock, freed", QuietHours, settings.QuietHours{"Europe/Paris|mon": {9}}, settings.QuietHours{"mon": {9}}, true},
		{"quiet hours zone added", QuietHours, settings.QuietHours{"mon": {9}}, settings.QuietHours{"mon": {9}, "Asia/Tokyo|tue": {1}}, false},
		{"biggest task raised", BiggestTask, settings.BiggestTask{Amount: 900_000}, settings.BiggestTask{Amount: 1_000_000}, true},
		{"hold big off", BiggestTask, settings.BiggestTask{Amount: 900_000, HoldBig: true}, settings.BiggestTask{Amount: 900_000}, true},
		{"biggest task lowered", BiggestTask, settings.BiggestTask{Amount: 900_000}, settings.BiggestTask{Amount: 800_000, HoldBig: true}, false},
		{"plan percent raised", PlanLimit, settings.PlanLimit{Percent: 80}, settings.PlanLimit{Percent: 90}, true},
		{"holds all off", PlanLimit, settings.PlanLimit{Percent: 80, HoldsAll: true}, settings.PlanLimit{Percent: 80}, true},
		{"plan percent lowered to 40", PlanLimit, settings.PlanLimit{Percent: 80}, settings.PlanLimit{Percent: 40, HoldsAll: true}, false},
		{"use leftover on", UseLeftover, false, true, true},
		{"use leftover off", UseLeftover, true, false, false},
		{"unset after", RunMinutes, 120, nil, true},
		{"unset before", PlanLimit, nil, settings.PlanLimit{Percent: 40}, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			p := usagePreview(t, c.setting, c.before, c.after)
			got := looserLines(p)
			if c.looser && len(got) == 0 {
				t.Errorf("want a Looser: line, got:\n%s", strings.Join(p.Lines, "\n"))
			}
			if !c.looser {
				if len(got) > 0 {
					t.Errorf("want no Looser: line, got %q", got)
				}
				if len(p.Lines) < 3 || !strings.Contains(strings.Join(p.Lines, "\n"), mustDef(c.setting).Name) {
					t.Errorf("want a plain line naming %q, got:\n%s", mustDef(c.setting).Name, strings.Join(p.Lines, "\n"))
				}
			}
		})
	}
}

func TestUsagePreviewWords(t *testing.T) {
	t.Parallel()
	p := usagePreview(t, RunMinutes, 120, 180)
	if !slices.Contains(p.Lines, "Looser: “Longest run” was 120 minutes (from this repository), now 180 minutes (from this repository).") {
		t.Errorf("lines %q", p.Lines)
	}
	p = usagePreview(t, UsageBudgets, settings.Budgets{rolling5()}, settings.Budgets{})
	if !slices.Contains(p.Lines, "Looser: the usage budget of 1,500,000 tokens over the last 5 hours (from this repository) is removed.") {
		t.Errorf("lines %q", p.Lines)
	}
	p = usagePreview(t, UsageBudgets, settings.Budgets{weekly()}, settings.Budgets{})
	if !slices.Contains(p.Lines, "Looser: the usage budget of 5,000,000 tokens a week, starting Monday 09:00 UTC (from this repository) is removed.") {
		t.Errorf("lines %q", p.Lines)
	}
}

// A lower plan limit holds earlier, so it is stricter and always allowed;
// a lock that is "stricter" still refuses a higher one.
func TestPlanLimitBelowFiftyIsAllowed(t *testing.T) {
	t.Parallel()
	if err := (settings.PlanLimit{Percent: 40}).Validate(); err != nil {
		t.Errorf("40%%: %v", err)
	}
	if err := (settings.PlanLimit{Percent: 1}).Validate(); err != nil {
		t.Errorf("1%%: %v", err)
	}
	if err := (settings.PlanLimit{Percent: 0}).Validate(); err == nil {
		t.Error("0% was accepted")
	}
	if err := (settings.PlanLimit{Percent: 101}).Validate(); err == nil {
		t.Error("101% was accepted")
	}
	e, err := Resolve(Chain{
		Org:  level(orgRef, map[Setting]Entry{PlanLimit: setLock(settings.PlanLimit{Percent: 60}, Stricter)}),
		Repo: level(repoRef, one(PlanLimit, set(settings.PlanLimit{Percent: 40}))),
	}, plainServer())
	if err != nil {
		t.Fatal(err)
	}
	if got := e.Get(PlanLimit).Value.(settings.PlanLimit).Percent; got != 40 {
		t.Errorf("a stricter 40%% under a 60%% lock: got %d", got)
	}
	e, err = Resolve(Chain{
		Org:  level(orgRef, map[Setting]Entry{PlanLimit: setLock(settings.PlanLimit{Percent: 60}, Stricter)}),
		Repo: level(repoRef, one(PlanLimit, set(settings.PlanLimit{Percent: 80}))),
	}, plainServer())
	if err != nil {
		t.Fatal(err)
	}
	if got := e.Get(PlanLimit).Value.(settings.PlanLimit).Percent; got != 60 {
		t.Errorf("a looser 80%% under a 60%% lock: got %d", got)
	}
}

// #2868: without a budget, a role's most usage per run that no level sets
// is 5 times its past runs' median once 10 reported, off before; a limit
// set or turned off, or any budget, decides instead.
func TestRunUsageMedianDefault(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		median float64
		runs   int
		want   int64
	}{
		{50_000, 9, 0}, {50_000, 10, 250_000}, {50_000, 500, 250_000}, {100.1, 10, 501}, {0, 10, 0}, {-3, 10, 0},
	} {
		if got := DefaultRunUsage(c.median, c.runs); got != c.want {
			t.Errorf("DefaultRunUsage(%v, %d) = %d, want %d", c.median, c.runs, got, c.want)
		}
	}
	none := Limits{}
	if !none.MedianDefault("builder") || none.MedianDefault("") {
		t.Error("no budget, no limit: the median default applies to a known role only")
	}
	set := Limits{RunUsage: settings.RunUsage{"builder": 400_000, "reviewer": settings.RunUsageOff}}
	if set.MedianDefault("builder") || set.MedianDefault("reviewer") || !set.MedianDefault("planner") {
		t.Error("a limit set or turned off decides for its role only")
	}
	if (Limits{RunUsageRequired: true}).MedianDefault("builder") {
		t.Error("with a budget the median default doesn't apply")
	}
}

// "Only tell me" says why it is looser, in plain words, and a notify budget
// added next to a holding one changes nothing for the one that holds.
func TestUsagePreviewNotifyWords(t *testing.T) {
	t.Parallel()
	notify := rolling5()
	notify.Reached = settings.ReachedNotify
	p := usagePreview(t, UsageBudgets, settings.Budgets{rolling5()}, settings.Budgets{notify})
	want := "Looser: the usage budget of 1,500,000 tokens over the last 5 hours (from this repository): it only tells people when it is reached, and no longer holds new starts."
	if !slices.Contains(p.Lines, want) {
		t.Errorf("lines %q", p.Lines)
	}
	p = usagePreview(t, UsageBudgets, settings.Budgets{rolling5()}, settings.Budgets{rolling5(), weekly()})
	if len(looserLines(p)) != 0 {
		t.Errorf("a budget added is stricter, got %q", looserLines(p))
	}
}

// Each level's hours stay on that level's own clock: a level below adds
// quiet time in its zone and takes none away.
func TestQuietHoursOfLevelsStayOnTheirOwnClocks(t *testing.T) {
	t.Parallel()
	org := settings.InZone("Europe/Paris", settings.QuietHours{"mon": {22, 23}})
	repo := settings.InZone("Asia/Tokyo", settings.QuietHours{"tue": {8}})
	chain := Chain{Org: level(orgRef, one(QuietHours, setLock(org, Stricter))), Repo: level(repoRef, one(QuietHours, set(repo)))}
	if err := chain.Validate(plainServer()); err != nil {
		t.Fatal(err)
	}
	q := resolveOK(t, chain, plainServer()).Limits().QuietHours
	if !q.Quiet("Europe/Paris|mon", 22) || !q.Quiet("Asia/Tokyo|tue", 8) || q.Quiet("mon", 22) {
		t.Fatalf("each level keeps its zone: %v", q)
	}
	// Monday 22:30 in Paris in January is 21:30 UTC; in July it is 20:30 UTC.
	for _, at := range []time.Time{time.Date(2027, 1, 4, 21, 30, 0, 0, time.UTC), time.Date(2027, 7, 5, 20, 30, 0, 0, time.UTC)} {
		if !q.QuietAt(at) {
			t.Errorf("22:30 in Paris is quiet all year, but %v isn't", at)
		}
	}
	// Tuesday 08:30 in Tokyo is Monday 23:30 UTC.
	if !q.QuietAt(time.Date(2027, 1, 4, 23, 30, 0, 0, time.UTC)) {
		t.Error("the level below adds its hours on its own clock")
	}
}

func TestQuietHoursZoneRefusedWhenUnknownOnlyWhenSaved(t *testing.T) {
	t.Parallel()
	bad := settings.QuietHours{"Mars/Olympus|mon": {1}}
	if err := (Chain{Repo: level(repoRef, one(QuietHours, set(bad)))}).Validate(plainServer()); err == nil {
		t.Fatal("a zone nobody knows was saved")
	}
	// A value saved before, whose zone can't be read, keeps all time quiet.
	q := resolveOK(t, Chain{Repo: level(repoRef, one(QuietHours, set(bad)))}, plainServer()).Limits().QuietHours
	if !q.QuietAt(time.Date(2027, 1, 5, 12, 0, 0, 0, time.UTC)) {
		t.Fatal("a zone that can't be read must count as quiet all day")
	}
}
