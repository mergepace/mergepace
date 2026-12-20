package web

import (
	"context"
	"errors"
	"fmt"
	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/usage"
	"html"
	"html/template"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// budgetDB is the store the Budget block reads: each level's usage (by its
// kind), the plan reports, what runs reserved and used, and the stored
// usage reports.
type budgetDB struct {
	usageSetupDB
	// days are the daily usage rows UsageDays answers (the budget picks);
	// none: the embedded answer.
	days  []store.UsageDay
	mu    sync.Mutex
	used  map[string]int64 // by level kind
	plans []store.UsageReport
	runs  map[string]store.RunUsed
	fail  bool
	// runsOut is when each level's budget runs out at this pace (by its
	// kind), as BudgetForecasts answers.
	runsOut map[string]time.Time
}

// BudgetForecasts is BudgetStates with each budget's forecast.
func (d *budgetDB) BudgetForecasts(ctx context.Context, chain store.ReserveChain) ([]store.BudgetForecast, error) {
	states, err := d.BudgetStates(ctx, chain)
	if err != nil {
		return nil, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []store.BudgetForecast
	for i, st := range states {
		out = append(out, store.BudgetForecast{State: st,
			Forecast: usage.Projection{RunsOut: d.runsOut[chain.Budgets[i].Level.Kind]}})
	}
	return out, nil
}

func (d *budgetDB) BudgetStates(_ context.Context, chain store.ReserveChain) ([]usage.BudgetState, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.fail {
		return nil, errors.New("database down")
	}
	var out []usage.BudgetState
	for _, b := range chain.Budgets {
		cb := b.Budget
		cb.Own = b.Level.Kind == store.BudgetRepo // as the store sets it
		var buckets []usage.Bucket
		// This bucket, not an hour back: that is last week early on a Monday.
		if n := d.used[b.Level.Kind]; n > 0 {
			buckets = []usage.Bucket{{Start: usage.BucketStart(chain.Now), Usage: n}}
		}
		out = append(out, usage.State(cb, buckets, nil, nil, chain.Now))
	}
	return out, nil
}

func (d *budgetDB) UsageDays(ctx context.Context, repos []string, from, to time.Time) ([]store.UsageDay, error) {
	if d.days != nil {
		return d.days, nil
	}
	return d.usageSetupDB.UsageDays(ctx, repos, from, to)
}

func (d *budgetDB) PlanReports(context.Context, string, []store.BudgetLevel, time.Time) ([]store.UsageReport, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.plans, nil
}

func (d *budgetDB) RunUsed(_ context.Context, _, start string, _ *store.BudgetCount) (store.RunUsed, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.runs[start], nil
}

func (d *budgetDB) ReserveRun(context.Context, store.ReserveChain, store.ReserveItem) (store.Reserved, error) {
	return store.Reserved{}, nil
}

// budgetSite is a site signed in as octo with permission perm, settings at
// levels from the returned fakeLevels, db as its usage store and one
// webhook launcher l-1 (builder) with one run of it, s-0000000001, called
// in a minute ago and still running.
func budgetSite(t *testing.T, perm string, db *budgetDB) (get1 func() string, fl *fakeLevels, app *Server) {
	t.Helper()
	env := budgetEnvOf(t, perm, db)
	return env.page, env.fl, env.app
}

// budgetEnv is budgetSite with the site and the signed-in browser, to post
// the form.
type budgetEnv struct {
	t       *testing.T
	site    *httptest.Server
	browser *http.Client
	fl      *fakeLevels
	app     *Server
}

func (e budgetEnv) page() string {
	e.t.Helper()
	e.app.LevelsChanged()
	code, body := get(e.t, e.browser, e.site.URL+"/r/acme/app/team")
	if code != http.StatusOK {
		e.t.Fatalf("Agents page: %d\n%s", code, body)
	}
	return body
}

// postHX posts the budget form as htmx does: the card comes back.
func (e budgetEnv) postHX(v url.Values) (int, string) {
	e.t.Helper()
	e.app.LevelsChanged()
	code, _, body := postHX(e.t, e.browser, e.site.URL, "/r/acme/app/agents/budget", v)
	return code, body
}

// version is the version of the budget setting the form shows.
func (e budgetEnv) version() string {
	e.t.Helper()
	m := regexp.MustCompile(`class="usage-budget-form">\s*<input type="hidden" name="v" value="(\d+)"`).FindStringSubmatch(e.page())
	if m == nil {
		e.t.Fatal("the page has no budget form")
	}
	return m[1]
}

// budgetNow is the budget test sites' clock: a Wednesday, mid-week, so no
// test depends on the day it runs (#4488).
var budgetNow = time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)

func budgetEnvOf(t *testing.T, perm string, db *budgetDB) budgetEnv {
	t.Helper()
	return budgetEnvAt(t, perm, db, budgetNow)
}

// budgetEnvAt is budgetEnvOf with its clock at now.
func budgetEnvAt(t *testing.T, perm string, db *budgetDB, now time.Time) budgetEnv {
	t.Helper()
	site, app := connectorApp(t, perm)
	return budgetEnvOn(t, site, app, db, now)
}

// budgetEnvOn sets site's app up as budgetEnvOf does, its clock at now,
// and signs octo in.
func budgetEnvOn(t *testing.T, site *httptest.Server, app *Server, db *budgetDB, now time.Time) budgetEnv {
	t.Helper()
	app.Now = func() time.Time { return now }
	fl := &fakeLevels{version: 1}
	app.levelsRepoOf = func(context.Context, string, repoIDRead) (store.Repository, error) {
		return store.Repository{Host: "github.com", OwnerID: "5", RepoID: "9", OwnerLogin: "acme", Name: "acme/app"}, nil
	}
	app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return fl })
	ldb := newStartsDB(launcher.Start{ID: "s-0000000001", Repo: "acme/app", LauncherID: "l-1", Role: launcher.RoleBuilder,
		At: now.Add(-2 * time.Minute), CalledIn: now.Add(-time.Minute), Result: launcher.ResultSent})
	ldb.saved["l-1"] = launcher.Launcher{ID: "l-1", Repo: "acme/app", Kind: "webhook", Role: launcher.RoleBuilder, RunsAs: "octo"}
	app.Launch.Store = ldb
	app.Usage = db
	browser, _ := signIn(t, site, "good")
	return budgetEnv{t: t, site: site, browser: browser, fl: fl, app: app}
}

