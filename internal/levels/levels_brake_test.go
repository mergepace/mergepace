package levels

import (
	"reflect"
	"testing"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/settings"
)

// The mode (trust design, section 1): nearest wins; a "stricter" lock lets
// lower levels move only towards Watch only; a value Mergepace can't read
// counts as Watch only, never as not set.
func TestMode(t *testing.T) {
	for _, tc := range []struct {
		name string
		c    Chain
		want string
	}{
		{"repository's own", Chain{Repo: level(repoRef, one(Mode, set(settings.ModeHandOut)))}, settings.ModeHandOut},
		{"workspace's value inherited", Chain{Repo: onRepo(one(Mode, set(settings.ModeWatch)), nil)}, settings.ModeWatch},
		{"stricter floor holds a looser repository", Chain{Org: level(orgRef, one(Mode, setLock(settings.ModeHandOut, Stricter))),
			Repo: level(repoRef, one(Mode, set(settings.ModeFull)))}, settings.ModeHandOut},
		{"stricter floor lets a stricter repository be", Chain{Org: level(orgRef, one(Mode, setLock(settings.ModeHandOut, Stricter))),
			Repo: level(repoRef, one(Mode, set(settings.ModeWatch)))}, settings.ModeWatch},
		{"unreadable is watch only", Chain{Repo: level(repoRef, one(Mode, set("turbo")))}, settings.ModeWatch},
	} {
		if got := resolveOK(t, tc.c, server()).Get(Mode).Value; got != tc.want {
			t.Errorf("%s: mode %v, want %s", tc.name, got, tc.want)
		}
	}
}

