package web

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/dispatch"

	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/replay"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web/knowledge"
)

// statsNow is the tests' fixed clock: a Friday afternoon.
var statsNow = time.Date(2026, 11, 13, 15, 0, 0, 0, time.UTC)

// fakeStats is a usage store that also keeps stats rows, read like the
// store reads them: by repository (ignoring case) and UTC day.
type fakeStats struct {
	*fakeUsage
	mu       sync.Mutex
	asked    []string // repositories asked for, lower case
	days     []store.StatsDay
	pulls    []store.StatsPull
	tasks    []store.StatsTask
	files    []store.StatsFile
	blockers []store.StatsBlocker
	breaks   []store.StatsBreak
	runs     []store.StatsRun
	host     []store.StatsHostReview
	flow     []stats.FlowDay
	flowErr  error // FlowFactDays returns it when set: saved flow facts that can't be read
	err      error // StatsDays returns it when set: a database set but not reachable
}

func newFakeStats() *fakeStats { return &fakeStats{fakeUsage: &fakeUsage{ids: map[string]bool{}}} }

func (f *fakeStats) in(repos []string, repo string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, r := range repos {
		if !slices.Contains(f.asked, strings.ToLower(r)) {
			f.asked = append(f.asked, strings.ToLower(r))
		}
	}
	return slices.ContainsFunc(repos, func(r string) bool { return strings.EqualFold(r, repo) })
}

func inDays(day, from, to time.Time) bool { return !day.Before(from) && !day.After(to) }

func filter[T any](f *fakeStats, list []T, repos []string, keep func(T) (string, bool)) []T {
	var out []T
	for _, x := range list {
		repo, ok := keep(x)
		if f.in(repos, repo) && ok {
			out = append(out, x)
		}
	}
	return out
}

func (f *fakeStats) StatsDays(_ context.Context, repos []string, from, to time.Time) ([]store.StatsDay, error) {
	if f.err != nil {
		return nil, f.err
	}
	return filter(f, f.days, repos, func(d store.StatsDay) (string, bool) {
		return d.Repo, inDays(d.Day, from, to) && d.Agent == "" && !d.Account
	}), nil
}

// StatsAgentDays reads each agent's and account's rows, as the store does.
func (f *fakeStats) StatsAgentDays(_ context.Context, repos []string, from, to time.Time) ([]store.StatsDay, error) {
	if f.err != nil {
		return nil, f.err
	}
	return filter(f, f.days, repos, func(d store.StatsDay) (string, bool) {
		return d.Repo, inDays(d.Day, from, to) && (d.Agent != "" || d.Account)
	}), nil
}

func (f *fakeStats) StatsHostReviews(_ context.Context, repos []string, from, to time.Time) ([]store.StatsHostReview, error) {
	if f.err != nil {
		return nil, f.err
	}
	return filter(f, f.host, repos, func(x store.StatsHostReview) (string, bool) { return x.Repo, inDays(x.Day, from, to) }), nil
}

func (f *fakeStats) StatsPulls(_ context.Context, repos []string, from, to time.Time) ([]store.StatsPull, error) {
	return filter(f, f.pulls, repos, func(p store.StatsPull) (string, bool) {
		return p.Repo, p.Ended.IsZero() || inDays(p.Ended.Truncate(24*time.Hour), from, to)
	}), nil
}

func (f *fakeStats) StatsTasks(_ context.Context, repos []string, from, to time.Time) ([]store.StatsTask, error) {
	return filter(f, f.tasks, repos, func(t store.StatsTask) (string, bool) { return t.Repo, true }), nil
}

func (f *fakeStats) StatsFiles(_ context.Context, repos []string, from, to time.Time) ([]store.StatsFile, error) {
	return filter(f, f.files, repos, func(x store.StatsFile) (string, bool) { return x.Repo, inDays(x.Day, from, to) }), nil
}

func (f *fakeStats) StatsBlockers(_ context.Context, repos []string, from, to time.Time) ([]store.StatsBlocker, error) {
	return filter(f, f.blockers, repos, func(x store.StatsBlocker) (string, bool) { return x.Repo, inDays(x.Day, from, to) }), nil
}

func (f *fakeStats) StatsBreaks(_ context.Context, repos []string, from, to time.Time) ([]store.StatsBreak, error) {
	return filter(f, f.breaks, repos, func(x store.StatsBreak) (string, bool) { return x.Repo, true }), nil
}

func (f *fakeStats) StatsRuns(_ context.Context, repos []string, since time.Time) ([]store.StatsRun, error) {
	return filter(f, f.runs, repos, func(x store.StatsRun) (string, bool) { return x.Repo, !x.Started.Before(since) }), nil
}

// FlowFactDays reads the saved flow facts as the store does: [from, to).
func (f *fakeStats) FlowFactDays(_ context.Context, repos []string, from, to time.Time) ([]stats.FlowDay, error) {
	if f.flowErr != nil {
		return nil, f.flowErr
	}
	return filter(f, f.flow, repos, func(x stats.FlowDay) (string, bool) { return x.Repo, !x.Date.Before(from) && x.Date.Before(to) }), nil
}

var _ StatsStore = (*fakeStats)(nil)

func day(n int) time.Time { return time.Date(2026, 11, n, 0, 0, 0, 0, time.UTC) }

