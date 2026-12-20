package web

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
)

// limitsLevelsSite is the usage site with settings at levels on (a fake
// store), so Longest run, Review rounds and Quiet hours can be saved.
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
	// Longer asks "Looser:" first and saves on Use it.
	code, b = u.postLimits(url.Values{"run_minutes": {"300"}, "v": {u.limitsVersion()}}, true)
	if code != http.StatusOK || !strings.Contains(b, "Looser:") || !strings.Contains(b, ">Use it</button>") {
		t.Fatalf("longer run: %d\n%s", code, b)
	}
	if got := fl.level(apiRepo).Level.Settings[levels.RunMinutes].Value; got != 120 {
		t.Fatalf("saved before Use it: %v", got)
	}
	// Use it sends back the key it was shown.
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

// Quiet hours are picked, saved as hours per day, and more hours save at
// once while fewer ask first; Remove and Undo put them back.
func TestMoreLimitsQuietHoursPicked(t *testing.T) {
	t.Parallel()
	u, fl := limitsLevelsSite(t)
	pick := url.Values{"quiet_hours": {"set"}, "quiet_start": {"22"}, "quiet_end": {"6"}, "quiet_days": {"fri"}, "v": {u.limitsVersion()}}
	code, b := u.postLimits(pick, true)
	if code != http.StatusOK || !strings.Contains(b, "Saved: Quiet hours none → 8 hours a week (UTC)") {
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
	if !strings.Contains(b, "Locked by organization") {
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
	if !strings.Contains(b, "can't read") || fl.level(apiRepo).Level.Settings[levels.RunMinutes].IsSet() {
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

func TestQuietFromWrapsIntoNextDay(t *testing.T) {
	t.Parallel()
	q, problem := quietFrom(22, 2, []string{"sun"}, time.UTC, time.Time{})
	if problem != "" || len(q["sun"]) != 2 || len(q["mon"]) != 2 {
		t.Fatalf("Sun 22 to Mon 2: %v %q", q, problem)
	}
	if q, _ := quietFrom(5, 5, []string{"wed"}, time.UTC, time.Time{}); len(q["wed"]) != 24 {
		t.Fatalf("the same hour twice is the whole day: %v", q)
	}
	if _, problem := quietFrom(24, 2, []string{"wed"}, time.UTC, time.Time{}); problem == "" {
		t.Fatal("hour 24 accepted")
	}
}

// Quiet hours picked on a local clock are saved as UTC hours that cover the
// same real time; a half-hour offset covers both UTC hours it touches.
func TestQuietFromLocalZones(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, time.January, 15, 12, 0, 0, 0, time.UTC)
	zone := func(name string) *time.Location {
		loc, problem := quietZone(name)
		if problem != "" {
			t.Fatalf("zone %s: %s", name, problem)
		}
		return loc
	}
	// Paris in winter is UTC+1: Fri 22:00 to Sat 06:00 local is Fri 21 to Sat 5 UTC.
	q, problem := quietFrom(22, 6, []string{"fri"}, zone("Europe/Paris"), at)
	if problem != "" || !slices.Equal(q["fri"], []int{21, 22, 23}) || !slices.Equal(q["sat"], []int{0, 1, 2, 3, 4}) {
		t.Fatalf("Paris: %v %q", q, problem)
	}
	// Kolkata is UTC+5:30: Mon 09:00 to 10:00 local is 03:30 to 04:30 UTC, so hours 3 and 4.
	q, problem = quietFrom(9, 10, []string{"mon"}, zone("Asia/Kolkata"), at)
	if problem != "" || !slices.Equal(q["mon"], []int{3, 4}) || len(q) != 1 {
		t.Fatalf("Kolkata: %v %q", q, problem)
	}
	// New York is UTC-5: Mon 22:00 to Tue 01:00 local is Tue 3 to 6 UTC; Sun 20:00 local is Mon 1 UTC.
	q, _ = quietFrom(22, 1, []string{"sun"}, zone("America/New_York"), at)
	if !slices.Equal(q["mon"], []int{3, 4, 5}) || len(q) != 1 {
		t.Fatalf("New York, Sunday night: %v", q)
	}
	// Sunday evening local that is Monday UTC wraps the week the other way.
	q, _ = quietFrom(20, 21, []string{"sun"}, zone("America/New_York"), at)
	if !slices.Equal(q["mon"], []int{1}) {
		t.Fatalf("New York, Sunday 20:00: %v", q)
	}
	// Auckland is UTC+13 in January: Mon 00:00 to 01:00 local is Sun 11 UTC.
	q, _ = quietFrom(0, 1, []string{"mon"}, zone("Pacific/Auckland"), at)
	if !slices.Equal(q["sun"], []int{11}) {
		t.Fatalf("Auckland: %v", q)
	}
	if _, problem := quietZone("Not/AZone"); problem == "" {
		t.Fatal("an unknown zone was accepted")
	}
}

// The form sends the browser's zone; the hours are saved as UTC; no day is
// ticked until hours are set.
func TestMoreLimitsQuietHoursLocalZone(t *testing.T) {
	t.Parallel()
	u, fl := limitsLevelsSite(t)
	b := u.page()
	if !strings.Contains(b, `name="quiet_zone"`) || !strings.Contains(b, "data-zone-text") {
		t.Fatalf("the form doesn't send the zone:\n%s", b)
	}
	if strings.Contains(b, `name="quiet_days" value="mon" checked`) || strings.Contains(b, `value="fri" checked`) {
		t.Fatalf("a day is ticked while quiet hours are none")
	}
	pick := url.Values{"quiet_hours": {"set"}, "quiet_zone": {"Asia/Kolkata"}, "quiet_start": {"9"}, "quiet_end": {"10"}, "quiet_days": {"mon"}, "v": {u.limitsVersion()}}
	if code, b := u.postLimits(pick, true); code != http.StatusOK {
		t.Fatalf("pick: %d\n%s", code, b)
	}
	q, _ := fl.level(apiRepo).Level.Settings[levels.QuietHours].Value.(settings.QuietHours)
	if !slices.Equal(q["mon"], []int{3, 4}) {
		t.Fatalf("stored %v, want Mon 3 and 4 UTC", q)
	}
	// With hours set here, the days that have hours are ticked.
	b = u.page()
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
	for _, want := range []string{"Use the organization acme value", ">Set here</span>", ">From server</span>"} {
		if !strings.Contains(b, want) {
			t.Fatalf("the fold lacks %q\n%s", want, b)
		}
	}
	if code, b := u.postLimits(url.Values{"run_minutes": {"90"}, unsetField: {"1"}, "v": {u.limitsVersion()}}, true); code != http.StatusOK || fl.level(apiRepo).Level.Settings[levels.RunMinutes].IsSet() {
		t.Fatalf("use the organization value: %d\n%s", code, b)
	}
	if b := u.page(); !strings.Contains(b, "From organization acme") || strings.Contains(b, "Use the organization acme value") {
		t.Errorf("after:\n%s", b)
	}
	ro, rfl := limitsLevelsSiteAs(t, "write")
	rfl.put(apiOrg, levels.RunMinutes, levels.Entry{Value: 60})
	rfl.put(apiRepo, levels.RunMinutes, levels.Entry{Value: 90})
	if b := ro.page(); !strings.Contains(b, ">Set here</span>") || strings.Contains(b, "Use the organization acme value") {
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
	for _, want := range []string{`href="/w/acme/team"`, "Locked by organization acme", "An admin of acme can unlock it.",
		"This repository&#39;s own value (30 minutes) is kept but doesn&#39;t apply while organization acme locks this. It applies again if they unlock.",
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
	// A higher percent is looser: asked first, saved on Use it.
	form := url.Values{"limit": {"plan_limit"}, "percent": {"90"}}
	code, b = set(form)
	if code != http.StatusOK || !strings.Contains(b, "Looser: agents keep starting until a plan is 90% used, instead of 80%.") {
		t.Fatalf("looser plan: %d\n%s", code, b)
	}
	if got, _ := fl.level(apiRepo).Level.Settings[levels.PlanLimit].Value.(settings.PlanLimit); got.Percent != 80 {
		t.Fatalf("saved before Use it: %+v", got)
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
		t.Fatalf("still set after Use it")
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
	if strings.Contains(b, `name="percent"`) || !strings.Contains(b, "Locked by organization") {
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
	if !strings.Contains(b, "can't read") || fl.level(apiRepo).Level.Settings[levels.PlanLimit].IsSet() {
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

// One Save for the whole of More limits (#5783): every control, the steppers
// included, sits in one form with one Save and one Discard, and nothing
// saves until Save is pressed.
func TestMoreLimitsOneSaveForTheWholeForm(t *testing.T) {
	t.Parallel()
	u, fl := limitsLevelsSite(t)
	b := u.page()
	for _, want := range []string{`id="limits-form"`, `id="limits-save-bar"`, `name="run_minutes" value="180"`, `form="limits-form"`, `name="has" value="biggest_task"`, `>Discard</a>`} {
		if !strings.Contains(b, want) {
			t.Fatalf("the fold lacks %q:\n%s", want, b)
		}
	}
	for _, gone := range []string{"Set quiet hours", `aria-label="One less: Longest run"`} {
		// The − and + still show, as buttons that only change the box.
		if strings.Contains(b, gone) && gone == "Set quiet hours" {
			t.Errorf("a control still saves on its own: %q", gone)
		}
	}
	if strings.Contains(b, `name="run_minutes" value="170"`) {
		t.Errorf("a stepper still saves at once")
	}
	// Two controls changed, one Save.
	code, b := u.postLimits(url.Values{"save_all": {"1"}, "run_minutes": {"120"}, "review_rounds": {"2"}, "v": {u.limitsVersion()}}, true)
	if code != http.StatusOK || !strings.Contains(b, "Saved: Longest run 180 minutes → 120 minutes; Review rounds 3 rounds → 2 rounds") {
		t.Fatalf("one save: %d\n%s", code, b)
	}
	if fl.level(apiRepo).Level.Settings[levels.RunMinutes].Value != 120 || fl.level(apiRepo).Level.Settings[levels.ReviewRounds].Value != 2 {
		t.Fatalf("stored %v and %v, want 120 and 2", fl.level(apiRepo).Level.Settings[levels.RunMinutes].Value, fl.level(apiRepo).Level.Settings[levels.ReviewRounds].Value)
	}
	// A number, a small form and the quiet hours together.
	form := url.Values{"save_all": {"1"}, "run_minutes": {"100"}, "review_rounds": {"2"}, "has": {"biggest_task", "use_leftover", "plan_limit"},
		"amount": {"900k"}, "hold": {"1"}, "percent": {"95"}, "quiet_start": {"22"}, "quiet_end": {"6"}, "quiet_days": {"fri"}, "quiet_zone": {"UTC"}, "v": {u.limitsVersion()}}
	code, b = u.postLimits(form, true)
	if code != http.StatusOK || !strings.Contains(b, "Longest run 120 minutes → 100 minutes") || !strings.Contains(b, "Biggest task none → 900k tokens, big tasks held") || !strings.Contains(b, "Quiet hours none") {
		t.Fatalf("three kinds: %d\n%s", code, b)
	}
	// Boxes left as they are (the plan limit at its default, the leftover
	// box off) are not changes: nothing is set for them here.
	if fl.level(apiRepo).Level.Settings[levels.PlanLimit].IsSet() || fl.level(apiRepo).Level.Settings[levels.UseLeftover].IsSet() || fl.level(apiRepo).Level.Settings[levels.ReviewRounds].Value != 2 {
		t.Fatalf("an unchanged box was saved")
	}
	if q, _ := fl.level(apiRepo).Level.Settings[levels.QuietHours].Value.(settings.QuietHours); len(q["fri"]) != 2 {
		t.Fatalf("quiet hours %v", q)
	}
	// Save with nothing changed says so, and does not touch the quiet
	// hours the picker doesn't show in full.
	form.Set("v", u.limitsVersion())
	form.Set("quiet_start", "22")
	form.Del("amount")
	form.Set("amount", "900k")
	form.Set("run_minutes", "100")
	before := fl.level(apiRepo).Level.Settings[levels.QuietHours].Value
	code, b = u.postLimits(url.Values{"save_all": {"1"}, "run_minutes": {"100"}, "quiet_start": {"22"}, "quiet_end": {"6"}, "quiet_days": {"fri"}, "v": {u.limitsVersion()}}, true)
	if code != http.StatusOK || !strings.Contains(b, "Nothing changed") || !sameJSON(before, fl.level(apiRepo).Level.Settings[levels.QuietHours].Value) {
		t.Fatalf("nothing changed: %d\n%s", code, b)
	}
}

// "Looser:" is asked once for the whole form, and nothing is saved, not
// even the stricter change, until Use it.
func TestMoreLimitsOneSaveAsksLooserOnce(t *testing.T) {
	t.Parallel()
	u, fl := limitsLevelsSite(t)
	form := url.Values{"save_all": {"1"}, "run_minutes": {"300"}, "review_rounds": {"5"}, "has": {"use_leftover"}, "leftover": {"1"}, "v": {u.limitsVersion()}}
	code, b := u.postLimits(form, true)
	if code != http.StatusOK || strings.Count(b, `class="ui-looser"`) != 1 || !strings.Contains(b, "a run may take up to 300 minutes") || !strings.Contains(b, "review round") || !strings.Contains(b, "agents use what&#39;s left") {
		t.Fatalf("question: %d\n%s", code, b)
	}
	if fl.level(apiRepo).Level.Settings[levels.RunMinutes].IsSet() || fl.level(apiRepo).Level.Settings[levels.UseLeftover].IsSet() {
		t.Fatalf("saved before Use it")
	}
	if !strings.Contains(b, `name="save_all" value="1"`) || !strings.Contains(b, `name="run_minutes" value="300"`) {
		t.Fatalf("Use it doesn't send the whole form back:\n%s", b)
	}
	form.Set("confirm", fieldAfter(b, `name="confirm" value="`, `"`))
	form.Set("v", u.limitsVersion())
	code, b = u.postLimits(form, true)
	if code != http.StatusOK || !strings.Contains(b, "Saved: ") || fl.level(apiRepo).Level.Settings[levels.RunMinutes].Value != 300 || fl.level(apiRepo).Level.Settings[levels.ReviewRounds].Value != 5 {
		t.Fatalf("use it: %d\n%s", code, b)
	}
	if on, _ := fl.level(apiRepo).Level.Settings[levels.UseLeftover].Value.(bool); !on {
		t.Fatalf("use_leftover not on")
	}
}

// A refused or stale Save saves none of the changes and says what to do.
func TestMoreLimitsOneSaveRefusedSavesNothing(t *testing.T) {
	t.Parallel()
	u, fl := limitsLevelsSite(t)
	saved := func() bool {
		return fl.level(apiRepo).Level.Settings[levels.RunMinutes].IsSet() || fl.level(apiRepo).Level.Settings[levels.ReviewRounds].IsSet()
	}
	// One number out of range.
	code, b := u.postLimits(url.Values{"save_all": {"1"}, "run_minutes": {"120"}, "review_rounds": {"99"}, "v": {u.limitsVersion()}}, true)
	if !strings.Contains(b, "Nothing was saved") || !strings.Contains(b, "Type one in that range") || saved() {
		t.Fatalf("out of range: %d saved=%v\n%s", code, saved(), b)
	}
	// A small form with a bad box.
	code, b = u.postLimits(url.Values{"save_all": {"1"}, "run_minutes": {"120"}, "has": {"biggest_task"}, "amount": {"lots"}, "v": {u.limitsVersion()}}, true)
	if !strings.Contains(b, "Nothing was saved: type the biggest task") || saved() {
		t.Fatalf("bad box: %d\n%s", code, b)
	}
	// The form was open while something else changed.
	v := u.limitsVersion()
	if c, _ := u.postLimits(url.Values{"review_rounds": {"2"}, "v": {v}}, true); c != http.StatusOK {
		t.Fatalf("other change: %d", c)
	}
	code, b = u.postLimits(url.Values{"save_all": {"1"}, "run_minutes": {"120"}, "v": {v}}, true)
	if !strings.Contains(b, "Nothing was saved: a limit changed while you were looking") || fl.level(apiRepo).Level.Settings[levels.RunMinutes].IsSet() {
		t.Fatalf("stale: %d\n%s", code, b)
	}
	// A limit locked above is refused with who can unlock it, and the other
	// change in the same Save isn't made.
	fl.put(apiOrg, levels.RunMinutes, levels.Entry{Value: 60, Lock: levels.Locked})
	code, b = u.postLimits(url.Values{"save_all": {"1"}, "run_minutes": {"50"}, "review_rounds": {"1"}, "v": {u.limitsVersion()}}, true)
	if !strings.Contains(b, "is locked by organization acme") || fl.level(apiRepo).Level.Settings[levels.ReviewRounds].Value != 2 {
		t.Fatalf("locked: %d %s", code, b[max(0, strings.Index(b, "ui-notice")-50):][:min(600, len(b))])
	}
}

// Discard drops what was typed: it is a link back to the saved page, so
// nothing is posted.
func TestMoreLimitsDiscardPostsNothing(t *testing.T) {
	t.Parallel()
	u, fl := limitsLevelsSite(t)
	b := u.page()
	i := strings.Index(b, `id="limits-save-bar"`)
	if i < 0 || !strings.Contains(b[i:], `href="/r/acme/app/agents#more-limits"`) {
		t.Fatalf("no Discard link in the bar:\n%s", b)
	}
	if fl.level(apiRepo).Level.Settings[levels.RunMinutes].IsSet() {
		t.Fatalf("something is set without a Save")
	}
}

// Most open tasks and Most waiting workers are rows of More limits kept at
// levels: they show with their defaults, save at the repository's level,
// refuse out-of-range numbers, ask "Looser:" when raised and honour locks
// and "only stricter" from above.
func TestMoreLimitsOpenTasksAndWaitingWorkers(t *testing.T) {
	t.Parallel()
	u, fl := limitsLevelsSite(t)
	b := u.page()
	for _, want := range []string{`name="max_open_tasks" value="1000"`, `name="max_waiting" value="100"`, "Most open tasks", "Most waiting workers"} {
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
		{"max_waiting", levels.MaxWaiting, "50", "200", []string{"0", "10001"}, "Most waiting workers 100 workers → 50 workers"},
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
		// Raising asks first and saves on Use it.
		code, b = u.postLimits(url.Values{c.key: {c.looser}, "v": {u.limitsVersion()}}, true)
		if code != http.StatusOK || !strings.Contains(b, "Looser:") || !strings.Contains(b, ">Use it</button>") {
			t.Fatalf("raise %s: %d\n%s", c.key, code, b)
		}
		if got := fl.level(apiRepo).Level.Settings[c.set].Value; fmt.Sprint(got) != c.lower {
			t.Fatalf("%s saved before Use it: %v", c.key, got)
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
	if strings.Contains(b, `name="max_open_tasks" value=`) || !strings.Contains(b, "Locked by organization") {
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
			if r.Text != "not known just now" || r.Edit {
				t.Errorf("%v: %s row = %q, edit %v; want not known and no control", bad, r.Key, r.Text, r.Edit)
			}
		}
		if seen != 2 {
			t.Fatalf("%v: %d of the two rows found", bad, seen)
		}
	}
}