// The brake on merging (trust design, section 3): merges per hour, lower
// is stricter; stop after a bad merge, until_person › until_green › off. A
// value Mergepace can't use counts as the strictest, never as not set.
func TestBrake(t *testing.T) {
	for _, tc := range []struct {
		name string
		s    Setting
		c    Chain
		want any
	}{
		{"server's cap", MaxPerHour, Chain{}, mergerule.DefaultMaxPerHour},
		{"repository's own cap", MaxPerHour, Chain{Repo: level(repoRef, one(MaxPerHour, set(100)))}, 100},
		{"stricter floor holds a higher cap", MaxPerHour, Chain{Org: level(orgRef, one(MaxPerHour, setLock(10, Stricter))),
			Repo: level(repoRef, one(MaxPerHour, set(100)))}, 10},
		{"stricter floor lets a lower cap be", MaxPerHour, Chain{Org: level(orgRef, one(MaxPerHour, setLock(10, Stricter))),
			Repo: level(repoRef, one(MaxPerHour, set(3)))}, 3},
		{"cap out of range is 1", MaxPerHour, Chain{Repo: level(repoRef, one(MaxPerHour, set(mergerule.MaxMaxPerHour+1)))}, 1},
		{"zero cap is 1", MaxPerHour, Chain{Repo: level(repoRef, one(MaxPerHour, set(0)))}, 1},
		{"server's stop", StopAfterBreak, Chain{}, mergerule.StopUntilGreen},
		{"repository's own stop", StopAfterBreak, Chain{Repo: level(repoRef, one(StopAfterBreak, set(mergerule.StopOff)))}, mergerule.StopOff},
		{"stricter floor holds a looser stop", StopAfterBreak, Chain{Org: level(orgRef, one(StopAfterBreak, setLock(mergerule.StopUntilGreen, Stricter))),
			Repo: level(repoRef, one(StopAfterBreak, set(mergerule.StopOff)))}, mergerule.StopUntilGreen},
		{"stricter floor lets a stricter stop be", StopAfterBreak, Chain{Org: level(orgRef, one(StopAfterBreak, setLock(mergerule.StopUntilGreen, Stricter))),
			Repo: level(repoRef, one(StopAfterBreak, set(mergerule.StopUntilPerson)))}, mergerule.StopUntilPerson},
		{"unreadable stop is until a person", StopAfterBreak, Chain{Repo: level(repoRef, one(StopAfterBreak, set("sometimes")))}, mergerule.StopUntilPerson},
		// merge.fresh_base (#3764): on is stricter.
		{"server's fresh base", FreshBase, Chain{}, true},
		{"repository turns the fresh base off", FreshBase, Chain{Repo: level(repoRef, one(FreshBase, set(false)))}, false},
		{"stricter floor keeps the fresh base on", FreshBase, Chain{Org: level(orgRef, one(FreshBase, setLock(true, Stricter))),
			Repo: level(repoRef, one(FreshBase, set(false)))}, true},
		{"locked level keeps the fresh base on", FreshBase, Chain{Org: level(orgRef, one(FreshBase, setLock(true, Locked))),
			Repo: level(repoRef, one(FreshBase, set(false)))}, true},
		{"stricter floor that is off lets it be on", FreshBase, Chain{Org: level(orgRef, one(FreshBase, setLock(false, Stricter))),
			Repo: level(repoRef, one(FreshBase, set(true)))}, true},
		// merge.approval_carries_over (#5062): off is stricter.
		{"server's carry-over is off", ApprovalCarriesOver, Chain{}, false},
		{"repository turns carry-over on", ApprovalCarriesOver, Chain{Repo: level(repoRef, one(ApprovalCarriesOver, set(true)))}, true},
		{"stricter floor keeps carry-over off", ApprovalCarriesOver, Chain{Org: level(orgRef, one(ApprovalCarriesOver, setLock(false, Stricter))),
			Repo: level(repoRef, one(ApprovalCarriesOver, set(true)))}, false},
		{"locked level keeps carry-over off", ApprovalCarriesOver, Chain{Org: level(orgRef, one(ApprovalCarriesOver, setLock(false, Locked))),
			Repo: level(repoRef, one(ApprovalCarriesOver, set(true)))}, false},
		{"stricter floor that is on lets it be off", ApprovalCarriesOver, Chain{Org: level(orgRef, one(ApprovalCarriesOver, setLock(true, Stricter))),
			Repo: level(repoRef, one(ApprovalCarriesOver, set(false)))}, false},
		{"stricter floor that is on lets it be on", ApprovalCarriesOver, Chain{Org: level(orgRef, one(ApprovalCarriesOver, setLock(true, Stricter))),
			Repo: level(repoRef, one(ApprovalCarriesOver, set(true)))}, true},
		// merge.auto_revert (#5306): off is stricter (it writes).
		{"server's auto-revert is off", AutoRevert, Chain{}, false},
		{"repository turns auto-revert on", AutoRevert, Chain{Repo: level(repoRef, one(AutoRevert, set(true)))}, true},
		{"workspace turns auto-revert on", AutoRevert, Chain{Repo: onRepo(one(AutoRevert, set(true)), nil)}, true},
		{"repository keeps auto-revert off under an organization's on", AutoRevert, Chain{Org: level(orgRef, one(AutoRevert, set(true))),
			Repo: level(repoRef, one(AutoRevert, set(false)))}, false},
		{"stricter floor keeps auto-revert off", AutoRevert, Chain{Org: level(orgRef, one(AutoRevert, setLock(false, Stricter))),
			Repo: level(repoRef, one(AutoRevert, set(true)))}, false},
		{"locked level keeps auto-revert off", AutoRevert, Chain{Org: level(orgRef, one(AutoRevert, setLock(false, Locked))),
			Repo: level(repoRef, one(AutoRevert, set(true)))}, false},
		{"stricter floor that is on lets auto-revert be off", AutoRevert, Chain{Org: level(orgRef, one(AutoRevert, setLock(true, Stricter))),
			Repo: level(repoRef, one(AutoRevert, set(false)))}, false},
	} {
		if got := resolveOK(t, tc.c, server()).Get(tc.s).Value; got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
	// A fresh base value that can't be read is refused, never taken as off.
	if _, err := Resolve(Chain{Repo: level(repoRef, one(FreshBase, set("off")))}, server()); err == nil {
		t.Error("unreadable fresh base: resolved, want refused")
	}
	// Nor a carry-over value that can't be read: never taken as on.
	if _, err := Resolve(Chain{Repo: level(repoRef, one(ApprovalCarriesOver, set("on")))}, server()); err == nil {
		t.Error("unreadable carry-over: resolved, want refused")
	}
	if _, err := Resolve(Chain{Repo: level(repoRef, one(AutoRevert, set("on")))}, server()); err == nil {
		t.Error("unreadable auto-revert: resolved, want refused")
	}
	for _, l := range []Level{
		{Ref: orgRef, Settings: one(ApprovalCarriesOver, set("on"))},
		{Ref: orgRef, Settings: one(AutoRevert, set("on"))},
		{Ref: orgRef, Settings: one(MaxPerHour, set(0))},
		{Ref: orgRef, Settings: one(MaxPerHour, set(mergerule.MaxMaxPerHour+1))},
		{Ref: orgRef, Settings: one(StopAfterBreak, set("sometimes"))},
		{Ref: orgRef, Settings: one(StopAfterBreak, set(""))},
		{Ref: orgRef, Settings: one(FreshBase, set("off"))},
	} {
		if err := l.Validate(); err == nil {
			t.Errorf("%+v: saved", l.Settings)
		}
	}
}

// Settings.Merge.MaxPerHour 0 means "not set": a level carrying today's
// settings leaves the cap out, so it gets the level above's value (or the
// server's), never 0 as a set value, which would count as 1 and which
// Validate refuses.
func TestUnsetMaxPerHourIsNotCarriedAsZero(t *testing.T) {
	st := settings.Settings{Merge: &mergerule.Policy{}}
	repo := Level{Ref: repoRef, Settings: map[Setting]Entry{}}
	if n := st.Merge.MaxPerHour; n != 0 {
		repo.Settings[MaxPerHour] = set(n)
	}
	if e, ok := repo.Settings[MaxPerHour]; ok || e.IsSet() {
		t.Fatalf("0 carried as a set value: %+v", e)
	}
	if err := repo.Validate(); err != nil {
		t.Fatalf("level without the cap: %v", err)
	}
	if got := resolveOK(t, Chain{Org: level(orgRef, one(MaxPerHour, set(20))), Repo: &repo}, server()).Get(MaxPerHour); got.Value != 20 || got.From.Kind != Org {
		t.Errorf("unset cap: %+v, want the organization's 20", got)
	}
	if got := resolveOK(t, Chain{Repo: &repo}, server()).Get(MaxPerHour); got.Value != mergerule.DefaultMaxPerHour {
		t.Errorf("unset cap with nothing above: %+v, want the server's %d", got, mergerule.DefaultMaxPerHour)
	}
	if err := (Level{Ref: repoRef, Settings: one(MaxPerHour, set(st.Merge.MaxPerHour))}).Validate(); err == nil {
		t.Error("0 as a set value saved")
	}
}

// risky_found_off is locked like risky_files: a "locked" level above keeps
// its list, a "stricter" one lets lower levels turn off only what it turns
// off (none when it sets nothing), and a list that can't be read turns
// nothing off, never the list from above.
func TestRiskyFoundOffLocks(t *testing.T) {
	off := []string{"db/migrate/**"}
	for _, tc := range []struct {
		name string
		org  Entry
		repo Entry
		want []string
	}{
		{"open", set([]string{"go.mod"}), set(off), off},
		{"locked", setLock([]string{"go.mod"}, Locked), set(off), []string{"go.mod"}},
		{"stricter keeps only what the floor turns off", setLock([]string{"go.mod", "db/migrate/**"}, Stricter), set([]string{"db/migrate/**", "CODEOWNERS"}), off},
		{"stricter with nothing turned off", Entry{Lock: Stricter}, set(off), []string{}},
		{"unreadable turns nothing off", set([]string{"go.mod"}), set([]string{"two words"}), []string{}},
	} {
		c := Chain{Org: level(orgRef, one(RiskyFoundOff, tc.org)), Repo: level(repoRef, one(RiskyFoundOff, tc.repo))}
		eff, err := Resolve(c, server())
		if err != nil && tc.name != "locked" {
			t.Fatalf("%s: Resolve: %v", tc.name, err)
		}
		if got := eff.Get(RiskyFoundOff).Value; !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: got %#v, want %#v", tc.name, got, tc.want)
		}
	}
}