// twoReposTwoDays is acme/app and acme/web, each with rows on two days.
// Seven pull requests merged (four in acme/app), so suggestions are shown.
func twoReposTwoDays() *fakeStats {
	f := newFakeStats()
	computed := statsNow.Add(-10 * time.Minute)
	f.days = []store.StatsDay{
		{Repo: "acme/app", Day: day(11), ComputedAt: computed.Add(-time.Hour), Parts: map[string]store.StatsDayPart{
			stats.PartReviewAgent: {Seconds: 3600, Starts: 1, Longest: 3600},
			stats.PartWorking:     {Seconds: 7200, Starts: 2, Longest: 4000},
			stats.PartTests:       {Seconds: 600, Starts: 2, Longest: 400},
		}, TasksTaken: 2, TasksGivenBack: 1, TestsStopped: 1, TestsStoppedMinutes: 4, MainBreaks: 1, MainRedSeconds: 3600, MainRedSecondsAfterMerge: 3600},
		{Repo: "acme/app", Day: day(12), ComputedAt: computed, MayBeIncomplete: true, Parts: map[string]store.StatsDayPart{
			stats.PartReviewAgent: {Seconds: 600, Starts: 3, Longest: 300},
		}, TasksTaken: 1, TasksRanOut: 1},
		// An agent's own row is not added to the repository's.
		{Repo: "acme/app", Day: day(12), Agent: "builder-a", Parts: map[string]store.StatsDayPart{
			stats.PartReviewAgent: {Seconds: 99999, Starts: 9},
		}},
		{Repo: "acme/web", Day: day(12), ComputedAt: computed.Add(-2 * time.Hour), Parts: map[string]store.StatsDayPart{
			stats.PartReviewAgent: {Seconds: 1800, Starts: 1, Longest: 1800},
			stats.PartMerge:       {Seconds: 1200, Starts: 2, Longest: 900},
		}},
		{Repo: "acme/web", Day: day(13), ComputedAt: computed.Add(-3 * time.Hour), Parts: map[string]store.StatsDayPart{
			stats.PartMerge: {Seconds: 600, Starts: 1, Longest: 600},
		}},
		// Before a 3-day period.
		{Repo: "acme/app", Day: day(5), Parts: map[string]store.StatsDayPart{stats.PartMerge: {Seconds: 50000, Starts: 1}}},
	}
	for i := range 7 {
		repo := "acme/app"
		if i%2 == 1 {
			repo = "acme/web"
		}
		opened := statsNow.Add(-time.Duration(30+i) * time.Hour)
		f.pulls = append(f.pulls, store.StatsPull{Repo: repo, PR: 10 + i, Opened: opened, Ended: opened.Add(time.Hour),
			Outcome: stats.OutcomeMerged, ComputedAt: computed.Add(-time.Hour)})
	}
	f.pulls = append(f.pulls,
		store.StatsPull{Repo: "acme/app", PR: 30, Opened: statsNow.Add(-40 * time.Hour), Ended: statsNow.Add(-20 * time.Hour),
			Outcome: stats.OutcomeClosed, Redone: true, Parts: map[string]store.StatsPart{stats.PartWorking: {Seconds: 500, Starts: 1}}},
		store.StatsPull{Repo: "acme/web", PR: 31, Opened: statsNow.Add(-time.Hour), Outcome: stats.OutcomeOpen})
	f.runs = []store.StatsRun{
		{Repo: "acme/app", Run: "s-1", Agent: "builder-a", Role: "builder", Started: statsNow.Add(-5 * time.Hour), Ended: statsNow.Add(-4 * time.Hour)},
		{Repo: "acme/web", Run: "s-2", Agent: "builder-b", Role: "builder", Started: statsNow.Add(-3 * time.Hour), Ended: statsNow.Add(-2 * time.Hour), DidSomething: true},
	}
	f.breaks = []store.StatsBreak{{Repo: "acme/app", PR: 12, FailingFrom: day(11).Add(time.Hour), FailingTo: day(11).Add(2 * time.Hour)}}
	return f
}

func statsPage(t *testing.T, f *fakeStats) *Server {
	t.Helper()
	app, _ := tokenServer(t)
	app.Now = func() time.Time { return statsNow }
	app.keepRequire("acme/app", requireEntry{state: "no", at: statsNow}) // known, so the Report may suggest requiring it
	if f != nil {
		app.Usage = f
	}
	return app
}

func part(a statsAnswer, name string) statsPart {
	for _, p := range a.Parts {
		if p.Part == name {
			return p
		}
	}
	return statsPart{}
}

func TestStatsSumsDaysAndRepositories(t *testing.T) {
	t.Parallel()

	app := statsPage(t, twoReposTwoDays())
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	a, err := app.readStats(r, []string{"acme/app", "acme/web", "ACME/app"}, 3)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(a.Repos, []string{"acme/app", "acme/web"}) || a.From != "2026-11-11" || a.To != "2026-11-13" || a.Days != 3 {
		t.Fatalf("period: %+v", a)
	}
	// 3600+600+1800 seconds over 1+3+1 starts: 1200 s each, not an average
	// of the days' averages.
	ra := part(a, stats.PartReviewAgent)
	if ra.Seconds != 6000 || ra.Started != 5 || ra.AverageSeconds != 1200 || ra.Name != "Waiting for the reviewer agent" {
		t.Fatalf("reviewer part: %+v", ra)
	}
	if m := part(a, stats.PartMerge); m.Seconds != 1800 || m.Started != 3 || m.AverageSeconds != 600 {
		t.Fatalf("merge part (the 5th is outside the period): %+v", m)
	}
	// Waiting leaves out working: 6000 + 600 + 1800.
	if a.WaitingSeconds != 8400 {
		t.Fatalf("waiting %d", a.WaitingSeconds)
	}
	if w := part(a, stats.PartWorking); w.Seconds != 7200 || w.Share != 0 {
		t.Fatalf("working: %+v", w)
	}
	if a.BiggestWait == nil || a.BiggestWait.Part != stats.PartReviewAgent || a.BiggestWait.Share < 0.71 || a.BiggestWait.Share > 0.72 {
		t.Fatalf("biggest wait: %+v", a.BiggestWait)
	}
	want := statsWasted{TasksTaken: 3, TasksNoPR: 2, TasksGivenBack: 1, TasksRanOut: 1, TestsStopped: 1, TestsStoppedMinutes: 4,
		PRsRedone: 1, PRsClosed: 1, TimeThrownSeconds: 500, MainBreaks: 1, MainRedAfterMergeSeconds: 3600}
	if a.Wasted != want {
		t.Fatalf("wasted %+v, want %+v", a.Wasted, want)
	}
	// tokenServer has no GitHub App, so Mergepace posts no check here.
	if a.EndedPulls != 8 || a.State != statsNoCheck || a.Message != msgStatsNoCheck {
		t.Fatalf("ended %d, state %s", a.EndedPulls, a.State)
	}
	if !slices.Equal(a.MayBeIncomplete, []string{"2026-11-12"}) {
		t.Fatalf("may be incomplete %v", a.MayBeIncomplete)
	}
	if a.Updated == nil || !a.Updated.Equal(statsNow.Add(-10*time.Minute)) {
		t.Fatalf("updated %v", a.Updated)
	}
	if len(a.Agents) != 1 || a.Agents[0].Agent != "builder-a" {
		t.Fatalf("agents: %+v", a.Agents)
	}
	// main failed 1 h after #12: rule 1 holds, linked to Setup.
	if len(a.Suggestions) == 0 || a.Suggestions[0].ID != stats.SuggestMainBreaks || a.Suggestions[0].Action != "open" ||
		a.Suggestions[0].Link != stats.AnchorRequireCheck {
		t.Fatalf("suggestions %+v", a.Suggestions)
	}
}

