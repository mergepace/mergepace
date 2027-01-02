package web

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
)

// limitsLevelsSite is the usage site with settings at levels on (a fake
// store), so Longest run, Review rounds and Hours can be saved.
func limitsLevelsSite(t *testing.T) (usageSite, *pageLevels) {
	t.Helper()
	return limitsLevelsSiteAs(t, "admin")
}

// limitsLevelsSiteAs is limitsLevelsSite for a person with perm.
func limitsLevelsSiteAs(t *testing.T, perm string) (usageSite, *pageLevels) {
	t.Helper()
	u := newUsageSite(t, perm)
	fl := &pageLevels{apiLevels: newAPILevels(), ownerID: "50"}
	u.app.levelsRepoOf = func(_ context.Context, repo string, _ repoIDRead) (store.Repository, error) {
		return store.Repository{Host: "github.com", OwnerID: "50", RepoID: "9", OwnerLogin: "acme", Name: repo}, nil
	}
	u.app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return fl })
	return u, fl
}

// The three rows have controls, and what is saved is what agents get:
// read back through levels.
func TestMoreLimitsLevelRowsSaveAndReadBack(t *testing.T) {
	t.Parallel()
	u, fl := limitsLevelsSite(t)
	b := u.page()
	for _, want := range []string{`name="run_minutes" value="180"`, `name="review_rounds" value="3"`, `name="quiet_start"`, `name="quiet_zone"`} {
		if !strings.Contains(b, want) {
			t.Fatalf("the fold doesn't have %q:\n%s", want, b)
		}
	}
	if strings.Contains(b, "Shown only") {
		t.Errorf("a row is still shown only")
	}
	// Shorter saves at once with Saved and Undo.
	code, b := u.postLimits(url.Values{"run_minutes": {"120"}, "v": {u.limitsVersion()}}, true)
	if code != http.StatusOK || !strings.Contains(b, "Saved: Longest run 180 minutes → 120 minutes") || !strings.Contains(b, ">Undo</button>") {
		t.Fatalf("shorter run: %d\n%s", code, b)
	}
	if got := fl.level(apiRepo).Level.Settings[levels.RunMinutes].Value; got != 120 {
		t.Fatalf("stored run_minutes %v, want 120", got)
	}
	// Fewer rounds, the same.
	code, b = u.postLimits(url.Values{"review_rounds": {"2"}, "v": {u.limitsVersion()}}, true)
	if code != http.StatusOK || !strings.Contains(b, "Review rounds 3 rounds → 2 rounds") {
		t.Fatalf("fewer rounds: %d\n%s", code, b)
	}
	if got := fl.level(apiRepo).Level.Settings[levels.ReviewRounds].Value; got != 2 {
		t.Fatalf("stored review_rounds %v, want 2", got)
	}
	// Longer asks "Looser:" first and saves on the yes button.
	code, b = u.postLimits(url.Values{"run_minutes": {"300"}, "v": {u.limitsVersion()}}, true)
	if code != http.StatusOK || !strings.Contains(b, "Looser:") || !strings.Contains(b, `class="primary">`) || strings.Contains(b, "Use it") {
		t.Fatalf("longer run: %d\n%s", code, b)
	}
	if got := fl.level(apiRepo).Level.Settings[levels.RunMinutes].Value; got != 120 {
		t.Fatalf("saved before the yes button: %v", got)
	}
	// the yes button sends back the key it was shown.
	key := fieldAfter(b, `name="confirm" value="`, `"`)
	code, b = u.postLimits(url.Values{"run_minutes": {"300"}, "confirm": {key}, "v": {u.limitsVersion()}}, true)
	if code != http.StatusOK || !strings.Contains(b, "Saved: Longest run 120 minutes → 300 minutes") {
		t.Fatalf("use it: %d\n%s", code, b)
	}
	if got := fl.level(apiRepo).Level.Settings[levels.RunMinutes].Value; got != 300 {
		t.Fatalf("stored run_minutes %v, want 300", got)
	}
	// Out of range is refused with what to do.
	code, b = u.postLimits(url.Values{"review_rounds": {"99"}, "v": {u.limitsVersion()}}, true)
	if !strings.Contains(b, "Nothing was saved") || fl.level(apiRepo).Level.Settings[levels.ReviewRounds].Value != 2 {
		t.Fatalf("out of range: %d\n%s", code, b)
	}
}