// Starting agents paused: paused wins at every level, so a lower level can
// always pause, whatever is locked above, and a lock (or "only stricter")
// on paused stops lower levels from un-pausing. A value Mergepace can't
// read counts as paused.
func TestStartsPausedWins(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		org  *Entry
		repo *Entry
		want bool
		from Ref
	}{
		{name: "nothing set: the server's", want: false, from: serverRef},
		{name: "open: the repository pauses", org: &Entry{Value: false}, repo: &Entry{Value: true}, want: true, from: repoRef},
		{name: "open: the organization's pause holds below", org: &Entry{Value: true}, repo: &Entry{Value: false}, want: true, from: orgRef},
		{name: "locked not paused: pausing below is never blocked", org: &Entry{Value: false, Lock: Locked}, repo: &Entry{Value: true}, want: true, from: repoRef},
		{name: "locked without a value: pausing below is never blocked", org: &Entry{Lock: Locked}, repo: &Entry{Value: true}, want: true, from: repoRef},
		{name: "stricter not paused: pausing below is kept", org: &Entry{Value: false, Lock: Stricter}, repo: &Entry{Value: true}, want: true, from: repoRef},
		{name: "locked paused: un-pausing below doesn't apply", org: &Entry{Value: true, Lock: Locked}, repo: &Entry{Value: false}, want: true, from: orgRef},
		{name: "stricter paused: un-pausing below doesn't apply", org: &Entry{Value: true, Lock: Stricter}, repo: &Entry{Value: false}, want: true, from: orgRef},
		{name: "a value it can't read is paused", org: &Entry{Value: false}, repo: &Entry{Value: "no"}, want: true, from: repoRef},
	}
	for _, tc := range cases {
		c := Chain{Org: level(orgRef, nil), Repo: level(repoRef, nil)}
		if tc.org != nil {
			c.Org.Settings = one(StartsPaused, *tc.org)
		}
		if tc.repo != nil {
			c.Repo.Settings = one(StartsPaused, *tc.repo)
		}
		got := resolveOK(t, c, server()).Get(StartsPaused)
		if !got.Set || got.Value != tc.want || got.From != tc.from {
			t.Errorf("%s: %+v, want %v from %v", tc.name, got, tc.want, tc.from)
		}
	}
	// Only a dropped value set anywhere, the server's included: paused.
	srv := server()
	delete(srv.Settings, StartsPaused)
	c := Chain{Repo: level(repoRef, one(StartsPaused, set(1)))}
	if got := resolveOK(t, c, srv).Get(StartsPaused); got.Value != true || got.From != repoRef {
		t.Errorf("only a value it can't read: %+v, want paused", got)
	}
	// Un-pausing is looser; pausing never is.
	if !LooserThan(StartsPaused, true, false) || LooserThan(StartsPaused, false, true) || LooserThan(StartsPaused, true, true) {
		t.Error("LooserThan doesn't say un-pausing is looser")
	}
}