func TestStatsLeavesOutRepositoriesTheKeyDoesntWorkOn(t *testing.T) {
	t.Parallel()

	f := twoReposTwoDays()
	app := statsPage(t, f)
	ctx := context.WithValue(context.WithValue(context.Background(), callInServer{}, app), scopeKey{}, "acme/app")
	r := httptest.NewRequest(http.MethodGet, "/", nil).WithContext(ctx)
	a, err := app.readStats(r, []string{"acme/app", "acme/web"}, 7)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(a.Repos, []string{"acme/app"}) || slices.Contains(f.asked, "acme/web") {
		t.Fatalf("repos %v, asked %v", a.Repos, f.asked)
	}
	if m := part(a, stats.PartMerge); m.Seconds != 0 {
		t.Fatalf("acme/web's numbers counted: %+v", m)
	}
}

func getStats(t *testing.T, url, token string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, url, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func statsAPI(t *testing.T, f *fakeStats) (*Server, string) {
	t.Helper()
	app, srv := tokenServer(t)
	app.Now = func() time.Time { return statsNow }
	app.APIToken = sharedToken
	app.keepRequire("acme/app", requireEntry{state: "no", at: statsNow})
	if f != nil {
		app.Usage = f
	}
	return app, srv.URL + "/api/v1/stats"
}

func TestStatsAPI(t *testing.T) {
	t.Parallel()

	app, u := statsAPI(t, twoReposTwoDays())
	tok, _, _ := listed(t, app)(app.Tokens.Make("acme/app", "octo", time.Now()))
	code, body := getStats(t, u+"?repo=Acme/App&days=3", tok)
	if code != http.StatusOK {
		t.Fatalf("%d %s", code, body)
	}
	var a statsAnswer
	if err := json.Unmarshal([]byte(body), &a); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(a.Repos, []string{"acme/app"}) || a.Days != 3 || part(a, stats.PartMerge).Seconds != 0 ||
		part(a, stats.PartReviewAgent).Seconds != 4200 {
		t.Fatalf("answer %s", body)
	}
	// One repository: links open its own pages.
	if len(a.Suggestions) == 0 || a.Suggestions[0].Link != "/r/acme/app/setup#require-check" {
		t.Fatalf("suggestions %+v", a.Suggestions)
	}
	for _, key := range []string{`"updated"`, `"parts"`, `"waiting_seconds"`, `"biggest_wait"`, `"wasted"`, `"agents": [`, `"suggestions"`, `"may_be_incomplete"`, `"state"`} {
		if !strings.Contains(body, key) {
			t.Errorf("answer lacks %s: %s", key, body)
		}
	}
	if len(a.Agents) != 1 || a.Agents[0].Agent != "builder-a" {
		t.Fatalf("agents %+v", a.Agents)
	}
	// Days default to 7.
	if code, body := getStats(t, u+"?repo=acme/app", tok); code != http.StatusOK || !strings.Contains(body, `"days": 7`) {
		t.Fatalf("default days: %d %s", code, body)
	}
}

func TestStatsAPIRefusesAKeyForAnotherRepository(t *testing.T) {
	t.Parallel()

	app, u := statsAPI(t, twoReposTwoDays())
	tok, _, _ := listed(t, app)(app.Tokens.Make("acme/app", "octo", time.Now()))
	code, body := getStats(t, u+"?repo=acme/web&days=7", tok)
	if code != http.StatusForbidden || !strings.Contains(body, "works only on acme/app") {
		t.Fatalf("%d %s", code, body)
	}
	if code, _ := getStats(t, u+"?repo=acme/web&days=7", "wrong"); code != http.StatusUnauthorized {
		t.Fatalf("a wrong key: %d", code)
	}
}

func TestStatsAPIBadDays(t *testing.T) {
	t.Parallel()

	_, u := statsAPI(t, twoReposTwoDays())
	for _, d := range []string{"5", "0", "-7", "31", "seven", "7.0"} {
		code, body := getStats(t, u+"?repo=acme/app&days="+d, sharedToken)
		if code != http.StatusUnprocessableEntity || !strings.Contains(body, "must be 3, 7, 14 or 30") {
			t.Errorf("days=%s: %d %s", d, code, body)
		}
	}
	if code, _ := getStats(t, u+"?repo=nope&days=7", sharedToken); code != http.StatusUnprocessableEntity {
		t.Errorf("bad repo: %d", code)
	}
}

func TestStatsAPIWithoutADatabase(t *testing.T) {
	t.Parallel()

	_, u := statsAPI(t, nil)
	code, body := getStats(t, u+"?repo=acme/app&days=7", sharedToken)
	if code != http.StatusServiceUnavailable || !strings.Contains(body, "Whoever runs this server sets DATABASE_URL.") {
		t.Fatalf("%d %s", code, body)
	}
}

// unreachable is a store whose database is set but can't be read yet, as
// the server's usage store answers while it connects.
func unreachable() *fakeStats {
	f := newFakeStats()
	f.err = ErrNoDatabase
	return f
}

func TestStatsAPIDatabaseNotReachable(t *testing.T) {
	t.Parallel()

	_, u := statsAPI(t, unreachable())
	req, err := http.NewRequest(http.MethodGet, u+"?repo=acme/app&days=7", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+sharedToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Retry-After") != "60" ||
		!strings.Contains(string(body), "Try again in a minute.") || strings.Contains(string(body), "DATABASE_URL") {
		t.Fatalf("%d %q %s", resp.StatusCode, resp.Header.Get("Retry-After"), body)
	}
}

func TestStatsStates(t *testing.T) {
	t.Parallel()

	r := httptest.NewRequest(http.MethodGet, "/", nil)
	app := statsPage(t, newFakeStats())
	if a, _ := app.readStats(r, []string{"acme/app"}, 7); a.State != statsNoDataYet || len(a.Suggestions) != 0 {
		t.Fatalf("no data: %+v", a)
	}
	few := newFakeStats()
	few.pulls = []store.StatsPull{{Repo: "acme/app", PR: 1, Opened: statsNow.Add(-2 * time.Hour), Ended: statsNow.Add(-time.Hour), Outcome: stats.OutcomeMerged}}
	app = statsPage(t, few)
	if a := sumStats([]string{"acme/app"}, 7, statsNow, statsRows{pulls: few.pulls}, statsFacts{}); a.State != statsFewDays || a.Message != stats.NotEnoughYet(1) {
		t.Fatalf("few: %+v", a)
	}
	if a := sumStats([]string{"acme/app"}, 7, statsNow, statsRows{pulls: twoReposTwoDays().pulls}, statsFacts{}); a.State != statsReady {
		t.Fatalf("ready: %+v", a)
	}
	if a := sumStats([]string{"acme/app"}, 7, statsNow, statsRows{pulls: few.pulls}, statsFacts{CheckOff: true}); a.State != statsNoCheck {
		t.Fatalf("no check: %+v", a)
	}
	app = statsPage(t, nil)
	if a, err := app.readStats(r, []string{"acme/app"}, 7); a.State != statsNoDatabase || err != ErrNoDatabase {
		t.Fatalf("no database: %+v %v", a, err)
	}
	app = statsPage(t, unreachable())
	if a, err := app.readStats(r, []string{"acme/app"}, 7); a.State != statsFailed || a.Message != msgStatsFailed ||
		a.Days != 7 || a.From == "" || len(a.Repos) != 1 || a.Parts == nil || err == nil {
		t.Fatalf("not reachable: %+v %v", a, err)
	}
}

func TestReportJSONHasStats(t *testing.T) {
	t.Parallel()

	app, srv := tokenServer(t)
	app.Usage = twoReposTwoDays()
	app.mu.Lock()
	app.jobs["r1"] = &job{ID: "r1", Repo: "acme/app", Days: 3, Done: true, Report: &replay.Report{Repo: "acme/app", To: statsNow}}
	app.jobs["r2"] = &job{ID: "r2", Repo: "acme/app", Days: 5, Done: true, Report: &replay.Report{Repo: "acme/app", To: statsNow}}
	app.mu.Unlock()
	get := func(id string) map[string]json.RawMessage {
		resp, err := http.Get(srv.URL + "/replay/" + id + "/json")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]json.RawMessage
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	out := get("r1")
	if string(out["repo"]) != `"acme/app"` {
		t.Fatalf("the report's own fields are kept: %v", out)
	}
	var a statsAnswer
	if err := json.Unmarshal(out["stats"], &a); err != nil {
		t.Fatalf("stats: %v (%s)", err, out["stats"])
	}
	if a.Days != 3 || a.To != "2026-11-13" || part(a, stats.PartReviewAgent).Seconds != 4200 {
		t.Fatalf("stats %+v", a)
	}
	// A period the stats don't offer has none.
	if _, ok := get("r2")["stats"]; ok {
		t.Fatal("stats for a 5-day report")
	}
}

func TestReportJSONStatsDatabaseNotReachable(t *testing.T) {
	t.Parallel()

	app, srv := tokenServer(t)
	app.Usage = unreachable()
	app.mu.Lock()
	app.jobs["r1"] = &job{ID: "r1", Repo: "acme/app", Days: 3, Done: true, Report: &replay.Report{Repo: "acme/app", To: statsNow}}
	app.mu.Unlock()
	resp, err := http.Get(srv.URL + "/replay/r1/json")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]json.RawMessage
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	var a statsAnswer
	if err := json.Unmarshal(out["stats"], &a); err != nil {
		t.Fatalf("stats: %v (%s)", err, out["stats"])
	}
	if a.State != statsFailed || a.Message != msgStatsFailed || a.Days != 3 || a.To != "2026-11-13" || a.Repos == nil || a.Suggestions == nil {
		t.Fatalf("stats %s", out["stats"])
	}
}

// A repository whose access can't be checked just now is left out (fail
// closed), and the answer says so instead of hiding it without a word
// (#2062).
func TestStatsSaysWhenAccessCantBeChecked(t *testing.T) {
	t.Parallel()

	app := statsPage(t, twoReposTwoDays())
	oauth := fakeOAuth(t)
	t.Cleanup(oauth.Close)
	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/acme/web":
			http.Error(w, "oops", http.StatusBadGateway)
			return
		case "/repos/acme/hidden":
			// Signed in, but no access: GitHub answers not found.
			http.NotFound(w, r)
			return
		}
		oauth.Config.Handler.ServeHTTP(w, r)
	}))
	t.Cleanup(gh.Close)
	site := httptest.NewUnstartedServer(nil)
	a, err := auth.New(auth.Config{ClientID: "cid", ClientSecret: "sec", PublicURL: "http://" + site.Listener.Addr().String(),
		GitHubURL: gh.URL, APIURL: gh.URL, HTTP: gh.Client()})
	if err != nil {
		t.Fatal(err)
	}
	app.App, app.Auth = nil, a
	mountApp(t, site, app)
	site.Start()
	t.Cleanup(site.Close)
	c, _ := signIn(t, site, "good")
	r := asSignedIn(t, site, c)

	got, err := app.readStats(r, []string{"acme/app", "acme/web"}, 7)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.Repos, []string{"acme/app"}) || got.AccessMessage != msgStatsAccessUnchecked {
		t.Fatalf("repos %v, access message %q; want acme/web left out, and said", got.Repos, got.AccessMessage)
	}
	// One the person can't open is left out without a word, as before.
	got, err = app.readStats(r, []string{"acme/app", "other/secret"}, 7)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.Repos, []string{"acme/app"}) || got.AccessMessage != "" {
		t.Fatalf("repos %v, access message %q; want other/secret left out quietly", got.Repos, got.AccessMessage)
	}
	// Signed in, with one repository hidden by the code host (and a
	// duplicate in other casing): the person's own list is kept, the
	// hidden one is left out without a word.
	repos, unchecked := app.seeableRepos(r, []string{"acme/app", "ACME/APP", "acme/hidden"})
	if !slices.Equal(repos, []string{"acme/app"}) || unchecked {
		t.Fatalf("seeable %v (unchecked %v), want only acme/app", repos, unchecked)
	}
}