// Undo of a value that wasn't set here puts the repository back to
// following the level above.
func TestMoreLimitsUndoFollowsLevelAbove(t *testing.T) {
	t.Parallel()
	u, fl := limitsLevelsSite(t)
	code, b := u.postLimits(url.Values{"review_rounds": {"2"}, "v": {u.limitsVersion()}}, true)
	if code != http.StatusOK || !strings.Contains(b, `name="unset" value="1"`) {
		t.Fatalf("save: %d\n%s", code, b)
	}
	// Undo raises the value in force, so it asks first.
	form := url.Values{"review_rounds": {"3"}, "unset": {"1"}, "v": {u.limitsVersion()}}
	code, b = u.postLimits(form, true)
	if code != http.StatusOK || !strings.Contains(b, "Looser:") {
		t.Fatalf("undo: %d\n%s", code, b)
	}
	form.Set("confirm", fieldAfter(b, `name="confirm" value="`, `"`))
	form.Set("v", u.limitsVersion())
	u.postLimits(form, true)
	if e := fl.level(apiRepo).Level.Settings[levels.ReviewRounds]; e.IsSet() {
		t.Fatalf("still set here after Undo: %v", e.Value)
	}
}

// Hours are picked, saved as hours per day, and more hours save at
// once while fewer ask first; Remove and Undo put them back.
func TestMoreLimitsQuietHoursPicked(t *testing.T) {
	t.Parallel()
	u, fl := limitsLevelsSite(t)
	pick := url.Values{"quiet_hours": {"set"}, "quiet_start": {"22"}, "quiet_end": {"6"}, "quiet_days": {"fri"}, "v": {u.limitsVersion()}}
	code, b := u.postLimits(pick, true)
	if code != http.StatusOK || !strings.Contains(b, "Saved: Hours none → 22:00 to 06:00, Fri") {
		t.Fatalf("pick: %d\n%s", code, b)
	}
	q, _ := fl.level(apiRepo).Level.Settings[levels.QuietHours].Value.(settings.QuietHours)
	if len(q["fri"]) != 2 || len(q["sat"]) != 6 || q["sat"][0] != 0 {
		t.Fatalf("stored quiet hours %v, want Fri 22 and 23 and Sat 0 to 5", q)
	}
	// Fewer hours (a shorter night) are looser: asked first.
	pick.Set("quiet_end", "23")
	pick.Set("v", u.limitsVersion())
	code, b = u.postLimits(pick, true)
	if code != http.StatusOK || !strings.Contains(b, "Looser:") {
		t.Fatalf("fewer: %d\n%s", code, b)
	}
	// Remove: fewer hours as well.
	code, b = u.postLimits(url.Values{"quiet_hours": {"remove"}, "v": {u.limitsVersion()}}, true)
	if code != http.StatusOK || !strings.Contains(b, "Looser:") {
		t.Fatalf("remove: %d\n%s", code, b)
	}
	// No day ticked: refused.
	code, b = u.postLimits(url.Values{"quiet_hours": {"set"}, "quiet_start": {"1"}, "quiet_end": {"2"}, "v": {u.limitsVersion()}}, true)
	if !strings.Contains(b, "tick at least one day") {
		t.Fatalf("no day: %d\n%s", code, b)
	}
}

// A lock from above leaves no control and refuses a post; "only stricter"
// refuses a looser value; a value that can't be read fails closed.
func TestMoreLimitsLevelRowsHonourLocks(t *testing.T) {
	t.Parallel()
	u, fl := limitsLevelsSite(t)
	fl.put(apiOrg, levels.RunMinutes, levels.Entry{Value: 60, Lock: levels.Locked})
	fl.put(apiOrg, levels.ReviewRounds, levels.Entry{Value: 2, Lock: levels.Stricter})
	fl.put(apiOrg, levels.QuietHours, levels.Entry{Value: settings.QuietHours{"mon": {3}}, Lock: levels.Locked})
	b := u.page()
	for _, key := range []string{"run_minutes", "quiet_hours"} {
		if strings.Contains(b, `name="`+key+`" value=`) {
			t.Errorf("%s has a control under a lock", key)
		}
	}
	if !strings.Contains(b, "Set by the workspace") {
		t.Errorf("the lock isn't named:\n%s", b)
	}
	code, b := u.postLimits(url.Values{"run_minutes": {"30"}, "v": {u.limitsVersion()}}, true)
	if !strings.Contains(b, "locked") || fl.level(apiRepo).Level.Settings[levels.RunMinutes].IsSet() {
		t.Fatalf("locked post: %d\n%s", code, b)
	}
	// Only stricter: 3 rounds is looser than the organization's 2.
	code, b = u.postLimits(url.Values{"review_rounds": {"3"}, "v": {u.limitsVersion()}}, true)
	if fl.level(apiRepo).Level.Settings[levels.ReviewRounds].IsSet() || !strings.Contains(b, "Nothing was saved") {
		t.Fatalf("looser than the floor: %d\n%s", code, b)
	}
	// Fewer is fine.
	code, b = u.postLimits(url.Values{"review_rounds": {"1"}, "v": {u.limitsVersion()}}, true)
	if got := fl.level(apiRepo).Level.Settings[levels.ReviewRounds].Value; code != http.StatusOK || got != 1 {
		t.Fatalf("stricter: %d %v\n%s", code, got, b)
	}
}