// Most open tasks and Most waiting workers (#6042): the server's default
// when nothing sets them, the lowest wins under "only stricter" (a lower
// level can't raise them), and a value out of range is refused, never read
// as looser.
func TestPerRepositoryLimits(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		s    Setting
		def  int
		most int
	}{
		{MaxOpenTasks, settings.DefaultMaxOpenTasks, settings.MaxMaxOpenTasks},
		{MaxWaiting, settings.DefaultMaxWaiting, settings.MaxMaxWaiting},
		{MaxOpenPerFolder, settings.DefaultMaxOpenPerFolder, settings.MaxMaxOpenPerFolder},
	} {
		if got := resolveOK(t, Chain{}, server()).Get(tc.s); got.Value != tc.def {
			t.Errorf("%s: nothing set gives %v, want %d", tc.s, got.Value, tc.def)
		}
		c := Chain{Org: level(orgRef, one(tc.s, setLock(5, Stricter))), Repo: level(repoRef, one(tc.s, set(50)))}
		if got := resolveOK(t, c, server()).Get(tc.s); got.Value != 5 {
			t.Errorf("%s: a repository raised it above the organization's: %v, want 5", tc.s, got.Value)
		}
		c = Chain{Org: level(orgRef, one(tc.s, set(5))), Repo: level(repoRef, one(tc.s, set(2)))}
		if got := resolveOK(t, c, server()).Get(tc.s); got.Value != 2 {
			t.Errorf("%s: a repository's lower value: %v, want 2", tc.s, got.Value)
		}
		for _, bad := range []int{0, -1, tc.most + 1} {
			if err := (Level{Ref: repoRef, Settings: one(tc.s, set(bad))}).Validate(); err == nil {
				t.Errorf("%s = %d: Validate took it", tc.s, bad)
			}
		}
		if err := (Level{Ref: repoRef, Settings: one(tc.s, set(tc.most))}).Validate(); err != nil {
			t.Errorf("%s = %d: %v", tc.s, tc.most, err)
		}
		c = Chain{Org: level(orgRef, one(tc.s, set(4))), Repo: level(repoRef, one(tc.s, set("10")))}
		if _, err := Resolve(c, server()); err == nil {
			t.Errorf("%s of another type: not refused", tc.s)
		}
		if !LooserThan(tc.s, 2, 3) || LooserThan(tc.s, 2, 1) {
			t.Errorf("%s: higher isn't looser", tc.s)
		}
	}
}