// budgetSection is the Budget block of an Agents page.
func budgetSection(t *testing.T, body string) string {
	t.Helper()
	_, after, ok := strings.Cut(body, `id="budget"`)
	if !ok {
		t.Fatalf("no Budget block:\n%s", body)
	}
	section, _, _ := strings.Cut(after, "</section>")
	return section
}

func weekly(n int64) settings.Budgets {
	return settings.Budgets{{Amount: n, Window: settings.WindowFixed, Every: settings.EveryWeek, Day: "mon", At: "00:00"}}
}

// No budget at any level: one line and nothing else; the launcher row
// says its usage isn't known, with the Setup row's link.
func TestAgentsBudgetNone(t *testing.T) {
	t.Parallel()
	page, _, _ := budgetSite(t, "write", &budgetDB{})
	body := page()
	b := budgetSection(t, body)
	if !strings.Contains(b, "Usage budget: none") {
		t.Errorf("Budget block %q", b)
	}
	for _, not := range []string{"Starting normally", "Each run:", "Change budgets", "Set aside", "No usage budget", "Starts follow the daily start budget", `id="budget-title"`} {
		if strings.Contains(b, not) {
			t.Errorf("no budget, but the block says %q", not)
		}
	}
	if !strings.Contains(body, `<a href="/r/acme/app/setup#setup-usage_report">Not known: set up the usage report</a>`) {
		t.Error("the launcher row doesn't say its usage isn't known")
	}
	// One home: the budget is inside the How much card, not a card of its
	// own headed "Budget".
	if strings.Index(body, `id="how-much"`) > strings.Index(body, `id="budget"`) || strings.Contains(body, `<h2 id="budget-title">`) {
		t.Error("the usage budget isn't inside the How much card")
	}
}