func TestStatsEachRepositoryFromOneRead(t *testing.T) {
	t.Parallel()

	app := statsPage(t, twoReposTwoDays())
	ctx := context.Background()
	each, err := app.readSeeableStatsEach(ctx, nil, []string{"ACME/app", "acme/web"}, 7, statsNow)
	if err != nil || len(each) != 2 {
		t.Fatalf("%d answers, %v", len(each), err)
	}
	// Each answer is the one repository's, as if read alone.
	for i, repo := range []string{"ACME/app", "acme/web"} {
		alone, err := app.readSeeableStats(ctx, []string{repo}, 7, statsNow)
		if err != nil {
			t.Fatal(err)
		}
		got, _ := json.Marshal(each[i])
		want, _ := json.Marshal(alone)
		if string(got) != string(want) {
			t.Errorf("%s:\n got %s\nwant %s", repo, got, want)
		}
	}
	// The order rule's fields stay out of the answer.
	if len(each[0].Suggestions) == 0 || each[0].Suggestions[0].TimeInvolved != time.Hour {
		t.Fatalf("suggestions %+v", each[0].Suggestions)
	}
	if b, _ := json.Marshal(each[0].Suggestions[0]); strings.Contains(string(b), "TimeInvolved") || strings.Contains(string(b), "Count") {
		t.Errorf("answer shows the order fields: %s", b)
	}

	none := statsPage(t, nil)
	none.Usage = nil
	if each, err := none.readSeeableStatsEach(ctx, nil, []string{"acme/app"}, 7, statsNow); err != ErrNoDatabase || each[0].State != statsNoDatabase {
		t.Errorf("without a database: %v %+v", err, each)
	}
}

