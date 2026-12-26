package web

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"html"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/orglimits"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/setupcheck"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/usage"
)

// orgSite is a server whose code host counts every read.
func orgSite(t *testing.T) (*Server, *atomic.Int64) {
	t.Helper()
	ok := fakeHost(t)
	t.Cleanup(ok.Close)
	reads := &atomic.Int64{}
	host := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reads.Add(1)
		r2, _ := http.NewRequest(r.Method, ok.URL+r.URL.RequestURI(), nil)
		resp, err := ok.Client().Do(r2)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		w.WriteHeader(resp.StatusCode)
		io.Copy(w, resp.Body)
	}))
	t.Cleanup(host.Close)
	client := &github.Client{BaseURL: host.URL, HTTP: githubtest.HTTP(host)}
	cfg := config.Default()
	app, err := New(client, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	store, _ := lease.Open("")
	app.Router = &route.Router{Src: client, Leases: store, Config: cfg, Now: time.Now}
	// Every repository has been checked, so the Setup column counts its
	// rows, which needs its ID.
	app.Setup = &fakeSetup{ok: true, checked: setupChecked}
	app.Settings = &settings.Store{Base: cfg}
	// A missing 7-day report a visit starts reads nothing here: its job
	// stays running (TestOrgStartsMissingReports).
	app.runReport = func(*job) {}
	// Repository IDs are read from the code host too: those reads count.
	app.RepoIDs = &github.RepoIDs{Fetch: func(context.Context, string, string) (string, error) {
		reads.Add(1)
		return "42", nil
	}}
	return app, reads
}

func renderOrg(t *testing.T, s *Server, o orgData) string {
	t.Helper()
	var b bytes.Buffer
	w := httptest.NewRecorder()
	s.render(w, "home", "layout.html", s.page(httptest.NewRequest("GET", "/", nil), pageData{Title: "All repositories", Repos: []string{"x/y"}, Org: &o}))
	b.Write(w.Body.Bytes())
	return b.String()
}

// orgTile is the number on the totals tile labelled label.
func orgTile(t *testing.T, body, label string) string {
	t.Helper()
	return textAfter(t, body, `<span class="lbl">`+label+`</span><span class="num">`, "</span>")
}

// countingSetup is a SetupSource and SetupPrefetcher that keeps its
// Prefetch calls and counts its Latest calls: latest in all, beyond those
// for a repository the last Prefetch didn't read (which a real one would
// read again).
type countingSetup struct {
	fakeSetup
	mu       sync.Mutex
	prefetch [][]string
	latest   map[string]int
	beyond   int
}

func (c *countingSetup) Prefetch(repos []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.prefetch = append(c.prefetch, append([]string(nil), repos...))
}

func (c *countingSetup) Latest(repo string) ([]setupcheck.Row, time.Time, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.latest == nil {
		c.latest = map[string]int{}
	}
	c.latest[repo]++
	if len(c.prefetch) == 0 || !slices.Contains(c.prefetch[len(c.prefetch)-1], repo) {
		c.beyond++
	}
	return c.fakeSetup.Latest(repo)
}

// orgUseLaunchers is a launcher store that counts what organizations hold
// of this server's caps (OrgUseReader), recording what it was asked.
type orgUseLaunchers struct {
	*fakeLaunchers
	mu     sync.Mutex
	counts map[string]orglimits.Counts
	down   bool
	asked  [][]string
}

func (f *orgUseLaunchers) OrgUse(_ context.Context, orgs []string, _ time.Time) (map[string]orglimits.Counts, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, orgs)
	if f.down {
		return nil, fmt.Errorf("database down")
	}
	out := map[string]orglimits.Counts{}
	for org, c := range f.counts {
		if orgs == nil || slices.ContainsFunc(orgs, func(o string) bool { return strings.EqualFold(o, org) }) {
			out[org] = c
		}
	}
	return out, nil
}

func withOrgUse(app *Server, counts map[string]orglimits.Counts) *orgUseLaunchers {
	f := &orgUseLaunchers{fakeLaunchers: &fakeLaunchers{saved: map[string]launcher.Launcher{}}, counts: counts}
	app.Launch.Store = f
	return f
}

// orgStatsSite is a server reading f's stats rows (none without f).
func orgStatsSite(t *testing.T, f *fakeStats) *Server {
	t.Helper()
	app := statsPage(t, f)
	if f == nil {
		app.Usage = nil
	}
	return app
}