// A repository budget with room: its line with the numbers and a bar, what
// the run in flight set aside, "Starting normally.", the per-run limits
// and "Change budgets" for its admin; the launcher row says when its runs
// last reported.
func TestAgentsBudgetNormal(t *testing.T) {
	t.Parallel()
	db := &budgetDB{used: map[string]int64{store.BudgetRepo: 1_000_000},
		runs: map[string]store.RunUsed{"s-0000000001": {Reserved: 900_000, Used: 300_000, Role: "builder"}}}
	r := store.UsageReport{ReceivedAt: budgetNow.Add(-10 * time.Minute)}
	r.Repo, r.StartID, r.Kind = "acme/app", "s-0000000001", "snapshot"
	db.reports = []store.UsageReport{r}
	page, fl, _ := budgetSite(t, "admin", db)
	fl.set(&fl.repo, levelsRepo, levels.UsageBudgets, levels.Entry{Value: weekly(5_000_000)})
	body := page()
	b := budgetSection(t, body)
	inOrder(t, b, `<svg class="bar"`, "Each week, this repository: about 1M of 5M used (20%)",
		"Set aside for work in progress by agents Mergepace started: about 600k (1 task).", "Starting normally.",
		"Each run: at most 180 min, about twice what it set aside, 5 reviews, 3 tasks for builders.")
	// This repository's own budget is changed in the form above it.
	if strings.Contains(b, "Change budgets") {
		t.Errorf("the repository's own budget points to the API: %q", b)
	}
	if !strings.Contains(body, "Reports usage: yes, last report 10 minutes ago") {
		t.Error("the launcher row doesn't say when its runs last reported")
	}
	if strings.Contains(body, template.HTMLEscapeString(notSnapshotText)) {
		t.Error("a launcher that sends snapshots is said not to")
	}

	// Write access but not admin: no form, no "Change budgets".
	page2, fl2, _ := budgetSite(t, "write", db)
	fl2.set(&fl2.repo, levelsRepo, levels.UsageBudgets, levels.Entry{Value: weekly(5_000_000)})
	if b := budgetSection(t, page2()); strings.Contains(b, "Change budgets") || !strings.Contains(b, "about 1M of 5M used") {
		t.Errorf("for a person who can't change budgets: %q", b)
	}
}

// A used-up repository budget holds: the state says so and when it frees
// up; a launcher whose runs only report at the end is said to be stopped
// by time only.
func TestAgentsBudgetHolding(t *testing.T) {
	t.Parallel()
	db := &budgetDB{used: map[string]int64{store.BudgetRepo: 5_000_000}}
	r := store.UsageReport{ReceivedAt: budgetNow.Add(-2 * time.Hour)}
	r.Repo, r.StartID, r.Kind = "acme/app", "s-0000000001", "final"
	db.reports = []store.UsageReport{r}
	page, fl, _ := budgetSite(t, "write", db)
	fl.set(&fl.repo, levelsRepo, levels.UsageBudgets, levels.Entry{Value: weekly(5_000_000)})
	body := page()
	b := budgetSection(t, body)
	if !strings.Contains(b, "about 5M of 5M used (100%)") || !strings.Contains(b, "Holding: the weekly budget is used up. Starts again about") {
		t.Errorf("Budget block %q", b)
	}
	if !strings.Contains(body, template.HTMLEscapeString(notSnapshotText)) {
		t.Error("a launcher that sends no snapshots under a budget isn't flagged")
	}
}

// A shared budget seen by a person with access to the repository only (not
// the organization's admin): no amounts, no percentage, and the hold says
// whose budget it is, with no numbers.
func TestAgentsBudgetSharedHidesNumbers(t *testing.T) {
	t.Parallel()
	db := &budgetDB{used: map[string]int64{store.BudgetOrg: 4_900_000}}
	page, fl, _ := budgetSite(t, "write", db)
	fl.set(&fl.org, levelsOrg, levels.UsageBudgets, levels.Entry{Value: weekly(5_000_000)})
	b := budgetSection(t, page())
	if !strings.Contains(b, "Organization acme has a weekly budget (amounts shown to its admins).") {
		t.Errorf("Budget block %q", b)
	}
	if !strings.Contains(b, "Held by a shared budget of organization acme; starts again about") {
		t.Errorf("hold %q", b)
	}
	// The Plan limits row's own setting (95% unless set) isn't usage.
	shown := strings.ReplaceAll(b, "95%", "")
	for _, not := range []string{"4.9M", "5M", "%", `class="bar"`, "Change budgets"} {
		if strings.Contains(shown, not) {
			t.Errorf("a shared budget shows %q to a person who may not see it: %q", not, b)
		}
	}
}