func TestMoreLimitsUnreadableValueFailsClosed(t *testing.T) {
	t.Parallel()
	u, fl := limitsLevelsSite(t)
	// A locked value that can't be used: levels refuse to resolve, so
	// nothing shows as a number to change and nothing saves.
	fl.put(apiOrg, levels.ReviewRounds, levels.Entry{Value: "many", Lock: levels.Locked})
	b := u.page()
	if strings.Contains(b, `name="review_rounds" value=`) || strings.Contains(b, `name="run_minutes" value=`) {
		t.Fatalf("an unreadable value leaves a control:\n%s", b)
	}
	code, b := u.postLimits(url.Values{"run_minutes": {"60"}, "v": {"x"}}, true)
	if !strings.Contains(b, "ouldn't read") || fl.level(apiRepo).Level.Settings[levels.RunMinutes].IsSet() {
		t.Fatalf("saved while unreadable: %d\n%s", code, b)
	}
}

// Without settings at levels the three rows say so and take no saves.
func TestMoreLimitsLevelRowsNeedLevels(t *testing.T) {
	t.Parallel()
	u := newUsageSite(t, "admin")
	b := u.page()
	if !strings.Contains(b, "Not available yet") || strings.Contains(b, `name="run_minutes" value=`) {
		t.Fatalf("rows without levels:\n%s", b)
	}
	code, b := u.postLimits(url.Values{"run_minutes": {"60"}, "v": {u.limitsVersion()}}, true)
	if !strings.Contains(b, "Nothing was saved") {
		t.Fatalf("save without levels: %d\n%s", code, b)
	}
}

// The form sends the zone its hours are on; they are kept on that zone, and the
// form then shows the days that have them.
func TestMoreLimitsQuietHoursLocalZone(t *testing.T) {
	t.Parallel()
	u, fl := limitsLevelsSite(t)
	u.onClock("Asia/Kolkata")
	if b := u.page(); !strings.Contains(b, `name="quiet_zone" value="Asia/Kolkata"`) {
		t.Fatalf("the form doesn't send the zone:\n%s", b)
	}
	pick := url.Values{"quiet_hours": {"set"}, "quiet_zone": {"Asia/Kolkata"}, "quiet_start": {"9"}, "quiet_end": {"10"}, "quiet_days": {"mon"}, "v": {u.limitsVersion()}}
	code, b0 := u.postLimits(pick, true)
	if code != http.StatusOK {
		t.Fatalf("pick: %d\n%s", code, b0)
	}
	q, _ := fl.level(apiRepo).Level.Settings[levels.QuietHours].Value.(settings.QuietHours)
	if !slices.Equal(q.Zones(), []string{"Asia/Kolkata"}) || !slices.Equal(q.Part("Asia/Kolkata")["mon"], []int{9}) {
		t.Fatalf("stored %v, want Monday 9 on Kolkata's clock", q)
	}
	// With hours set here, the days that have hours are ticked.
	b := u.page()
	if !strings.Contains(b, `name="quiet_days" value="mon" checked`) || strings.Contains(b, `name="quiet_days" value="fri" checked`) {
		t.Fatalf("saved days not ticked (Mon only):\n%s", b)
	}
	pick.Set("quiet_zone", "Not/AZone")
	pick.Set("v", u.limitsVersion())
	if code, b := u.postLimits(pick, true); !strings.Contains(b, "your time zone") {
		t.Fatalf("bad zone: %d\n%s", code, b)
	}
}

