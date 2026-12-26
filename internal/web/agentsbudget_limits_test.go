package web

import (
	"context"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/settings"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// ---- More limits (#3601) ----

func (u usageSite) limitsVersion() string {
	u.t.Helper()
	_, form, _ := strings.Cut(u.page(), `action="/r/acme/app/agents/limits"`)
	return fieldAfter(form, `name="v" value="`, `"`)
}

func (u usageSite) postLimits(v url.Values, hx bool) (int, string) {
	u.t.Helper()
	req, _ := http.NewRequest(http.MethodPost, u.srv.URL+"/r/acme/app/agents/limits", strings.NewReader(v.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", u.srv.URL)
	if hx {
		req.Header.Set("HX-Request", "true")
	}
	resp, err := u.c.Do(req)
	if err != nil {
		u.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// The fold is closed, lists the limits with where each comes from and its
// default, and gives those kept at levels no control while levels are off
// (agentslimits_test.go has them on).
func TestMoreLimitsFoldListsTheLimits(t *testing.T) {
	t.Parallel()
	u := newUsageSite(t, "admin")
	b := u.page()
	for _, id := range []string{"pace", "time", "queue", "tokens"} {
		if !strings.Contains(b, `<details class="limit-group" id="limits-`+id+`"><summary>`) {
			t.Fatalf("the group %s is missing or open:\n%s", id, b)
		}
	}
	for _, want := range []string{"More limits", "Merges an hour", "Planner starts a day", "Improver starts a day", "How long a task is held",
		"Longest run", "Review rounds", "Merges an hour: 30 · Planner starts a day: 20 · Improver starts a day: 4", "Longest run: 180 minutes", "default 30 an hour", "default 20 a day", "default 4 a day",
		"default 180 minutes", "default 3 rounds", "Not available yet", plannerDailyHint()} {
		if !strings.Contains(b, want) {
			t.Errorf("the fold doesn't say %q", want)
		}
	}
	for _, key := range []string{"merges_per_hour", "planner_daily", "improver_daily", "claim_minutes"} {
		if !strings.Contains(b, `name="`+key+`" value=`) {
			t.Errorf("no stepper for %s", key)
		}
	}
	for _, key := range []string{"run_minutes", "review_rounds", "quiet_hours"} {
		if strings.Contains(b, `name="`+key+`"`) {
			t.Errorf("%s has a control before it can be saved", key)
		}
	}
	// The address names a row: the fold opens.
	_, b = getForms(t, u.c, u.srv.URL+"/r/acme/app/agents?limit=claim_minutes")
	if !strings.Contains(b, `id="limits-time" open>`) || strings.Count(b, `<details class="limit-group" id=`) != 4 || strings.Contains(b, `id="limits-pace" open`) {
		t.Errorf("a named row opens its group, and only that")
	}
}

// Lowering saves at once with Saved and Undo, in the same stored setting
// Rules reads; raising asks "Looser:" first and saves on Use it.
func TestMoreLimitsSaveLowerAndRaise(t *testing.T) {
	t.Parallel()
	u := newUsageSite(t, "admin")
	code, b := u.postLimits(url.Values{"planner_daily": {"3"}, "v": {u.limitsVersion()}}, true)
	if code != http.StatusOK || !strings.Contains(b, "Saved: Planner starts a day 20 a day → 3 a day") || !strings.Contains(b, ">Undo</button>") || strings.Contains(b, "<html") {
		t.Fatalf("lower: %d\n%s", code, b)
	}
	if got := u.app.Settings.For("acme/app").PlannerDaily; got != 3 {
		t.Fatalf("stored planner_daily %d, want 3", got)
	}
	// Rules shows the same number.
	_, rules := get(t, u.c, u.srv.URL+"/r/acme/app/rules?open=more")
	if !regexp.MustCompile(`name="planner_daily" value="3"`).MatchString(rules) {
		t.Errorf("Rules doesn't show the saved planner starts")
	}
	// A save on Rules' setting shows in the fold.
	st := u.app.Settings.For("acme/app")
	st.ImproverDaily = 2
	if err := u.app.Settings.Set(st); err != nil {
		t.Fatal(err)
	}
	if page := u.page(); !strings.Contains(page, ">Changed here</span>") || !strings.Contains(page, "default 4 a day") {
		t.Errorf("the fold doesn't show Rules' improver starts as changed here")
	}
	// Raising asks first and saves nothing.
	code, b = u.postLimits(url.Values{"planner_daily": {"10"}, "v": {u.limitsVersion()}}, true)
	if code != http.StatusOK || !strings.Contains(b, "Looser: up to 10 planner starts a day, instead of 3.") || !strings.Contains(b, "Keep 3 a day") {
		t.Fatalf("raise: %d\n%s", code, b)
	}
	if got := u.app.Settings.For("acme/app").PlannerDaily; got != 3 {
		t.Fatalf("saved before Use it: %d", got)
	}
	// A stale version saves nothing.
	if code, b = u.postLimits(url.Values{"planner_daily": {"10"}, "confirm": {"1"}, "v": {"0000"}}, false); code != http.StatusConflict || !strings.Contains(b, "Nothing was saved") {
		t.Fatalf("stale: %d", code)
	}
	if code, _ = u.postLimits(url.Values{"planner_daily": {"10"}, "confirm": {"1"}, "v": {u.limitsVersion()}}, false); code != http.StatusOK {
		t.Fatalf("Use it: %d", code)
	}
	if got := u.app.Settings.For("acme/app").PlannerDaily; got != 10 {
		t.Fatalf("Use it saved %d", got)
	}
	// Each of the other three saves its own setting.
	for key, check := range map[string]func(settings.Settings) int{
		"merges_per_hour": func(s settings.Settings) int { return s.Merge.MaxPerHour }, // a copy of the server's rules with the brake set
		"improver_daily":  func(s settings.Settings) int { return s.ImproverDaily },
		"claim_minutes":   func(s settings.Settings) int { return s.ClaimMinutes },
	} {
		if code, b = u.postLimits(url.Values{key: {"1"}, "v": {u.limitsVersion()}}, false); code != http.StatusOK && !strings.Contains(b, "Nothing") {
			t.Fatalf("%s: %d", key, code)
		}
		want := 1
		if key == "claim_minutes" {
			want = settings.MinClaimMinutes
			u.postLimits(url.Values{key: {strconv.Itoa(want)}, "v": {u.limitsVersion()}}, false)
		}
		if got := check(u.app.Settings.For("acme/app")); got != want {
			t.Errorf("%s stored %d, want %d", key, got, want)
		}
	}
}

// With levels, Merges an hour on a repository with no rules of its own is
// saved alone at its level: the organization's stricter rules stay in force
// (no copy of the server's looser ones), and a later change above reaches
// the repository (#4548).
func TestMoreLimitsMergesKeepRulesInherited(t *testing.T) {
	t.Parallel()
	u, fl := limitsLevelsSite(t)
	ctx := context.Background()
	people := func(n int) mergerule.Policy {
		return mergerule.Policy{Default: mergerule.Outcome{Kind: mergerule.People, People: n}}
	}
	fl.put(apiOrg, levels.Merge, levels.Entry{Value: people(1)})
	u.app.LevelsChanged()
	code, b := u.postLimits(url.Values{"merges_per_hour": {"5"}, "v": {u.limitsVersion()}}, true)
	if code != http.StatusOK || !strings.Contains(b, "Saved: Merges an hour 30 an hour → 5 an hour") || !strings.Contains(b, ">Undo</button>") {
		t.Fatalf("save: %d\n%s", code, b)
	}
	own := fl.level(apiRepo).Level.Settings
	if got := own[levels.MaxPerHour].Value; got != 5 {
		t.Fatalf("stored merges an hour %v, want 5", got)
	}
	for set, e := range own {
		if set != levels.MaxPerHour && e.IsSet() {
			t.Errorf("the save also set %s here: %v", set, e.Value)
		}
	}
	if st := u.app.Settings.For("acme/app"); st.Merge != nil {
		t.Errorf("the saved row got merge rules of its own: %+v", *st.Merge)
	}
	cfg, err := u.app.repoConfigSaved(ctx, "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Merge.Default != people(1).Default || cfg.Merge.MergesPerHour() != 5 {
		t.Fatalf("in force: %+v, %d an hour; want the organization's rules at 5 an hour", cfg.Merge.Default, cfg.Merge.MergesPerHour())
	}
	// A later change above reaches the repository.
	fl.put(apiOrg, levels.Merge, levels.Entry{Value: people(2)})
	u.app.LevelsChanged()
	if cfg, err = u.app.repoConfigSaved(ctx, "acme/app"); err != nil || cfg.Merge.Default != people(2).Default || cfg.Merge.MergesPerHour() != 5 {
		t.Fatalf("after a change above: %+v, %d an hour, %v", cfg.Merge.Default, cfg.Merge.MergesPerHour(), err)
	}
	// Raising asks "Looser:" in the limit's own words, and saves on Use it.
	code, b = u.postLimits(url.Values{"merges_per_hour": {"8"}, "v": {u.limitsVersion()}}, true)
	if code != http.StatusOK || !strings.Contains(b, "Looser: up to 8 merges an hour, instead of 5.") {
		t.Fatalf("raise: %d\n%s", code, b)
	}
	if got := fl.level(apiRepo).Level.Settings[levels.MaxPerHour].Value; got != 5 {
		t.Fatalf("saved before Use it: %v", got)
	}
	key := fieldAfter(b, `name="confirm" value="`, `"`)
	if code, b = u.postLimits(url.Values{"merges_per_hour": {"8"}, "confirm": {key}, "v": {u.limitsVersion()}}, true); code != http.StatusOK || fl.level(apiRepo).Level.Settings[levels.MaxPerHour].Value != 8 {
		t.Fatalf("use it: %d\n%s", code, b)
	}
	if e := fl.level(apiRepo).Level.Settings[levels.Merge]; e.IsSet() {
		t.Errorf("merge rules set here after raising: %v", e.Value)
	}
}

// A brake an organization makes only stricter can't be raised past it, and
// nothing is saved (#4548).
func TestMoreLimitsMergesOnlyStricterAbove(t *testing.T) {
	t.Parallel()
	u, fl := limitsLevelsSite(t)
	fl.put(apiOrg, levels.MaxPerHour, levels.Entry{Value: 4, Lock: levels.Stricter})
	u.app.LevelsChanged()
	code, b := u.postLimits(url.Values{"merges_per_hour": {"9"}, "confirm": {"1"}, "v": {u.limitsVersion()}}, true)
	if code == http.StatusOK && !strings.Contains(b, "Nothing was saved") {
		t.Fatalf("raised past the organization's: %d\n%s", code, b)
	}
	if len(fl.level(apiRepo).Level.Settings) != 0 {
		t.Fatalf("saved at the repository: %v", fl.level(apiRepo).Level.Settings)
	}
}

// Without levels the saved settings can't hold the brake alone: the server's
// rules are copied with it, and the Saved line says so (#4548). A repository
// with rules of its own keeps them, with the brake changed.
func TestMoreLimitsMergesWithoutLevelsSaysCopied(t *testing.T) {
	t.Parallel()
	u := newUsageSite(t, "admin")
	code, b := u.postLimits(url.Values{"merges_per_hour": {"5"}, "v": {u.limitsVersion()}}, true)
	if code != http.StatusOK || !strings.Contains(b, "The server&#39;s merge rules were copied to this repository") {
		t.Fatalf("save: %d\n%s", code, b)
	}
	st := u.app.Settings.For("acme/app")
	if st.Merge == nil || st.Merge.MaxPerHour != 5 || st.Merge.Default != u.app.Settings.Base.Merge.Default {
		t.Fatalf("saved rules: %+v", st.Merge)
	}
	code, b = u.postLimits(url.Values{"merges_per_hour": {"4"}, "v": {u.limitsVersion()}}, true)
	if code != http.StatusOK || strings.Contains(b, "were copied") || u.app.Settings.For("acme/app").Merge.MaxPerHour != 4 {
		t.Fatalf("own rules: %d\n%s", code, b)
	}
}

// Numbers outside the range, words and a post from a non-admin save nothing
// and say what to do.
func TestMoreLimitsRefusals(t *testing.T) {
	t.Parallel()
	u := newUsageSite(t, "admin")
	v := u.limitsVersion()
	for _, bad := range []url.Values{{"merges_per_hour": {"0"}}, {"planner_daily": {"9999"}}, {"claim_minutes": {"1"}}, {"improver_daily": {"many"}}, {}} {
		bad.Set("v", v)
		if code, b := u.postLimits(bad, false); code != http.StatusUnprocessableEntity || !strings.Contains(b, "Nothing was saved") {
			t.Errorf("%v: %d", bad, code)
		}
	}
	if got := u.app.Settings.For("acme/app").PlannerDaily; got != 0 {
		t.Errorf("a refused change saved %d", got)
	}
	w := newUsageSite(t, "write")
	if code, _ := w.postLimits(url.Values{"planner_daily": {"2"}, "v": {"x"}}, false); code != http.StatusForbidden {
		t.Errorf("write access: %d", code)
	}
	if b := w.page(); strings.Contains(b, `aria-label="One less: Planner starts a day"`) || !strings.Contains(b, "20 a day") {
		t.Errorf("a non-admin sees a stepper")
	}
}

// A limit locked above shows the lock and no control, and a post for it is
// refused.
func TestMoreLimitsLockedAbove(t *testing.T) {
	t.Parallel()
	u := newUsageSite(t, "admin")
	fl := heldLevels(u.app)
	u.app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return fl })
	fl.setWorkspace(levels.ClaimMinutes, levels.Entry{Value: 45, Lock: levels.Locked})
	u.app.LevelsChanged()
	b := u.page()
	if !strings.Contains(b, "45 minutes without news") || !strings.Contains(b, "Set by the workspace") || !strings.Contains(b, "How much") {
		t.Fatalf("lock not shown:\n%s", b)
	}
	if strings.Contains(b, `aria-label="One less: How long a task is held"`) {
		t.Errorf("a locked limit has a stepper")
	}
	code, body := u.postLimits(url.Values{"claim_minutes": {"30"}, "v": {u.limitsVersion()}}, false)
	if code != http.StatusConflict || !strings.Contains(body, "locked") {
		t.Fatalf("locked post: %d\n%s", code, body)
	}
	// unset=1 only takes back a value kept at a level: for a row without
	// one it is an ordinary save, checked against the lock.
	code, body = u.postLimits(url.Values{"claim_minutes": {"30"}, unsetField: {"1"}, "v": {u.limitsVersion()}}, false)
	if code != http.StatusConflict || !strings.Contains(body, "locked") {
		t.Fatalf("locked post with unset=1: %d\n%s", code, body)
	}
	// A level's value for the read-only rows shows with where it comes from.
	fl.setWorkspace(levels.ReviewRounds, levels.Entry{Value: 2})
	u.app.LevelsChanged()
	if b := u.page(); strings.Contains(b, `id="team-differs"`) || !strings.Contains(b, `name="review_rounds" value="2"`) {
		t.Errorf("review rounds the workspace set not shown")
	}
}

// Each run's sentence names Most tasks per run when it is set (#3603).
func TestRunLimitsTextTasks(t *testing.T) {
	t.Parallel()
	l := levels.Limits{RunMinutes: 180, RunReviews: 5}
	if got := runLimitsText(l); strings.Contains(got, "tasks") {
		t.Errorf("no task limit set, got %q", got)
	}
	l.RunTasks = 3
	if got := runLimitsText(l); !strings.HasSuffix(got, "5 reviews, 3 tasks for builders.") {
		t.Errorf("got %q, want it to end with the task limit", got)
	}
}