// A repository whose usage the person may not see (no write access, and
// sign-in's list doesn't say it is private): the block says so and shows
// nothing else.
func TestAgentsBudgetNoWriteAccess(t *testing.T) {
	t.Parallel()
	db := &budgetDB{used: map[string]int64{store.BudgetRepo: 1_000_000}}
	page, fl, _ := budgetSite(t, "read", db)
	fl.set(&fl.repo, levelsRepo, levels.UsageBudgets, levels.Entry{Value: weekly(5_000_000)})
	b := budgetSection(t, page())
	if !strings.Contains(b, budgetHiddenText) {
		t.Errorf("Budget block %q", b)
	}
	for _, not := range []string{"1M", "Each week", "Starting normally", "Each run:"} {
		if strings.Contains(b, not) {
			t.Errorf("shows %q without write access", not)
		}
	}
}

// teamReaderEnv is a budget site where octo signs in with sign-in's
// repository list giving acme/app with perms ("pull" only, "push"…) and
// private or not ("": the list can't be read); the page's own write
// access check finds none (no app).
func teamReaderEnv(t *testing.T, perms string, private bool, db *budgetDB) budgetEnv {
	t.Helper()
	item := `{"full_name":"acme/app","permissions":` + perms + `,"private":` + strconv.FormatBool(private) + `}`
	routes := githubtest.Routes{
		"/login/oauth/access_token":          `{"access_token":"ghu_user","expires_in":28800}`,
		"/user":                              `{"login":"octo","id":1}`,
		"/user/installations":                `{"installations":[{"id":7}]}`,
		"/user/installations/7/repositories": `{"repositories":[` + item + `]}`,
		"/repos/acme/app":                    `{"default_branch":"main"}`,
	}
	if perms == "" {
		delete(routes, "/user/installations/7/repositories") // a 404: the list can't be read
	}
	gh := githubtest.NewServer(t, routes)
	site, _, app := signinAppOn(t, gh)
	app.Settings = &settings.Store{Base: config.Default()} // as connectorApp
	return budgetEnvOn(t, site, app, db, budgetNow)
}

// #4493, "Who sees usage" on the Team tab, as on the Report: a private
// repository's usage and budget amounts show to anyone who can see it,
// read access only included; a public one's only with write access, and
// others get the sentence, as does anyone whose access can't be read. The
// form to change the budget stays for admins.
func TestAgentsBudgetPrivateForReaders(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name    string
		perms   string
		private bool
		shown   bool
	}{
		{"private, read only", `{"pull":true}`, true, true},
		{"private, no permissions said", `{"pull":false}`, true, true},
		{"public, read only", `{"pull":true,"triage":true}`, false, false},
		{"public, write access", `{"push":true}`, false, true},
		{"the list can't be read", "", true, false}, // fail closed
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			db := &budgetDB{used: map[string]int64{store.BudgetRepo: 1_000_000}}
			e := teamReaderEnv(t, c.perms, c.private, db)
			e.fl.set(&e.fl.repo, levelsRepo, levels.UsageBudgets, levels.Entry{Value: weekly(5_000_000)})
			body := e.page()
			b := budgetSection(t, body)
			for _, s := range []string{"about 1M of 5M used", "Usage budget: 5M tokens a week"} {
				if got := strings.Contains(html.UnescapeString(body), s); got != c.shown {
					t.Errorf("%q shown %v, want %v:\n%s", s, got, c.shown, b)
				}
			}
			if got := strings.Contains(b, budgetHiddenText); got == c.shown {
				t.Errorf("the hidden sentence shown %v, want %v:\n%s", got, !c.shown, b)
			}
			// Never the form: none of them is an admin.
			if strings.Contains(body, `class="usage-budget-form"`) || strings.Contains(body, "Set one") {
				t.Errorf("the budget form shows to a person who isn't an admin:\n%s", b)
			}
			_, card := e.postHX(budgetForm("2M", "week", "1"))
			if len(e.fl.savesMade()) != 0 {
				t.Errorf("a post by a person who isn't an admin saved:\n%s", card)
			}
		})
	}
}