func fieldAfter(s, a, b string) string {
	i := strings.Index(s, a)
	if i < 0 {
		return ""
	}
	s = s[i+len(a):]
	if j := strings.Index(s, b); j >= 0 {
		return s[:j]
	}
	return ""
}

// #225: each More limits row draws the shared marker: Set here with "Use
// the organization acme value", which takes the own value back at once when
// that is stricter; read-only viewers see the marker and no button.
func TestMoreLimitsMarkerAndUseTheLevelValue(t *testing.T) {
	t.Parallel()
	u, fl := limitsLevelsSite(t)
	fl.put(apiOrg, levels.RunMinutes, levels.Entry{Value: 60})
	fl.put(apiRepo, levels.RunMinutes, levels.Entry{Value: 90})
	b := u.page()
	for _, want := range []string{`aria-label="Use the workspace value: Longest run">Use the workspace value</button>`, ">Changed here</span>"} {
		if !strings.Contains(b, want) {
			t.Fatalf("the fold lacks %q\n%s", want, b)
		}
	}
	if code, b := u.postLimits(url.Values{"run_minutes": {"90"}, unsetField: {"1"}, "v": {u.limitsVersion()}}, true); code != http.StatusOK || fl.level(apiRepo).Level.Settings[levels.RunMinutes].IsSet() {
		t.Fatalf("use the organization value: %d\n%s", code, b)
	}
	if b := u.page(); strings.Contains(b, "Changed here") || strings.Contains(b, useWorkspaceValue) {
		t.Errorf("after:\n%s", b)
	}
	ro, rfl := limitsLevelsSiteAs(t, "write")
	rfl.put(apiOrg, levels.RunMinutes, levels.Entry{Value: 60})
	rfl.put(apiRepo, levels.RunMinutes, levels.Entry{Value: 90})
	if b := ro.page(); !strings.Contains(b, ">Changed here</span>") || strings.Contains(b, "Use the organization acme value") {
		t.Errorf("read-only:\n%s", b)
	}
}

// A lock from above is a "Locked by ..." link to that level's How much tab;
// the repository's own value kept below it is said, and "Use the locked
// value and forget mine" removes it even though the row is locked.
func TestMoreLimitsKeptBelowLockAndForget(t *testing.T) {
	t.Parallel()
	u, fl := limitsLevelsSite(t)
	fl.put(apiOrg, levels.RunMinutes, levels.Entry{Value: 60, Lock: levels.Locked})
	fl.put(apiRepo, levels.RunMinutes, levels.Entry{Value: 30})
	b := u.page()
	for _, want := range []string{`href="/w/acme/defaults"`, "Set by the workspace", "Only workspace admins can change this.",
		"This repository&#39;s own value (30 minutes) is kept but doesn&#39;t apply while the workspace locks this. It applies again if they unlock.",
		"Use the locked value and forget mine"} {
		if !strings.Contains(b, want) {
			t.Fatalf("the fold lacks %q\n%s", want, b)
		}
	}
	if code, b := u.postLimits(url.Values{"run_minutes": {"60"}, unsetField: {"1"}, "v": {u.limitsVersion()}}, true); code != http.StatusOK || fl.level(apiRepo).Level.Settings[levels.RunMinutes].IsSet() {
		t.Fatalf("forget: %d\n%s", code, b)
	}
	if strings.Contains(u.page(), "is kept but") {
		t.Errorf("the sentence stays after forgetting")
	}
}

