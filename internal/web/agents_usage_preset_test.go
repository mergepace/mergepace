package web

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/settings"
)

// "How much agents may do": sizes set only their three settings, a
// looser one asks first ("Looser:"), a stricter one saves at once, and
// only admins (asked fresh) change it.
func TestUsagePresets(t *testing.T) {
	t.Parallel()

	srv, app, h, c := signedInMergeSite(t)
	set := func(perm string) {
		h.mu.Lock()
		h.octo = perm
		h.mu.Unlock()
		app.permMu.Lock()
		app.perms = nil
		app.permMu.Unlock()
	}
	version := func(page string) string {
		m := regexp.MustCompile(`name="v" value="([0-9a-f]+)"`).FindStringSubmatch(page)
		if m == nil {
			t.Fatalf("no version on the page:\n%s", page)
		}
		return m[1]
	}
	post := func(path string, v url.Values) (int, string, string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/r/acme/app/agents/usage", strings.NewReader(v.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", srv.URL)
		c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, resp.Header.Get("Location"), string(b)
	}
	cfg := func() (int, int, int) {
		st := app.Settings.For("acme/app")
		in := st.Apply(app.Settings.Base)
		return in.Pace.MaxAgents, in.Pace.DailyStarts, st.Reviewers()
	}
	current := func(page string) string {
		if page == "agents" {
			_, b := getForms(t, c, srv.URL+"/r/acme/app/agents")
			return b
		}
		_, b := get(t, c, srv.URL+"/r/acme/app/"+page)
		return b
	}
	form := func(preset, page string, confirm bool) url.Values {
		v := url.Values{"preset": {preset}, "v": {version(current("agents"))}, "back": {page}}
		if confirm {
			v.Set("confirm", "1")
		}
		return v
	}

	// Today's defaults are Normal.
	if b := current("agents"); !strings.Contains(b, "How many agents at once?") || !strings.Contains(b, `id="how-much"`) || !strings.Contains(b, `id="usage"`) ||
		!strings.Contains(b, `value="medium" checked`) || !strings.Contains(b, "8 at once · 2 reviewers · 24 agent starts a day") || strings.Contains(b, "tasks a day") || strings.Contains(b, "Your own numbers, not one of") {
		t.Fatalf("agents page:\n%s", b)
	}
	// Setup only links to it: the choice lives on Agents.
	if _, b := get(t, c, srv.URL+"/settings?repo=acme/app&open=setup"); strings.Contains(b, "How much agents may do") || !strings.Contains(b, `href="/r/acme/app/agents?open=atonce"`) {
		t.Fatalf("setup page:\n%s", b)
	}

	// Read-only people see it, and cannot change it.
	set("write")
	if code, _, _ := post("", form("small", "agents", false)); code != http.StatusForbidden {
		t.Fatalf("write access: %d", code)
	}
	if a, d, r := cfg(); a != 8 || d != 24 || r != 2 {
		t.Fatalf("changed without admin access: %d %d %d", a, d, r)
	}
	if b := current("agents"); !strings.Contains(b, "Only the repository's admins can change this.") {
		t.Errorf("no note for people who can't change it")
	}

	set("admin")
	// A stricter preset saves at once, and changes only its three settings.
	before := app.Settings.For("acme/app")
	code, loc, _ := post("", form("small", "agents", false))
	if code != http.StatusSeeOther || !strings.HasPrefix(loc, "/r/acme/app/agents?c=most%3A8%3A2&c=reviewers%3A2%3A1&c=starts%3A24%3A10&u=") || !strings.HasSuffix(loc, "&usage=saved#how-much") {
		t.Fatalf("small: %d %q", code, loc)
	}
	if a, d, r := cfg(); a != 2 || d != 10 || r != 1 {
		t.Fatalf("small is %d %d %d", a, d, r)
	}
	after := app.Settings.For("acme/app")
	if after.Label != before.Label || after.ClaimMinutes != before.ClaimMinutes || after.TargetMergeHours != before.TargetMergeHours {
		t.Errorf("changed more than its settings: %+v", after)
	}
	if b := current("agents"); !strings.Contains(b, `value="small" checked`) || !strings.Contains(b, "2 at once · 1 reviewer · 10 agent starts a day") {
		t.Errorf("small not shown:\n%s", b)
	}
	// Choosing it again changes nothing.
	if code, _, _ := post("", form("small", "agents", false)); code != http.StatusSeeOther {
		t.Errorf("again: %d", code)
	}

	// A looser one lists what gets looser first and saves nothing.
	code, _, body := post("", form("large", "agents", false))
	if code != http.StatusOK || !strings.Contains(body, "Looser: up to 200 agent starts a day, instead of 10.") ||
		!strings.Contains(body, "Looser: up to 20 agents at once, instead of 2.") || !strings.Contains(body, "Looser: up to 3 reviewers at once, instead of 1.") ||
		!strings.Contains(body, ">Save the changes</button>") {
		t.Fatalf("looser: %d\n%s", code, body)
	}
	if a, d, r := cfg(); a != 2 || d != 10 || r != 1 {
		t.Fatalf("saved before confirming: %d %d %d", a, d, r)
	}
	// A stale version saves nothing.
	stale := form("large", "agents", true)
	stale.Set("v", "0000")
	if code, _, body := post("", stale); code != http.StatusConflict || !strings.Contains(body, "Nothing was saved") {
		t.Fatalf("stale: %d", code)
	}
	if code, _, _ := post("", form("large", "agents", true)); code != http.StatusSeeOther {
		t.Fatalf("confirmed: %d", code)
	}
	if a, d, r := cfg(); a != 20 || d != 200 || r != 3 {
		t.Fatalf("large is %d %d %d", a, d, r)
	}
	// Custom values show as Custom, and no preset is chosen.
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.DailyStarts = 33 }); err != nil {
		t.Fatal(err)
	}
	if b := current("agents"); !strings.Contains(b, `value="custom" checked disabled`) || strings.Contains(b, `value="small" checked`) || strings.Contains(b, `value="medium" checked`) || strings.Contains(b, `value="large" checked`) {
		t.Errorf("custom:\n%s", b)
	}
	// Not a preset: nothing saved.
	if code, _, _ := post("", url.Values{"preset": {"custom"}, "back": {"agents"}}); code != http.StatusUnprocessableEntity {
		t.Errorf("custom posted: %d", code)
	}
}