// Budgets that can't be read show no numbers and no state: never "Starting
// normally." or "No usage budget".
func TestAgentsBudgetUnread(t *testing.T) {
	t.Parallel()
	db := &budgetDB{fail: true}
	page, fl, _ := budgetSite(t, "write", db)
	fl.set(&fl.repo, levelsRepo, levels.UsageBudgets, levels.Entry{Value: weekly(5_000_000)})
	b := budgetSection(t, page())
	if !strings.Contains(b, template.HTMLEscapeString(budgetUnreadText)) || strings.Contains(b, "Starting normally") || strings.Contains(b, "No usage budget") {
		t.Errorf("Budget block %q", b)
	}
}

// "Change budgets" for an organization's or a project's budget opens the
// usage budget on that level's How much tab; the server's points to the
// settings API.
func TestAgentsBudgetChangeLinks(t *testing.T) {
	t.Parallel()
	env := budgetEnvOf(t, "admin", &budgetDB{})
	env.fl.set(&env.fl.org, levelsOrg, levels.UsageBudgets, levels.Entry{Value: weekly(5_000_000)})
	env.fl.set(&env.fl.project, levelsProject, levels.UsageBudgets, levels.Entry{Value: weekly(4_000_000)})
	yes := func(levels.Ref) bool { return true }
	b := env.app.budgetBlockFor(context.Background(), "acme/app", budgetViewer{usage: true, sees: yes, may: yes})
	got := map[string]string{}
	for _, c := range b.Change {
		got[c.From] = c.Href
	}
	if h := got[budgetPlace(levelsOrg)]; h != "/w/acme/team#row-usage_budgets" {
		t.Errorf("organization's Change budgets: %q (all: %v)", h, got)
	}
	if h := got[budgetPlace(levelsProject)]; h != "/w/acme/p/"+levelsProject.ID+"/team#row-usage_budgets" {
		t.Errorf("project's Change budgets: %q (all: %v)", h, got)
	}
	if h := budgetChangeHref("acme/app", levels.Ref{Kind: levels.Server}); h != budgetsHelp {
		t.Errorf("server's Change budgets: %q", h)
	}
}

// budgetRoundTrip is an http.RoundTripper made of a function.
type budgetRoundTrip func(*http.Request) (*http.Response, error)

func (f budgetRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// budgetProjectLevels is fakeLevels with project p1's repositories (the
// rest of projectsStore isn't used by the Budget block); fail makes the
// read fail.
type budgetProjectLevels struct {
	*fakeLevels
	projectsStore
	repos []string
	fail  bool
}

// Projects is the header's switcher list: none here.
func (p *budgetProjectLevels) Projects(context.Context, string, string) ([]store.Project, error) {
	return nil, nil
}

func (p *budgetProjectLevels) ProjectRepos(_ context.Context, id string) ([]store.Repository, error) {
	if p.fail {
		return nil, errors.New("database down")
	}
	if id != levelsProject.ID {
		return nil, store.ErrProjectNotFound
	}
	var out []store.Repository
	for _, n := range p.repos {
		out = append(out, store.Repository{Name: n})
	}
	return out, nil
}

// sharedBudgetEnv is a site where octo (write access, not an admin of
// acme) has every repository of mine in its list (nil: the list can't be
// read) and the app is installed on installed (nil: the app's list can't
// be read).
func sharedBudgetEnv(t *testing.T, db *budgetDB, mine, installed []string) budgetEnv {
	t.Helper()
	env := budgetEnvOf(t, "write", db)
	env.app.setListRepos(func(context.Context, *http.Request) ([]string, error) {
		if mine == nil {
			return nil, errors.New("GitHub is down")
		}
		return mine, nil
	})
	base := env.app.App.HTTP.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	// The app's list of repositories: installation 7 (its token is the
	// site's) with installed; without the list, a 404.
	routes := githubtest.Routes{}
	listPaths := map[string]bool{"/app/installations": true, "/installation/repositories": true}
	if installed != nil {
		var list []string
		for _, n := range installed {
			list = append(list, fmt.Sprintf(`{"full_name":%q}`, n))
		}
		routes["/app/installations"] = `[{"id":7,"account":{"login":"acme"}}]`
		routes["/installation/repositories"] = `{"repositories":[` + strings.Join(list, ",") + `]}`
	}
	env.app.App.HTTP = &http.Client{Transport: budgetRoundTrip(func(r *http.Request) (*http.Response, error) {
		if !listPaths[r.URL.Path] {
			return base.RoundTrip(r)
		}
		w := httptest.NewRecorder()
		routes.ServeHTTP(w, r)
		return w.Result(), nil
	})}
	return env
}

// wantAmounts checks whether the Budget block shows the shared budget's
// amounts, or only the sentence without them.
func wantAmounts(t *testing.T, name, page string, shown bool, hidden string) {
	t.Helper()
	b := budgetSection(t, page)
	if has := strings.Contains(b, "4.9M of 5M used"); has != shown {
		t.Errorf("%s: amounts shown %v, want %v:\n%s", name, has, shown, b)
	}
	if !shown && !strings.Contains(b, hidden) {
		t.Errorf("%s: no sentence without amounts:\n%s", name, b)
	}
}

// A person who isn't an admin but can see every repository of the
// organization sees its budget's amounts ("Who sees usage"); one who
// can't see one of them, or whose access can't be read, doesn't.
func TestAgentsBudgetOrgAmountsForWhoSeesEveryRepo(t *testing.T) {
	t.Parallel()
	const hidden = "Organization acme has a weekly budget (amounts shown to its admins)."
	for _, c := range []struct {
		name            string
		mine, installed []string
		shown           bool
	}{
		{"sees every repository", []string{"acme/app", "ACME/web"}, []string{"acme/app", "acme/web", "other/x"}, true},
		{"misses one", []string{"acme/app", "other/x"}, []string{"acme/app", "acme/web", "other/x"}, false},
		{"own list unread", nil, []string{"acme/app"}, false},
		{"organization's list unread", []string{"acme/app"}, nil, false},
		{"organization's list empty", []string{"acme/app"}, []string{"other/x"}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			env := sharedBudgetEnv(t, &budgetDB{used: map[string]int64{store.BudgetOrg: 4_900_000}}, c.mine, c.installed)
			env.fl.set(&env.fl.org, levelsOrg, levels.UsageBudgets, levels.Entry{Value: weekly(5_000_000)})
			wantAmounts(t, c.name, env.page(), c.shown, hidden)
		})
	}
}