// Biggest task, Plan limits and Use what's left before the reset: each has a
// form under its row, saves at the repository's level and reads back; a
// lower limit saves at once, a higher one asks "Looser:" first; Undo puts
// the old value back; each refusal says what to change.
func TestMoreLimitsFormRowsSaveAndReadBack(t *testing.T) {
	t.Parallel()
	u, fl := limitsLevelsSite(t)
	b := u.page()
	for _, want := range []string{"Biggest task", "Also hold big tasks", "Plan limits", `name="percent"`, "Use what's left before the reset", `name="leftover"`} {
		if !strings.Contains(b, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if strings.Contains(b, `name="all"`) {
		t.Errorf("a repository's plan limit offers \"holds all\", which reaches only itself")
	}
	set := func(form url.Values) (int, string) {
		form.Set("v", u.limitsVersion())
		return u.postLimits(form, true)
	}
	code, b := set(url.Values{"limit": {"biggest_task"}, "amount": {"900k"}, "hold": {"1"}})
	if code != http.StatusOK || !strings.Contains(b, "Saved: Biggest task none → 900k tokens, big tasks held") {
		t.Fatalf("biggest: %d\n%s", code, b)
	}
	if got, _ := fl.level(apiRepo).Level.Settings[levels.BiggestTask].Value.(settings.BiggestTask); got != (settings.BiggestTask{Amount: 900_000, HoldBig: true}) {
		t.Fatalf("stored %+v", got)
	}
	code, b = set(url.Values{"limit": {"plan_limit"}, "percent": {"80"}})
	if code != http.StatusOK || !strings.Contains(b, "Saved: Plan limits 95% → 80%") {
		t.Fatalf("plan: %d\n%s", code, b)
	}
	// A higher percent is looser: asked first, saved on the yes button.
	form := url.Values{"limit": {"plan_limit"}, "percent": {"90"}}
	code, b = set(form)
	if code != http.StatusOK || !strings.Contains(b, "Looser: agents keep starting until a plan is 90% used, instead of 80%.") {
		t.Fatalf("looser plan: %d\n%s", code, b)
	}
	if got, _ := fl.level(apiRepo).Level.Settings[levels.PlanLimit].Value.(settings.PlanLimit); got.Percent != 80 {
		t.Fatalf("saved before the yes button: %+v", got)
	}
	form.Set("confirm", fieldAfter(b, `name="confirm" value="`, `"`))
	if code, b = set(form); code != http.StatusOK || !strings.Contains(b, "Saved: Plan limits 80% → 90%") {
		t.Fatalf("use it: %d\n%s", code, b)
	}
	// Use what's left: turning it on is looser.
	form = url.Values{"limit": {"use_leftover"}, "leftover": {"1"}}
	code, b = set(form)
	if code != http.StatusOK || !strings.Contains(b, "Looser: in the last hour before a reset") {
		t.Fatalf("leftover: %d\n%s", code, b)
	}
	form.Set("confirm", fieldAfter(b, `name="confirm" value="`, `"`))
	set(form)
	if on, _ := fl.level(apiRepo).Level.Settings[levels.UseLeftover].Value.(bool); !on {
		t.Fatalf("use_leftover not on")
	}
	// Off again (stricter) saves at once; Undo puts it back on, asking first.
	code, b = set(url.Values{"limit": {"use_leftover"}})
	if code != http.StatusOK || !strings.Contains(b, "Saved: Use what&#39;s left before the reset on → off") {
		t.Fatalf("off: %d\n%s", code, b)
	}
	// The same value again changes nothing.
	if _, b = set(url.Values{"limit": {"use_leftover"}}); !strings.Contains(b, "Nothing changed") {
		t.Fatalf("again:\n%s", b)
	}
	// "Use the organization value" takes the repository's own value back.
	// No biggest task is looser than 900k tokens, so it asks first.
	form = url.Values{"limit": {"biggest_task"}, unsetField: {"1"}}
	code, b = set(form)
	if code != http.StatusOK || !strings.Contains(b, "Looser: no biggest task, instead of 900k tokens.") {
		t.Fatalf("unset: %d\n%s", code, b)
	}
	form.Set("confirm", fieldAfter(b, `name="confirm" value="`, `"`))
	set(form)
	if fl.level(apiRepo).Level.Settings[levels.BiggestTask].IsSet() {
		t.Fatalf("still set after the yes button")
	}
}

func TestMoreLimitsFormRowsRefuseAndLock(t *testing.T) {
	t.Parallel()
	u, fl := limitsLevelsSite(t)
	for _, c := range []struct {
		form url.Values
		want string
	}{
		{url.Values{"limit": {"biggest_task"}, "amount": {"lots"}}, "type the biggest task as a number of tokens"},
		{url.Values{"limit": {"biggest_task"}, "amount": {"1"}}, "type the biggest task as a number of tokens"},
		{url.Values{"limit": {"plan_limit"}, "percent": {"0"}}, "the plan limit must be a whole number from 1 to 100"},
		{url.Values{"limit": {"plan_limit"}, "percent": {"101"}}, "the plan limit must be a whole number from 1 to 100"},
	} {
		c.form.Set("v", u.limitsVersion())
		code, b := u.postLimits(c.form, true)
		if !strings.Contains(b, "Nothing was saved") || !strings.Contains(b, c.want) || code == http.StatusOK && fl.level(apiRepo).Level.Settings[levels.BiggestTask].IsSet() {
			t.Errorf("%v: %d\n%s", c.form, code, b)
		}
	}
}

func TestMoreLimitsFormRowsLockedAbove(t *testing.T) {
	t.Parallel()
	u, fl := limitsLevelsSite(t)
	fl.put(apiOrg, levels.PlanLimit, levels.Entry{Value: settings.PlanLimit{Percent: 70}, Lock: levels.Locked})
	b := u.page()
	if strings.Contains(b, `name="percent"`) || !strings.Contains(b, "Set by the workspace") {
		t.Errorf("locked row still has a form:\n%s", b)
	}
	code, b := u.postLimits(url.Values{"limit": {"plan_limit"}, "percent": {"50"}, "v": {u.limitsVersion()}}, true)
	if !strings.Contains(b, "locked") || fl.level(apiRepo).Level.Settings[levels.PlanLimit].IsSet() {
		t.Fatalf("locked post: %d\n%s", code, b)
	}
}

// A value that can't be read fails closed: no control, nothing saves.
func TestMoreLimitsFormRowsUnreadable(t *testing.T) {
	t.Parallel()
	u, fl := limitsLevelsSite(t)
	fl.put(apiOrg, levels.UseLeftover, levels.Entry{Value: "yes", Lock: levels.Locked})
	if b := u.page(); strings.Contains(b, `name="leftover"`) || strings.Contains(b, `name="percent"`) {
		t.Errorf("an unreadable value leaves a control")
	}
	code, b := u.postLimits(url.Values{"limit": {"plan_limit"}, "percent": {"50"}, "v": {"x"}}, true)
	if !strings.Contains(b, "ouldn't read") || fl.level(apiRepo).Level.Settings[levels.PlanLimit].IsSet() {
		t.Fatalf("saved while unreadable: %d\n%s", code, b)
	}
}

// Only stricter: the organization's 70% can't be raised here.
func TestMoreLimitsFormRowsOnlyStricter(t *testing.T) {
	t.Parallel()
	u, fl := limitsLevelsSite(t)
	fl.put(apiOrg, levels.PlanLimit, levels.Entry{Value: settings.PlanLimit{Percent: 70}, Lock: levels.Stricter})
	code, b := u.postLimits(url.Values{"limit": {"plan_limit"}, "percent": {"90"}, "v": {u.limitsVersion()}}, true)
	if !strings.Contains(b, "Nothing was saved") || fl.level(apiRepo).Level.Settings[levels.PlanLimit].IsSet() {
		t.Fatalf("looser than the floor: %d\n%s", code, b)
	}
	code, b = u.postLimits(url.Values{"limit": {"plan_limit"}, "percent": {"60"}, "v": {u.limitsVersion()}}, true)
	if code != http.StatusOK || !strings.Contains(b, "Saved: Plan limits 70% → 60%") {
		t.Fatalf("stricter: %d\n%s", code, b)
	}
}

func TestMoreLimitsFormRowsReadOnly(t *testing.T) {
	t.Parallel()
	u, _ := limitsLevelsSiteAs(t, "read")
	b := u.page()
	if !strings.Contains(b, "Biggest task") || strings.Contains(b, `name="amount"`) || strings.Contains(b, `name="leftover"`) {
		t.Fatalf("read-only page:\n%s", b)
	}
}

// Undo of a changed Plan limits puts the old value back: the saved line's
// Undo sends the old value, and a first save's Undo goes back to following
// the level above.
func TestMoreLimitsFormRowsUndo(t *testing.T) {
	t.Parallel()
	u, fl := limitsLevelsSite(t)
	code, b := u.postLimits(url.Values{"limit": {"plan_limit"}, "percent": {"80"}, "v": {u.limitsVersion()}}, true)
	if code != http.StatusOK || !strings.Contains(b, `name="unset" value="1"`) {
		t.Fatalf("first save has no Undo to the level above: %d\n%s", code, b)
	}
	code, b = u.postLimits(url.Values{"limit": {"plan_limit"}, "percent": {"70"}, "v": {u.limitsVersion()}}, true)
	if code != http.StatusOK || !strings.Contains(b, `name="limit_back"`) {
		t.Fatalf("second save: %d\n%s", code, b)
	}
	code, b = u.postLimits(url.Values{"limit": {"plan_limit"}, "limit_back": {`{"percent":80}`}, "v": {u.limitsVersion()}}, true)
	if got, _ := fl.level(apiRepo).Level.Settings[levels.PlanLimit].Value.(settings.PlanLimit); code != http.StatusOK || got.Percent != 80 {
		// 80 is looser than 70, so it asks first.
		if !strings.Contains(b, "Looser:") {
			t.Fatalf("undo: %d %+v\n%s", code, got, b)
		}
	}
}

// Each limit saves by itself (#1083): every stepper and small form posts on
// its own when its box is left, one save at a time, and there is no Save for
// the whole fold.
func TestMoreLimitsEachSavesByItself(t *testing.T) {
	t.Parallel()
	u, fl := limitsLevelsSite(t)
	b := u.page()
	fold := moreLimits(t, b)
	const auto = `hx-trigger="submit, change" hx-sync="closest [data-autosave]:drop"`
	steppers, forms := strings.Count(fold, `class="stepper"`), strings.Count(fold, `name="limit" value="`)
	if steppers != len(limitDefs) || forms != len(limitFormDefs) || strings.Count(fold, auto) != steppers+forms {
		t.Fatalf("%d steppers and %d small forms, %d save by themselves:\n%s", steppers, forms, strings.Count(fold, auto), fold)
	}
	if n := strings.Count(fold, `name="v" value="`+u.limitsVersion()+`"`); n < steppers+forms {
		t.Errorf("%d of %d forms send the version they were drawn with", n, steppers+forms)
	}
	for _, gone := range []string{"save-bar", "Discard", "Not saved yet", "save_all"} {
		if strings.Contains(fold, gone) {
			t.Errorf("the fold still has %q", gone)
		}
	}
	// − sends the box's own number too: the pressed one is saved, alone.
	code, b := u.postLimits(url.Values{"run_minutes": {"180"}, "run_minutes.step": {"170"}, "v": {u.limitsVersion()}}, true)
	if code != http.StatusOK || !strings.Contains(b, "Saved: Longest run 180 minutes → 170 minutes") || !strings.Contains(b, ">Undo</button>") {
		t.Fatalf("a press of −: %d\n%s", code, b)
	}
	set := fl.level(apiRepo).Level.Settings
	if set[levels.RunMinutes].Value != 170 || set[levels.ReviewRounds].IsSet() {
		t.Fatalf("stored run %v, rounds %v", set[levels.RunMinutes].Value, set[levels.ReviewRounds].Value)
	}
}

// A page from before each limit saved by itself sends the whole form: nothing
// of it is saved, not just its first number, and the page says so.
func TestMoreLimitsWholeFormFromAnOldPageSavesNothing(t *testing.T) {
	t.Parallel()
	u, fl := limitsLevelsSite(t)
	code, b := u.postLimits(url.Values{"save_all": {"1"}, "run_minutes": {"120"}, "review_rounds": {"2"}, "v": {u.limitsVersion()}}, true)
	if code != http.StatusOK || !strings.Contains(b, "Nothing was saved") {
		t.Fatalf("old page: %d\n%s", code, b)
	}
	if set := fl.level(apiRepo).Level.Settings; set[levels.RunMinutes].IsSet() || set[levels.ReviewRounds].IsSet() {
		t.Fatal("part of the old form was saved")
	}
}

// Most open tasks and Most agents waiting are rows of More limits kept at
// levels: they show with their defaults, save at the repository's level,
// refuse out-of-range numbers, ask "Looser:" when raised and honour locks
// and "only stricter" from above.
func TestMoreLimitsOpenTasksAndWaitingWorkers(t *testing.T) {
	t.Parallel()
	u, fl := limitsLevelsSite(t)
	b := u.page()
	for _, want := range []string{`name="max_open_tasks" value="1000"`, `name="max_waiting" value="100"`, "Most open tasks", "Most agents waiting"} {
		if !strings.Contains(b, want) {
			t.Fatalf("the fold doesn't have %q:\n%s", want, b)
		}
	}
	for _, c := range []struct {
		key     string
		set     levels.Setting
		lower   string
		looser  string
		bad     []string
		savedAs string
	}{
		{"max_open_tasks", levels.MaxOpenTasks, "500", "2000", []string{"0", "10001", "many"}, "Most open tasks 1,000 tasks → 500 tasks"},
		{"max_waiting", levels.MaxWaiting, "50", "200", []string{"0", "10001"}, "Most agents waiting 100 workers → 50 workers"},
	} {
		for _, bad := range c.bad {
			code, b := u.postLimits(url.Values{c.key: {bad}, "v": {u.limitsVersion()}}, true)
			if !strings.Contains(b, "Nothing was saved") || fl.level(apiRepo).Level.Settings[c.set].IsSet() {
				t.Fatalf("%s=%s: %d\n%s", c.key, bad, code, b)
			}
		}
		code, b := u.postLimits(url.Values{c.key: {c.lower}, "v": {u.limitsVersion()}}, true)
		if code != http.StatusOK || !strings.Contains(b, "Saved:") {
			t.Fatalf("lower %s: %d\n%s", c.key, code, b)
		}
		if got := fl.level(apiRepo).Level.Settings[c.set].Value; fmt.Sprint(got) != c.lower {
			t.Fatalf("stored %s %v, want %s", c.key, got, c.lower)
		}
		// Raising asks first and saves on the yes button.
		code, b = u.postLimits(url.Values{c.key: {c.looser}, "v": {u.limitsVersion()}}, true)
		if code != http.StatusOK || !strings.Contains(b, "Looser:") || !strings.Contains(b, `class="primary">`) || strings.Contains(b, "Use it") {
			t.Fatalf("raise %s: %d\n%s", c.key, code, b)
		}
		if got := fl.level(apiRepo).Level.Settings[c.set].Value; fmt.Sprint(got) != c.lower {
			t.Fatalf("%s saved before the yes button: %v", c.key, got)
		}
		key := fieldAfter(b, `name="confirm" value="`, `"`)
		code, b = u.postLimits(url.Values{c.key: {c.looser}, "confirm": {key}, "v": {u.limitsVersion()}}, true)
		if got := fl.level(apiRepo).Level.Settings[c.set].Value; code != http.StatusOK || fmt.Sprint(got) != c.looser {
			t.Fatalf("use it %s: %d %v\n%s", c.key, code, got, b)
		}
	}
}

func TestMoreLimitsOpenTasksAndWaitingWorkersLocks(t *testing.T) {
	t.Parallel()
	u, fl := limitsLevelsSite(t)
	fl.put(apiOrg, levels.MaxOpenTasks, levels.Entry{Value: 300, Lock: levels.Locked})
	fl.put(apiOrg, levels.MaxWaiting, levels.Entry{Value: 20, Lock: levels.Stricter})
	b := u.page()
	if strings.Contains(b, `name="max_open_tasks" value=`) || !strings.Contains(b, "Set by the workspace") {
		t.Fatalf("locked row has a control or no lock:\n%s", b)
	}
	code, b := u.postLimits(url.Values{"max_open_tasks": {"100"}, "v": {u.limitsVersion()}}, true)
	if !strings.Contains(b, "locked") || fl.level(apiRepo).Level.Settings[levels.MaxOpenTasks].IsSet() {
		t.Fatalf("locked post: %d\n%s", code, b)
	}
	// Only stricter: 50 is looser than the organization's 20.
	code, b = u.postLimits(url.Values{"max_waiting": {"50"}, "v": {u.limitsVersion()}}, true)
	if fl.level(apiRepo).Level.Settings[levels.MaxWaiting].IsSet() || !strings.Contains(b, "Nothing was saved") {
		t.Fatalf("looser than the floor: %d\n%s", code, b)
	}
	code, b = u.postLimits(url.Values{"max_waiting": {"10"}, "v": {u.limitsVersion()}}, true)
	if got := fl.level(apiRepo).Level.Settings[levels.MaxWaiting].Value; code != http.StatusOK || got != 10 {
		t.Fatalf("stricter: %d %v\n%s", code, got, b)
	}
}

// A value that can't be read shows as not known with no control: both rows,
// from a value that isn't a number and from one outside the range.
func TestMoreLimitsOpenTasksUnreadableFailsClosed(t *testing.T) {
	t.Parallel()
	for _, bad := range []any{"lots", 99999999} {
		f := limitFacts{repo: "acme/app", vals: map[string]int{}, forms: map[string]any{}}
		f.addLevelLimits(true, func(levels.Setting) (levels.Resolved, bool) {
			return levels.Resolved{Value: bad}, true
		})
		seen := 0
		for _, r := range f.rows {
			if r.Key != limitOpenTasks && r.Key != limitWaiting {
				continue
			}
			seen++
			if r.Text != limitUnknown || r.Edit {
				t.Errorf("%v: %s row = %q, edit %v; want not known and no control", bad, r.Key, r.Text, r.Edit)
			}
		}
		if seen != 2 {
			t.Fatalf("%v: %d of the two rows found", bad, seen)
		}
	}
}