// The planner skip limit (#6107): the server's value when nothing sets it,
// the lowest wins under "only stricter", off (0) is the loosest so a lower
// level can't turn it off or raise it, and a number Mergepace can't read
// counts as the default, never as off.
func TestPlannerSkipLimit(t *testing.T) {
	t.Parallel()
	if got := resolveOK(t, Chain{}, server()).Get(PlannerSkipLimit); got.Value != config.DefaultPlannerSkipLimit {
		t.Errorf("nothing set gives %v, want %d", got.Value, config.DefaultPlannerSkipLimit)
	}
	for name, tc := range map[string]struct{ org, repo, want int }{
		"raised above a locked limit":     {3, 20, 3},
		"turned off below a locked limit": {3, 0, 3},
		"lowered":                         {8, 2, 2},
	} {
		c := Chain{Org: level(orgRef, one(PlannerSkipLimit, setLock(tc.org, Stricter))), Repo: level(repoRef, one(PlannerSkipLimit, set(tc.repo)))}
		if got := resolveOK(t, c, server()).Get(PlannerSkipLimit); got.Value != tc.want {
			t.Errorf("%s: %v, want %d", name, got.Value, tc.want)
		}
	}
	c := Chain{Org: level(orgRef, one(PlannerSkipLimit, setLock(0, Stricter))), Repo: level(repoRef, one(PlannerSkipLimit, set(4)))}
	if got := resolveOK(t, c, server()).Get(PlannerSkipLimit); got.Value != 4 {
		t.Errorf("a repository may turn it on under an org that has it off: %v, want 4", got.Value)
	}
	d, _ := Lookup(PlannerSkipLimit)
	for _, n := range []int{0, 1, config.MaxPlannerSkipLimit} {
		if !d.ok(n) {
			t.Errorf("%d not accepted", n)
		}
	}
	for _, n := range []int{-1, config.MaxPlannerSkipLimit + 1} {
		if d.ok(n) {
			t.Errorf("%d accepted", n)
		}
		if got := d.fix(n); got != config.DefaultPlannerSkipLimit {
			t.Errorf("%d read as %v, want the default", n, got)
		}
	}
	if !LooserThan(PlannerSkipLimit, 3, 0) || !LooserThan(PlannerSkipLimit, 3, 9) || LooserThan(PlannerSkipLimit, 0, 3) || LooserThan(PlannerSkipLimit, 9, 3) {
		t.Error("off and higher aren't looser")
	}
}