// The same for a project's budget: its repositories are the project's.
func TestAgentsBudgetProjectAmountsForWhoSeesEveryRepo(t *testing.T) {
	t.Parallel()
	const hidden = "Project Mobile app has a weekly budget (amounts shown to its admins)."
	for _, c := range []struct {
		name          string
		mine, project []string
		fail, shown   bool
	}{
		{"sees every repository", []string{"acme/app", "acme/web"}, []string{"acme/app", "acme/web"}, false, true},
		{"misses one", []string{"acme/app"}, []string{"acme/app", "acme/web"}, false, false},
		{"own list unread", nil, []string{"acme/app"}, false, false},
		{"project's list unread", []string{"acme/app"}, []string{"acme/app"}, true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			env := sharedBudgetEnv(t, &budgetDB{used: map[string]int64{store.BudgetProject: 4_900_000}}, c.mine, nil)
			pl := &budgetProjectLevels{fakeLevels: env.fl, repos: c.project, fail: c.fail}
			env.app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return pl })
			env.fl.set(&env.fl.project, levelsProject, levels.UsageBudgets, levels.Entry{Value: weekly(5_000_000)})
			wantAmounts(t, c.name, env.page(), c.shown, hidden)
		})
	}
}

// The organization's admins see the amounts without any list being read,
// as before; without sign-in everyone past the web password does.
func TestAgentsBudgetSharedAmountsAdminsAndNoSignIn(t *testing.T) {
	t.Parallel()
	env := sharedBudgetEnv(t, &budgetDB{used: map[string]int64{store.BudgetOrg: 4_900_000}}, nil, nil)
	env.app.permMu.Lock()
	env.app.perms = permsFrom(map[string]permEntry{ownerAdminKey(1, "octo", 5, "acme"): {perm: ownerAdminYes, at: env.app.Now()}})
	env.app.permMu.Unlock()
	env.fl.set(&env.fl.org, levelsOrg, levels.UsageBudgets, levels.Entry{Value: weekly(5_000_000)})
	wantAmounts(t, "admin", env.page(), true, "")

	off := (&Server{}).budgetViewerFor(httptest.NewRequest(http.MethodGet, "/r/acme/app/team", nil), "acme/app")
	for _, ref := range []levels.Ref{levelsOrg, levelsProject} {
		if !off.sees(ref) {
			t.Errorf("without sign-in, %v's amounts are hidden", ref.Kind)
		}
	}
}