// The usage preset saves agents at the same time at the repository's level
// (#210); once the switch is on, there only: the saved row's copy stays as
// it was at the copy, and the page shows the level's.
func TestUsagePresetSavesTheLevel(t *testing.T) {
	t.Parallel()

	srv, app, h, c := signedInMergeSite(t)
	h.mu.Lock()
	h.octo = "admin"
	h.mu.Unlock()
	fl := heldLevels(app)
	app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return fl })
	_, page := getForms(t, c, srv.URL+"/r/acme/app/agents")
	m := regexp.MustCompile(`name="v" value="([0-9a-f]+)"`).FindStringSubmatch(page)
	if m == nil {
		t.Fatalf("no version on the page:\n%s", page)
	}
	v := url.Values{"preset": {"small"}, "v": {m[1]}, "back": {"agents"}}
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/r/acme/app/agents/usage", strings.NewReader(v.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", srv.URL)
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("small: %d", resp.StatusCode)
	}
	small, _ := settings.UsageByKey(settings.UsageSmall)
	var want settings.Settings
	small.Choose(&want)
	if got, _ := heldWritten(fl)[levels.Agents].(levels.AgentRange); got.Most != want.MaxAgents {
		t.Fatalf("agents at the level: %+v, want at most %d", got, want.MaxAgents)
	}
	if st := app.Settings.For("acme/app"); st.MaxAgents == want.MaxAgents {
		t.Errorf("the saved row's agents changed to %d: it keeps its copy as it was", st.MaxAgents)
	}
	if _, b := getForms(t, c, srv.URL+"/r/acme/app/agents"); !strings.Contains(b, `value="small" checked`) {
		t.Errorf("the page doesn't show Low from the level")
	}
}