// A reviewer launcher held because its reviewers' approvals can't count
// (heldReviewers) isn't a working reviewer launcher for the stats advice;
// another reviewer launcher is (#2197).
func TestStatsFactsSkipHeldReviewer(t *testing.T) {
	t.Parallel()
	app, _ := tokenServer(t)
	db := &fakeLaunchers{saved: map[string]launcher.Launcher{
		"rev": {ID: "rev", Repo: "acme/app", Kind: "webhook", Role: launcher.RoleReviewer},
	}}
	app.Launch.Store = db
	now := time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)
	app.Now = func() time.Time { return now }
	app.sameAccount.mu.Lock()
	app.sameAccount.init()
	app.sameAccount.reads.Put("acme/app", sameAccountRead{held: map[string]dispatch.CantApprove{"rev": dispatch.CantApproveSameAccount}, keys: app.reviewKeysMark("acme/app"), at: now})
	app.sameAccount.mu.Unlock()
	if f := app.statsFacts(context.Background(), []string{"acme/app"}); f.ReviewerLauncherWorks {
		t.Fatal("the only reviewer launcher is held, yet counts as working")
	}
	db.mu.Lock()
	db.saved["rev2"] = launcher.Launcher{ID: "rev2", Repo: "acme/app", Kind: "webhook", Role: launcher.RoleReviewer}
	db.mu.Unlock()
	if f := app.statsFacts(context.Background(), []string{"acme/app"}); !f.ReviewerLauncherWorks {
		t.Fatal("another reviewer launcher doesn't count as working")
	}
}