// mergedPulls are n agent pull requests of repo merged yesterday.
func mergedPulls(repo string, n int) []store.StatsPull {
	var out []store.StatsPull
	for i := range n {
		opened := statsNow.Add(-time.Duration(20+i) * time.Hour)
		out = append(out, store.StatsPull{Repo: repo, PR: 100 + i, Opened: opened, Ended: opened.Add(time.Hour),
			Outcome: stats.OutcomeMerged, ComputedAt: statsNow.Add(-5 * time.Minute)})
	}
	return out
}

// orgAdvice is a stored suggestion of a repository's answer.
func orgAdvice(id string, involved time.Duration, count int) statsAdvice {
	return statsAdvice{ID: id, Kind: string(stats.KindAsk), Sentence: id + " sentence", Action: string(stats.ActionUnavailable),
		TimeInvolved: involved, Count: count}
}

// alertsSetup is a Setup source whose latest rows are per repository
// (none: not checked yet).
type alertsSetup map[string][]setupcheck.Row

func (a alertsSetup) Latest(repo string) ([]setupcheck.Row, time.Time, bool) {
	rows, ok := a[repo]
	return rows, setupChecked, ok
}

// alertsOAuth is fakeOAuth listing repos with the person's permissions
// (a JSON object each, "" for none), counting every call.
func alertsOAuth(t *testing.T, calls *atomic.Int64, repos map[string]string) *httptest.Server {
	t.Helper()
	names := slices.Sorted(maps.Keys(repos))
	var list []string
	for _, n := range names {
		item := `{"full_name":"` + n + `"`
		if p := repos[n]; p != "" {
			item += `,"permissions":` + p
		}
		list = append(list, item+"}")
	}
	return githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		switch r.URL.Path {
		case "/login/oauth/access_token":
			io.WriteString(w, `{"access_token":"ghu_user","expires_in":28800}`)
		case "/user":
			io.WriteString(w, `{"login":"octo","id":1}`)
		case "/user/installations":
			io.WriteString(w, `{"installations":[{"id":7}]}`)
		case "/user/installations/7/repositories":
			io.WriteString(w, `{"repositories":[`+strings.Join(list, ",")+`]}`)
		default:
			http.NotFound(w, r)
		}
	}))
}

// alertsCells is each repository's "Security alerts" cell on body, by
// name; a row without the cell (one the viewer may not see alerts for)
// is left out.
func alertsCells(body string) map[string]string { return needsCells(body) }

// needsCells is each repository's "Needs you" cell on body, by name.
func needsCells(body string) map[string]string {
	re := regexp.MustCompile(`(?s)<th scope="row" data-label="Repository"><a href="[^"]*">([^<]+)</a></th>.*?<td data-label="Needs you">([^<]*)</td>`)
	out := map[string]string{}
	for _, m := range re.FindAllStringSubmatch(body, -1) {
		out[m[1]] = html.UnescapeString(m[2])
	}
	return out
}

var alertsRows = alertsSetup{
	"acme/app":    {{Key: setupcheck.KeyAlerts, State: setupcheck.Done, Count: 3}},
	"acme/full":   {{Key: setupcheck.KeyAlerts, State: setupcheck.Done, Count: setupcheck.AlertsCountMax}},
	"acme/off":    {{Key: setupcheck.KeyAlerts, State: setupcheck.Optional}},
	"acme/none":   {{Key: setupcheck.KeyAlerts, State: setupcheck.Done}},
	"acme/public": {{Key: setupcheck.KeyAlerts, State: setupcheck.Done, Count: 7}},
	// acme/new isn't checked yet.
}

// conflictRows are a repository's Setup rows with the conflicts count
// stored the way the Setup checker keeps it (setupcheck.Rows).
func conflictRows(n int, more bool) []setupcheck.Row {
	return setupcheck.Rows(setupcheck.Facts{Installed: setupcheck.Yes, Conflicts: setupcheck.Count(n), ConflictsMore: more})
}

// fakeOrgUsage is a fake store of daily usage (OrgUsageReader): its days,
// the repositories each read asked for, and an error to give.
type fakeOrgUsage struct {
	mu    sync.Mutex
	days  []store.UsageDay
	asked [][]string
	err   error
}