// The usage choice (and the limit banners' "raise" choice, which read the
// same numbers) shows the agents at the same time in force through the
// levels, not the server's: a project sets 2, the repository sets none.
// While the levels can't be read, nothing is offered (#2849).
func TestUsageNowReadsTheLevelsAbove(t *testing.T) {
	t.Parallel()

	srv, app, h, c := signedInMergeSite(t)
	h.mu.Lock()
	h.octo = "admin"
	h.mu.Unlock()
	fl := heldLevels(app)
	app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return fl })
	ctx := context.Background()
	cfg, _, ok := app.usageNow(ctx, "acme/app")
	if !ok || cfg.Pace.MaxAgents != app.Settings.Base.Pace.MaxAgents {
		t.Fatalf("before: %d agents (known %v), want the server's %d", cfg.Pace.MaxAgents, ok, app.Settings.Base.Pace.MaxAgents)
	}
	fl.setWorkspace(levels.Agents, levels.Entry{Value: levels.AgentRange{Fewest: 1, Most: 2}})
	app.LevelsChanged()
	cfg, _, ok = app.usageNow(ctx, "acme/app")
	if !ok || cfg.Pace.MaxAgents != 2 || cfg.Pace.MinAgents != 1 {
		t.Fatalf("a project sets 2: %d agents (known %v)", cfg.Pace.MaxAgents, ok)
	}
	if _, b := getForms(t, c, srv.URL+"/r/acme/app/agents"); !strings.Contains(b, "2 at once") {
		t.Errorf("the Agents page doesn't show the project's 2 agents at once:\n%s", b)
	}
	fl.setFail(true)
	app.LevelsChanged()
	if _, _, ok := app.usageNow(ctx, "acme/app"); ok {
		t.Error("levels unreadable: the settings in force are known")
	}
	if _, b := getForms(t, c, srv.URL+"/r/acme/app/agents"); strings.Contains(b, "How much agents may do") {
		t.Errorf("levels unreadable: the Agents page still offers the choice")
	}
}

// Picking the preset that matches what is in force through the levels saves
// nothing: an inherited value stays inherited (#2849).
func TestUsagePresetKeepsWhatIsInherited(t *testing.T) {
	t.Parallel()

	srv, app, h, c := signedInMergeSite(t)
	h.mu.Lock()
	h.octo = "admin"
	h.mu.Unlock()
	fl := heldLevels(app)
	app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return fl })
	small, _ := settings.UsageByKey(settings.UsageSmall)
	fl.setWorkspace(levels.Agents, levels.Entry{Value: levels.AgentRange{Fewest: 1, Most: small.MaxAgents}})
	// The start budget and Reviewers at once are held at levels too
	// (#3673): the repository's level has Low's, and its saved row's
	// copies don't count once levels are read.
	fl.set(&fl.repo, levelsRepo, levels.StartBudget, levels.Entry{Value: small.DailyStarts})
	fl.set(&fl.repo, levelsRepo, levels.ReviewParallel, levels.Entry{Value: small.Reviewers})
	app.LevelsChanged()
	st := app.Settings.For("acme/app")
	st.DailyStarts, st.ReviewParallel = 99, settings.MaxReviewParallel
	if err := app.Settings.Set(st); err != nil {
		t.Fatal(err)
	}
	_, page := getForms(t, c, srv.URL+"/r/acme/app/agents")
	if !strings.Contains(page, `value="small" checked`) {
		t.Fatalf("the matching preset isn't marked:\n%s", page)
	}
	m := regexp.MustCompile(`name="v" value="([0-9a-f]+)"`).FindStringSubmatch(page)
	if m == nil {
		t.Fatalf("no version on the page")
	}
	v := url.Values{"preset": {"small"}, "v": {m[1]}, "back": {"agents"}}
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/r/acme/app/agents/usage", strings.NewReader(v.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", srv.URL)
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("small: %d", resp.StatusCode)
	}
	if w := heldWritten(fl); len(w) != 0 {
		t.Errorf("saved %v at the repository's level, want nothing (it follows the project)", w)
	}
}