// The API's agents come from the saved per-agent rows: one row per agent,
// summed over the period, accounts left out, other repositories and days
// outside the period not counted.
func TestStatsAgentsFromSavedRows(t *testing.T) {
	t.Parallel()

	f := twoReposTwoDays()
	var ttm stats.Histogram
	ttm[2] = 2
	f.days = append(f.days,
		store.StatsDay{Repo: "acme/app", Day: day(11), Agent: "builder-b", TasksTaken: 2, TasksGivenBack: 1, PRs: 1, Merged: 1,
			ChangesAsked: 1, Runs: 4, RunsIdle: 1, RunsSilent: 1, TimeToMerge: ttm},
		store.StatsDay{Repo: "acme/app", Day: day(12), Agent: "Builder-B", TasksTaken: 1, PRs: 1, Runs: 1},
		store.StatsDay{Repo: "acme/app", Day: day(12), Agent: "reviewer-a", Reviews: 3, Runs: 2},
		store.StatsDay{Repo: "acme/app", Day: day(12), Agent: "someone", Account: true, PRs: 5},
		store.StatsDay{Repo: "acme/web", Day: day(12), Agent: "builder-b", TasksTaken: 7},
		store.StatsDay{Repo: "acme/app", Day: day(5), Agent: "builder-b", TasksTaken: 9},
	)
	app := statsPage(t, f)
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	a, err := app.readStats(r, []string{"acme/app"}, 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(a.Agents) != 3 {
		t.Fatalf("agents: %+v", a.Agents)
	}
	got := map[string]statsAgent{}
	for _, x := range a.Agents {
		got[strings.ToLower(x.Agent)] = x
	}
	b := got["builder-b"]
	if b.Tasks != 3 || b.GivenBack != 1 || b.PRs != 2 || b.Merged != 1 || b.ChangesAsked != 1 || b.Runs != 5 || b.RunsIdle != 2 {
		t.Errorf("builder-b: %+v", b)
	}
	if b.UsualMergeSeconds <= 0 {
		t.Errorf("builder-b usual merge: %+v", b)
	}
	if rv := got["reviewer-a"]; rv.Reviews != 3 || rv.Runs != 2 {
		t.Errorf("reviewer-a: %+v", rv)
	}
	if _, ok := got["someone"]; ok {
		t.Errorf("an account is not an agent: %+v", a.Agents)
	}

	// Several repositories add up.
	a, err = app.readStats(r, []string{"acme/app", "acme/web"}, 3)
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range a.Agents {
		if strings.EqualFold(x.Agent, "builder-b") && x.Tasks != 10 {
			t.Errorf("builder-b over both repositories: %+v", x)
		}
	}
}

func TestStatsRunsIdleStopsAtTheEndOfThePeriod(t *testing.T) {
	t.Parallel()

	// The runs come from the agents' saved rows, which are read by the
	// period, so a run after it is not among them.
	_, to := statsPeriod(3, statsNow)
	rows := statsRows{agents: []store.StatsDay{
		{Repo: "acme/app", Day: to, Agent: "builder-a", Runs: 2, RunsIdle: 1},
		{Repo: "acme/app", Day: to, Agent: "someone", Account: true, Runs: 5, RunsIdle: 5},
	}}
	a := sumStats([]string{"acme/app"}, 3, to.Add(time.Hour), rows, statsFacts{})
	if a.Wasted.RunsIdle != 1 || a.Wasted.Runs != 2 {
		t.Fatalf("idle %d of %d runs, want 1 of 2: accounts don't count", a.Wasted.RunsIdle, a.Wasted.Runs)
	}
}

// The API and the Report give one number for one period: runs that checked
// in and did nothing, plus starts that never checked in.
func TestStatsRunsIdleIsTheReportsCount(t *testing.T) {
	t.Parallel()

	_, to := statsPeriod(3, statsNow)
	rows := statsRows{agents: []store.StatsDay{
		{Repo: "acme/app", Day: to, Agent: "builder-a", Runs: 4, RunsIdle: 1, RunsSilent: 1},
		{Repo: "acme/web", Day: to, Agent: "builder-b", Runs: 2},
	}}
	a := sumStats([]string{"acme/app", "acme/web"}, 3, to.Add(time.Hour), rows, statsFacts{})
	idle, runs := idleRunsIn(rows.agents)
	if idle != 2 || runs != 6 || a.Wasted.RunsIdle != idle || a.Wasted.Runs != runs {
		t.Fatalf("API %d of %d, Report %d of %d, want 2 of 6 in both", a.Wasted.RunsIdle, a.Wasted.Runs, idle, runs)
	}
}

func TestMainRedShareCountsTodayUpToNow(t *testing.T) {
	t.Parallel()

	from, to := statsPeriod(1, statsNow) // today only
	// 3 hours red; it is 15:00, so 3 of the 15 hours so far, not 3 of 24.
	if got := mainRedShare(3*3600, from, to, statsNow); got != 0.2 {
		t.Fatalf("share = %v, want 0.2", got)
	}
	// A period that ended before now counts whole days.
	if got := mainRedShare(12*3600, from, to, to.AddDate(0, 0, 3)); got != 0.5 {
		t.Fatalf("share = %v, want 0.5", got)
	}
}

func TestStatsWastedTotalsAndFirstDay(t *testing.T) {
	t.Parallel()

	f := twoReposTwoDays()
	f.days[0].MainRedSecondsAfterMerge = 5400
	app := statsPage(t, f)
	r := httptest.NewRequest("GET", "/", nil)
	a, err := app.readSeeableStats(r.Context(), []string{"acme/app", "acme/web"}, 7, statsNow)
	if err != nil {
		t.Fatal(err)
	}
	w := a.Wasted
	if w.TasksTaken != 3 || w.TasksNoPR != 2 || w.MainRedAfterMergeSeconds != 5400 {
		t.Fatalf("wasted %+v, want 3 tasks taken, 2 without a pull request, main red 5400 s", w)
	}
	if a.FirstDay != "" {
		t.Fatalf("first_day %q with enough pull requests, want none", a.FirstDay)
	}
	// Too few pull requests: the first day with numbers is given.
	rows := statsRows{days: f.days[:5], pulls: f.pulls[:2]} // not the row before the period
	a2 := sumStats([]string{"acme/app", "acme/web"}, 7, statsNow, rows, statsFacts{})
	if a2.State != statsFewDays || a2.FirstDay != "2026-11-11" {
		t.Fatalf("state %s, first_day %q; want few_days from 2026-11-11", a2.State, a2.FirstDay)
	}
}

func TestStatsUsesTheStoredRepositoryName(t *testing.T) {
	t.Parallel()

	app := statsPage(t, twoReposTwoDays())
	a, err := app.readSeeableStats(httptest.NewRequest("GET", "/", nil).Context(), []string{"ACME/App"}, 7, statsNow)
	if err != nil || !slices.Equal(a.Repos, []string{"acme/app"}) {
		t.Fatalf("repos %v, err %v; want the stored acme/app", a.Repos, err)
	}
	for _, sg := range a.Suggestions {
		if strings.Contains(sg.Link, "ACME") {
			t.Fatalf("link %q echoes the caller's casing", sg.Link)
		}
	}
}

func TestStatsPaceSuggestionLinksToHandout(t *testing.T) {
	t.Parallel()

	sg := advice(stats.Suggestion{ID: "x", Anchor: stats.AnchorPace, Sentence: "s"}, []string{"acme/app"})
	if sg.Link != "/r/acme/app/agents?open=atonce" {
		t.Fatalf("link %q, want /r/acme/app/agents?open=atonce", sg.Link)
	}
}

// A file pattern in 3 or more reviews' blocking findings in 14 days is a
// suggestion on the Report, linking to what agents are told (#868); it is
// known for one repository only, and nothing is suggested without it.
func TestStatsRepeatedFindings(t *testing.T) {
	t.Parallel()
	app, _ := tokenServer(t)
	fake := &findingsFake{fakeLaunchers: &fakeLaunchers{saved: map[string]launcher.Launcher{}}}
	app.Launch.Store = fake
	app.Now = func() time.Time { return statsNow }
	fake.addReviews("acme/app", "internal/web/*.go", 1, 4, statsNow.Add(-time.Hour))
	fake.addReviews("acme/app", "docs/*.md", 10, 2, statsNow.Add(-time.Hour))
	ctx := context.Background()
	f := app.statsFacts(ctx, []string{"acme/app"})
	if len(f.RepeatedFindings) != 1 || f.RepeatedFindings[0].Pattern != "internal/web/*.go" || f.RepeatedFindings[0].Reviews != 4 || len(f.RepeatedFindings[0].PRs) != 4 {
		t.Fatalf("facts %+v", f.RepeatedFindings)
	}
	if g := app.statsFacts(ctx, []string{"acme/app", "acme/other"}); g.RepeatedFindings != nil {
		t.Errorf("several repositories got %+v", g.RepeatedFindings)
	}
	find := func(a statsAnswer) *statsAdvice {
		for i := range a.Suggestions {
			if a.Suggestions[i].ID == stats.SuggestRepeatedFindings {
				return &a.Suggestions[i]
			}
		}
		return nil
	}
	a := sumStats([]string{"acme/app"}, 7, statsNow, statsRows{pulls: twoReposTwoDays().pulls}, f)
	sg := find(a)
	if sg == nil {
		t.Fatalf("no repeated findings suggestion: %+v", a.Suggestions)
	}
	// It leads to the same panel as Today's Make a rule (#1550): the files
	// filled in and the pull requests linked.
	want := repoPath("acme/app") + "/knowledge?open=addrule&" + knowledge.ReviewsQuery(knowledge.FromReviews{Files: "internal/web/*.go", Pulls: f.RepeatedFindings[0].PRs}).Encode()
	if sg.Sentence != "Reviewers asked for the same fix 4 times: make it one of the house rules." || sg.Link != want || sg.Kind != string(stats.KindAsk) {
		t.Errorf("suggestion %+v, want link %s", sg, want)
	}
	if o := app.orgSuggestionOf("acme/app", a, *sg); o.Href != want || o.Link != "Open Knowledge: add a house rule" {
		t.Errorf("the Report's row links %q (%q), want %s", o.Href, o.Link, want)
	}
	if find(sumStats([]string{"acme/app"}, 7, statsNow, statsRows{pulls: twoReposTwoDays().pulls}, statsFacts{})) != nil {
		t.Error("suggested without repeated findings")
	}
}

// The blocker is followed to where the wait ends (#5652): a closed one is
// marked gone, and roots are asked for one repository only.
func TestStatsBlockerRoots(t *testing.T) {
	t.Parallel()
	rows := []store.StatsBlocker{{Repo: "acme/app", Blocker: "#4134", WaitedSeconds: 3600}, {Repo: "acme/app", Blocker: "pr:7", WaitedSeconds: 60}}
	tasks := []store.StatsTask{{Repo: "acme/app", Task: "#1", Blockers: []string{"#4134"}}}
	var asked map[string][]string
	roots := func(w map[string][]string) map[string]route.BlockerRoot {
		asked = w
		return map[string]route.BlockerRoot{"#4134": {Ref: "#5577", NotTask: true}}
	}
	got := blockers(rows, tasks, nil, false, roots)
	if len(got) != 2 || got[0].Root != "#5577" || !got[0].NotTask || got[1].Root != "" {
		t.Fatalf("got %+v", got)
	}
	if _, ok := asked["pr:7"]; ok || len(asked["#4134"]) != 1 {
		t.Errorf("asked %v: pull requests aren't followed", asked)
	}
	gone := blockers(rows, tasks, nil, false, func(map[string][]string) map[string]route.BlockerRoot {
		return map[string]route.BlockerRoot{"#4134": {Gone: true}}
	})
	if !gone[0].Gone {
		t.Errorf("got %+v, want gone", gone[0])
	}
	if several := blockers(rows, tasks, nil, true, roots); several[0].Root != "" {
		t.Errorf("several repositories got %+v", several[0])
	}
}

// A person's pull request has no stored row, so its end is known only from
// the open list: known not to be open, it isn't the thing to merge first.
func TestStatsPersonsMergedBlockerIsGone(t *testing.T) {
	t.Parallel()
	rows := []store.StatsBlocker{{Repo: "Acme/App", Blocker: "pr:278", WaitedSeconds: 3600}, {Repo: "acme/app", Blocker: "pr:9", WaitedSeconds: 60}, {Repo: "acme/app", Blocker: "#5", WaitedSeconds: 60}}
	for name, tc := range map[string]struct {
		f    reportFacts
		gone int
	}{"open list known": {reportFacts{PullsKnown: true, OpenPulls: []int{9}}, 1}, "not known": {reportFacts{}, 0}} {
		got := blockers(rows, nil, endedPulls(nil, rows, tc.f.pullEnded), false, nil)
		n := 0
		for _, b := range got {
			if b.Gone {
				n++
			}
		}
		if n != tc.gone || got[0].Gone != (tc.gone == 1) {
			t.Errorf("%s: %+v, want %d gone", name, got, tc.gone)
		}
	}
}

// The Report asked to merge a pull request that had merged days before
// (#477): one that merged or closed is never the thing to do first.
func TestStatsMergedBlockerIsNotSuggested(t *testing.T) {
	t.Parallel()
	for outcome, want := range map[string]bool{stats.OutcomeMerged: false, stats.OutcomeClosed: false, stats.OutcomeOpen: true, "": true} {
		rows := statsRows{pulls: slices.Clone(twoReposTwoDays().pulls), blockers: []store.StatsBlocker{{Repo: "Acme/App", Blocker: "pr:278", WaitedSeconds: 864000}}}
		for _, task := range []string{"#1", "#2", "#3"} {
			rows.tasks = append(rows.tasks, store.StatsTask{Repo: "acme/app", Task: task, Blockers: []string{"pr:278"}})
		}
		if outcome != "" {
			rows.pulls = append(rows.pulls, store.StatsPull{Repo: "acme/app", PR: 278, Outcome: outcome})
		}
		got := false
		for _, sg := range sumStats([]string{"acme/app"}, 7, statsNow, rows, statsFacts{}).Suggestions {
			got = got || strings.Contains(sg.Sentence, "#278")
		}
		if got != want {
			t.Errorf("outcome %q: suggested %v, want %v", outcome, got, want)
		}
	}
}

// flowRuleIDs are the ids of the flow rules the saved flow facts feed.
func flowRuleIDs(a statsAnswer) []string {
	var ids []string
	for _, sg := range a.Suggestions {
		if sg.ID == stats.SuggestFolderQueue || sg.ID == stats.SuggestRunnerWait {
			ids = append(ids, sg.ID)
		}
	}
	return ids
}

func TestStatsFlowRulesFromSavedFlowFacts(t *testing.T) {
	t.Parallel()
	slow := func(d time.Time) stats.FlowDay {
		return stats.FlowDay{Repo: "acme/app", Date: d, FolderWaits: 6, FolderWaitSeconds: 6 * 3600, FolderWaitLongest: 7200,
			Folders: map[string]int{"internal/web": 6}, TestRunsQueued: 6, QueuedSeconds: 6 * 1800, QueuedLongest: 3000}
	}
	var last *Server
	read := func(t *testing.T, f *fakeStats) statsAnswer {
		t.Helper()
		if last != nil {
			settleBackground(t, last) // a refresh behind the last read still holds the fake
		}
		last = statsPage(t, f)
		a, err := last.readStats(httptest.NewRequest(http.MethodGet, "/", nil), []string{"acme/app"}, 3)
		if err != nil {
			t.Fatal(err)
		}
		return a
	}

	f := twoReposTwoDays()
	f.flow = []stats.FlowDay{slow(day(11)), slow(day(12))}
	if got := flowRuleIDs(read(t, f)); !slices.Equal(got, []string{stats.SuggestFolderQueue, stats.SuggestRunnerWait}) &&
		!slices.Equal(got, []string{stats.SuggestRunnerWait, stats.SuggestFolderQueue}) {
		t.Fatalf("saved waits over the thresholds show both rules, got %v", got)
	}

	// Days outside the period aren't counted: 6 + 6 would pass, 6 alone doesn't (rule 21 needs 5 waits: use one day each).
	f = twoReposTwoDays()
	out := slow(day(10)) // the period starts on the 11th
	out.FolderWaits, out.TestRunsQueued = 40, 40
	f.flow = []stats.FlowDay{out}
	if got := flowRuleIDs(read(t, f)); len(got) != 0 {
		t.Fatalf("a day before the period shows %v", got)
	}

	// Under the thresholds, no rule.
	f = twoReposTwoDays()
	quick := slow(day(11))
	quick.FolderWaitSeconds, quick.QueuedSeconds = 60, 60
	f.flow = []stats.FlowDay{quick}
	if got := flowRuleIDs(read(t, f)); len(got) != 0 {
		t.Fatalf("short waits show %v", got)
	}

	// No rows, or rows that can't be read: no flow rule and no error.
	f = twoReposTwoDays()
	if got := flowRuleIDs(read(t, f)); len(got) != 0 {
		t.Fatalf("no rows show %v", got)
	}
	settleBackground(t, last)
	f.flow, f.flowErr = []stats.FlowDay{slow(day(11))}, errors.New("database gone")
	a := read(t, f)
	if got := flowRuleIDs(a); len(got) != 0 || a.State == statsFailed {
		t.Fatalf("unreadable flow rows: rules %v, state %s", got, a.State)
	}
}

// All repositories' and Team's numbers never wait for the code host: what it
// knows comes from the Report's saved facts, read behind the page. With that
// read held, both answer; an API call reads the facts now.
func TestStatsOnAPageDoNotWaitForTheCodeHost(t *testing.T) {
	t.Parallel()

	app, reads := orgSite(t)
	app.Now = func() time.Time { return statsNow }
	app.Router.Now = app.Now
	app.Router.MergedPulls = func(context.Context, string, time.Time, time.Time) ([]stats.Pull, error) { return nil, nil }
	app.Usage = twoReposTwoDays()
	app.KeepPageSnaps(&MemoryPageSnaps{})
	release := make(chan struct{})
	app.readReportFactsFn = func(context.Context, string) (reportFacts, bool) {
		<-release
		return reportFacts{}, false
	}
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	repos := []string{"acme/app", "acme/web"}
	for _, repo := range repos { // a repository's ID is kept for an hour
		app.CurrentRepoID(r.Context(), repo)
	}
	reads.Store(0)
	if each, err := app.readSeeableStatsEach(r.Context(), r, repos, 7, statsNow); err != nil || !stats.EnoughData(each[0].EndedPulls) {
		t.Fatalf("%+v, %v", each, err)
	}
	if a, err := app.readStatsAt(r, repos[:1], 7, statsNow); err != nil || !stats.EnoughData(a.EndedPulls) {
		t.Fatalf("%+v, %v", a, err)
	}
	if n := reads.Load(); n != 0 {
		t.Errorf("the page read the code host %d times", n)
	}
	close(release)
	app.WaitReportReads()

	api := r.WithContext(context.WithValue(r.Context(), callInServer{}, app))
	if _, err := app.readStatsAt(api, repos[:1], 7, statsNow); err != nil {
		t.Fatal(err)
	}
	if reads.Load() == 0 {
		t.Error("the API answered from saved facts")
	}
}