func (f *fakeOrgUsage) UsageDays(_ context.Context, repos []string, from, to time.Time) ([]store.UsageDay, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, slices.Clone(repos))
	if f.err != nil {
		return nil, f.err
	}
	var out []store.UsageDay
	for _, d := range f.days {
		if slices.ContainsFunc(repos, func(r string) bool { return strings.EqualFold(r, d.Repo) }) && !d.Day.Before(from.Truncate(24*time.Hour)) && !d.Day.After(to) {
			out = append(out, d)
		}
	}
	return out, nil
}

func usageDay(repo string, day time.Time, n float64) store.UsageDay {
	return store.UsageDay{Repo: repo, Day: day, Usage: &n, RunsReported: 1}
}

// usageOrg is two organizations' repositories (named groups), with what
// each merged in the last 7 days.
func usageOrg() orgData {
	row := func(name string, merged int) orgRow {
		return orgRow{Name: name, merged: merged, hasReport: true, hasData: true, BiggestWait: "—"}
	}
	g := func(name string, rows ...orgRow) orgGroup {
		return orgGroup{Name: name, Rows: rows, sumHead: plural(len(rows), "repository", "repositories") + " · merged", sumTail: " · 1 suggestion"}
	}
	return orgData{Groups: []orgGroup{
		g("acme", row("acme/app", 10), row("acme/web", 4), row("acme/new", 0)),
		g("beta", row("beta/api", 3)),
	}}
}

func orgCells(d orgData) map[string]string {
	out := map[string]string{}
	for _, g := range d.Groups {
		for _, r := range g.Rows {
			out[r.Name] = r.UsagePerMerged
		}
	}
	return out
}

// failingStarts is a launcher store whose starts can't be read.
type failingStarts struct{ *fakeLaunchers }

func (failingStarts) RecentStarts(context.Context, string, time.Time) ([]launcher.Start, error) {
	return nil, errors.New("database down")
}

// orgBudgetLevels is settings at levels for several repositories (each
// owner an organization, IDs from orgBudgetIDs), with usage budgets set
// at each organization or repository as the test gives.
type orgBudgetLevels struct {
	mu    sync.Mutex
	org   map[string]settings.Budgets // by owner
	repo  map[string]settings.Budgets // by owner/name
	reads int
}

// orgBudgetIDs are the test repositories' owner and repository IDs.
var orgBudgetIDs = map[string][2]string{"acme/app": {"5", "9"}, "acme/web": {"5", "10"}, "acme/new": {"5", "11"}, "beta/api": {"6", "20"}}

func (f *orgBudgetLevels) ReadChain(_ context.Context, r store.Repository) (store.StoredChain, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	owner, _, _ := strings.Cut(r.Name, "/")
	lvl := func(ref levels.Ref, b settings.Budgets) *store.StoredLevel {
		l := &store.StoredLevel{Level: levels.Level{Ref: ref, Settings: map[levels.Setting]levels.Entry{}}, Versions: map[levels.Setting]int64{}}
		if b != nil {
			l.Level.Settings[levels.UsageBudgets] = levels.Entry{Value: b}
			l.Versions[levels.UsageBudgets] = 1
		}
		return l
	}
	return store.StoredChain{
		Org:             lvl(levels.Ref{Kind: levels.Org, ID: store.OrgKey(r.Host, r.OwnerID), Name: owner}, f.org[owner]),
		Repo:            lvl(levels.Ref{Kind: levels.Repo, ID: store.RepoKey(r.Host, r.RepoID), Name: r.Name}, f.repo[r.Name]),
		SettingsVersion: 1,
	}, nil
}

func (f *orgBudgetLevels) SettingsVersion(context.Context) (int64, error) { return 1, nil }

func (f *orgBudgetLevels) Save(context.Context, levels.Ref, store.Who, []store.Change) (int64, error) {
	return 0, errors.New("no saves here")
}

func (f *orgBudgetLevels) SaveAsServer(context.Context, levels.Ref, []store.Change) (int64, error) {
	return 0, errors.New("no saves here")
}

// fakeBudgets answers BudgetForecasts from used (by level kind and key,
// e.g. "org github.com:5"), and records the levels each read asked for.
type fakeBudgets struct {
	mu      sync.Mutex
	used    map[string]int64
	runsOut map[string]time.Time
	asked   []string // "repo: kind key", one per budget read
	fail    bool
}

func (f *fakeBudgets) BudgetForecasts(_ context.Context, chain store.ReserveChain) ([]store.BudgetForecast, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail {
		return nil, errors.New("database down")
	}
	var out []store.BudgetForecast
	for _, b := range chain.Budgets {
		k := b.Level.Kind + " " + b.Level.Key
		f.asked = append(f.asked, chain.Repo+": "+k)
		cb := b.Budget
		cb.Own = b.Level.Kind == store.BudgetRepo
		var buckets []usage.Bucket
		if n := f.used[k]; n > 0 {
			buckets = []usage.Bucket{{Start: usage.BucketStart(chain.Now.Add(-time.Hour)), Usage: n}}
		}
		out = append(out, store.BudgetForecast{State: usage.State(cb, buckets, nil, nil, chain.Now),
			SetAside: 300_000, Runs: 2, Forecast: usage.Projection{RunsOut: f.runsOut[k]}})
	}
	return out, nil
}

func (f *fakeBudgets) BudgetStates(context.Context, store.ReserveChain) ([]usage.BudgetState, error) {
	return nil, errors.New("not read here")
}

func (f *fakeBudgets) PlanReports(context.Context, string, []store.BudgetLevel, time.Time) ([]store.UsageReport, error) {
	return nil, nil
}

// budgetOrgSite is orgSite with settings at levels from fl and the time
// fixed at a Wednesday, 10:00 UTC.
func budgetOrgSite(t *testing.T, fl *orgBudgetLevels) *Server {
	t.Helper()
	app, _ := orgSite(t)
	now := time.Date(2026, 11, 18, 10, 0, 0, 0, time.UTC)
	app.Now = func() time.Time { return now }
	app.levelsRepoOf = func(_ context.Context, repo string, _ repoIDRead) (store.Repository, error) {
		ids, ok := orgBudgetIDs[repo]
		if !ok {
			return store.Repository{}, errors.New("not found")
		}
		owner, _, _ := strings.Cut(repo, "/")
		return store.Repository{Host: "github.com", OwnerID: ids[0], RepoID: ids[1], OwnerLogin: owner, Name: repo}, nil
	}
	app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return fl })
	return app
}

// budgetsOnPage fills d's usage and budgets as withUsage does, with every
// repository's usage shown but those in hidden, and the shared budgets'
// amounts shown when sees says so.
func budgetsOnPage(app *Server, d *orgData, rd OrgBudgetReader, hidden string, sees bool) {
	day := app.Now().UTC().Truncate(24 * time.Hour)
	shown, ok := app.fillUsage(context.Background(), d, &fakeOrgUsage{days: []store.UsageDay{usageDay("acme/app", day, 2_000_000)}},
		func(repo string) bool { return repo != hidden })
	if ok {
		app.withBudgets(context.Background(), d, shown, rd, func(string, levels.Ref) bool { return sees })
	}
}

func weeklyBudget(n int64) settings.Budgets {
	return settings.Budgets{{Amount: n, Window: settings.WindowFixed, Every: settings.EveryWeek, Day: "sun", At: "18:00"}}
}

// threeRepos is a projects store whose project holds three repositories.
type threeRepos struct{ *fakeProjects }

func (threeRepos) ProjectRepos(context.Context, string) ([]store.Repository, error) {
	return []store.Repository{{RepoID: "9"}, {RepoID: "10"}, {RepoID: "11"}}, nil
}

// orgFakeBuild builds rows with no numbers, keeping each as orgRowFor
// does (orgKept), counting every build; the repositories in needy have one
// Needs-you line.
func orgFakeBuild(s *Server, needy map[string]bool, builds *atomic.Int64) func(context.Context, string) (orgRow, []orgNeed, time.Time) {
	return func(_ context.Context, repo string) (orgRow, []orgNeed, time.Time) {
		builds.Add(1)
		row := orgBlankRow(repo)
		row.hasData = true
		var needs []orgNeed
		if needy[repo] {
			needs = []orgNeed{{Text: repo + ": tests are failing on main", Link: repoPath(repo), red: true}}
			row.needs = 1
		}
		now := s.Now()
		s.orgLast.put(repo, row, needs, now)
		return s.withReport(row), needs, now
	}
}

func orgRepos(owner string, n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("%s/r%03d", owner, i)
	}
	return out
}

func orgPageNames(o orgData) []string {
	var out []string
	for _, g := range o.Groups {
		for _, r := range g.Rows {
			out = append(out, r.Name)
		}
	}
	return out
}
