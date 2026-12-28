package web

import (
	"context"
	"html"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/digest"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/replay"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/testdb"
)

// reportSnapSite is acme/app's Report over 7 days with usage rows, a saved
// store and a read of the git-host facts that waits for release.
func reportSnapSite(t *testing.T, st PageSnapStore, read func(ctx context.Context, repo string) (reportFacts, bool)) (string, *Server) {
	t.Helper()
	base, app := reportSite(t, readyJob(&replay.Report{DefaultBranch: "main"}))
	app.Now = func() time.Time { return statsNow }
	app.Usage = usageRows()
	app.KeepPageSnaps(st)
	app.readReportFactsFn = read
	return base, app
}

// With saved facts and a git host that doesn't answer, the Report answers
// at once with the saved numbers and their age.
func TestReportShowsSavedFactsWhileTheGitHostIsSlow(t *testing.T) {
	t.Parallel()

	st := &MemoryPageSnaps{}
	data, err := encodeReportFacts(reportFacts{Roots: map[string]route.BlockerRoot{}, MergeLimit: 2, MergeCI: 12})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SavePageSnap(context.Background(), "acme/app", "report", data, statsNow.Add(-15*time.Minute)); err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	base, app := reportSnapSite(t, st, func(ctx context.Context, repo string) (reportFacts, bool) {
		select {
		case <-release:
		case <-ctx.Done():
		}
		return reportFacts{}, false
	})
	_, body := getReport(t, noFollow(), base+"/r/acme/app/report?days=7")
	body = html.UnescapeString(body)
	if !strings.Contains(body, "are from 15 minutes ago · updating.") {
		t.Errorf("the Report doesn't say how old the saved facts are:\n%s", body)
	}
	if !strings.Contains(body, `id="numbers"`) {
		t.Errorf("the Report has no numbers while the git host is slow")
	}
	close(release)
	app.WaitReportReads()
}

// A copy with nothing saved doesn't wait for the git host either: the facts
// are empty until the read behind the visit ends.
func TestReportFirstVisitDoesNotWaitForTheGitHost(t *testing.T) {
	t.Parallel()

	release := make(chan struct{})
	base, app := reportSnapSite(t, &MemoryPageSnaps{}, func(ctx context.Context, repo string) (reportFacts, bool) {
		select {
		case <-release:
		case <-ctx.Done():
		}
		return reportFacts{}, false
	})
	_, body := getReport(t, noFollow(), base+"/r/acme/app/report?days=7")
	if !strings.Contains(body, `id="numbers"`) {
		t.Errorf("the first visit has no numbers:\n%s", body)
	}
	close(release)
	app.WaitReportReads()
}

// A read that went through is saved for the next copy; one the router
// couldn't answer is not, so it never replaces good facts.
func TestReportFactsSavedOnlyWhenRead(t *testing.T) {
	t.Parallel()

	st := &MemoryPageSnaps{}
	_, app := reportSnapSite(t, st, func(context.Context, string) (reportFacts, bool) {
		return reportFacts{Roots: map[string]route.BlockerRoot{"#9": {Ref: "#10"}}, MergeLimit: 3}, false
	})
	app.reportFactsFor(nil, "acme/app")
	app.WaitReportReads()
	data, _, found, _ := st.PageSnap(context.Background(), "acme/app", "report")
	if !found {
		t.Fatal("a read that went through wasn't saved")
	}
	d, err := decodeReportFacts(data)
	if err != nil || d.Roots["#9"].Ref != "#10" || d.MergeLimit != 3 {
		t.Errorf("saved %+v, %v", d, err)
	}

	st2 := &MemoryPageSnaps{}
	_, app2 := reportSnapSite(t, st2, func(context.Context, string) (reportFacts, bool) { return reportFacts{}, false })
	app2.reportFactsFor(nil, "acme/app")
	app2.WaitReportReads()
	if _, _, found, _ := st2.PageSnap(context.Background(), "acme/app", "report"); found {
		t.Error("a read the router couldn't answer was saved")
	}
}

// Saved roots answer only the blockers asked for, and none the read didn't
// know (those stay as they are).
func TestReportFactsRootsFor(t *testing.T) {
	t.Parallel()

	f := &reportFacts{Roots: map[string]route.BlockerRoot{"#1": {Ref: "#2"}, "#3": {Gone: true}}}
	got := f.rootsFor(map[string][]string{"#1": nil, "#9": nil})
	if len(got) != 1 || got["#1"].Ref != "#2" {
		t.Errorf("roots %+v", got)
	}
	if got := (&reportFacts{}).rootsFor(map[string][]string{"#1": nil}); len(got) != 0 {
		t.Errorf("empty facts answered %+v", got)
	}
}

// Actions decide from fresh data: the stats the API and the suggestions'
// Apply read still ask the router (statsFacts with no saved facts).
func TestStatsFactsLiveWithoutSavedFacts(t *testing.T) {
	t.Parallel()

	_, app := reportSnapSite(t, &MemoryPageSnaps{}, nil)
	live := app.statsFacts(context.Background(), []string{"acme/app"})
	if live.BlockerRoots == nil {
		t.Error("statsFacts no longer reads the blocker roots from the router")
	}
	saved := app.statsFactsOf(context.Background(), []string{"acme/app"}, &reportFacts{MergeLimit: 4, MergeCI: 9})
	if saved.MergeLimit != 4 || saved.MergeCIMinutes != 9 {
		t.Errorf("saved facts not used: %+v", saved)
	}
}

// The Report's open-tasks and empty-starts advice comes from saved data: the
// saved facts (open tasks) and the saved events (starts that found no task).
// The git host never answers here, and the Report still shows both as text,
// with no button.
func TestReportShowsOpenTasksAndEmptyStartsAdviceFromSavedData(t *testing.T) {
	t.Parallel()

	var tasks []stats.FlowTask
	for _, n := range []string{"#1", "#2", "#3", "#4", "#5"} {
		tasks = append(tasks, stats.FlowTask{Ref: n, Title: "Split file " + n, Paths: []string{"internal/web/f" + n[1:] + ".go"}, AgentRuns: 1})
	}
	st := &MemoryPageSnaps{}
	data, err := encodeReportFacts(reportFacts{Roots: map[string]route.BlockerRoot{}, OpenTasks: tasks})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SavePageSnap(context.Background(), "acme/app", "report", data, statsNow.Add(-2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	base, app := reportSnapSite(t, st, func(ctx context.Context, repo string) (reportFacts, bool) {
		select {
		case <-release:
		case <-ctx.Done():
		}
		return reportFacts{}, false
	})
	prevented := &fakePrevented{fakeReportUsage: usageRows()}
	for range 25 {
		prevented.evs = append(prevented.evs, preventedEvent(time.Hour, events.StartEmpty, "", "rule=merge why=no_free_task"))
	}
	app.Usage = prevented

	_, body := getReport(t, noFollow(), base+"/r/acme/app/report?days=7")
	body = html.UnescapeString(body)
	for _, want := range []string{
		"5 tasks are file splits in internal/web",
		"25 starts to merge a ready pull request found nothing to do",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the Report lacks %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "Make one task") {
		t.Errorf("the Report offers a button for the new task:\n%s", body)
	}
	close(release)
	app.WaitReportReads()
}

// Rule 26's advice is plain text, not "not available": nothing is missing.
func TestOpenTasksAdviceIsTextOnly(t *testing.T) {
	t.Parallel()

	_, app := reportSnapSite(t, &MemoryPageSnaps{}, nil)
	o := app.orgSuggestionOf("acme/app", statsAnswer{}, statsAdvice{ID: stats.SuggestOneFileTasks, Sentence: "5 tasks.", Action: string(stats.ActionMakeTask)})
	if o.Unavailable || o.Href != "" || o.Link != "" || o.Label != "Tasks" {
		t.Errorf("suggestion %+v", o)
	}
}

// statsFacts says the check is required only from saved answers, for one
// repository or several, and never asks the git host.
func TestStatsFactsRequiredFromSavedAnswers(t *testing.T) {
	t.Parallel()

	_, app := reportSnapSite(t, &MemoryPageSnaps{}, nil)
	ctx := context.Background()
	now := time.Now()
	app.keepRequire("acme/app", requireEntry{state: "yes", at: now, until: now.Add(time.Hour)})
	app.keepRequire("acme/two", requireEntry{state: "yes", at: now, until: now.Add(time.Hour)})
	app.keepRequire("acme/off", requireEntry{state: "no", at: now, until: now.Add(time.Hour)})
	for name, c := range map[string]struct {
		repos          []string
		saved          *reportFacts
		required, unkn bool
	}{
		"required":               {[]string{"acme/app"}, nil, true, false},
		"not required":           {[]string{"acme/off"}, nil, false, false},
		"unknown":                {[]string{"acme/none"}, nil, false, true},
		"all required":           {[]string{"acme/app", "acme/two"}, nil, true, false},
		"one not required":       {[]string{"acme/app", "acme/off"}, nil, false, false},
		"one unknown":            {[]string{"acme/app", "acme/none"}, nil, false, true},
		"unknown but one is off": {[]string{"acme/none", "acme/off"}, nil, false, false},
		"saved facts stand in":   {[]string{"acme/none"}, &reportFacts{Require: "yes"}, true, false},
	} {
		f := app.statsFactsOf(ctx, c.repos, c.saved)
		if f.Required != c.required || f.RequireUnknown != c.unkn {
			t.Errorf("%s: required=%v unknown=%v, want %v %v", name, f.Required, f.RequireUnknown, c.required, c.unkn)
		}
	}
}

// readCounter counts the reads of the stored rows, by name, and holds those
// of the pull requests while hold is set.
type readCounter struct {
	*fakePrevented
	mu   sync.Mutex
	n    map[string]int
	hold chan struct{}
}

func (c *readCounter) note(name string) {
	c.mu.Lock()
	c.n[name]++
	hold := c.hold
	c.mu.Unlock()
	if hold != nil && name == "pulls" {
		<-hold
	}
}

func (c *readCounter) holdReads() (release func()) {
	hold := make(chan struct{})
	c.mu.Lock()
	c.hold = hold
	c.mu.Unlock()
	return func() {
		c.mu.Lock()
		c.hold = nil
		c.mu.Unlock()
		close(hold)
	}
}

func (c *readCounter) StatsDays(ctx context.Context, repos []string, from, to time.Time) ([]store.StatsDay, error) {
	c.note("days")
	return c.fakePrevented.StatsDays(ctx, repos, from, to)
}

func (c *readCounter) StatsAgentDays(ctx context.Context, repos []string, from, to time.Time) ([]store.StatsDay, error) {
	c.note("agents")
	return c.fakePrevented.StatsAgentDays(ctx, repos, from, to)
}

func (c *readCounter) StatsPulls(ctx context.Context, repos []string, from, to time.Time) ([]store.StatsPull, error) {
	c.note("pulls")
	return c.fakePrevented.StatsPulls(ctx, repos, from, to)
}

func (c *readCounter) StatsTasks(ctx context.Context, repos []string, from, to time.Time) ([]store.StatsTask, error) {
	c.note("tasks")
	return c.fakePrevented.StatsTasks(ctx, repos, from, to)
}

func (c *readCounter) StatsFiles(ctx context.Context, repos []string, from, to time.Time) ([]store.StatsFile, error) {
	c.note("files")
	return c.fakePrevented.StatsFiles(ctx, repos, from, to)
}

func (c *readCounter) StatsBlockers(ctx context.Context, repos []string, from, to time.Time) ([]store.StatsBlocker, error) {
	c.note("blockers")
	return c.fakePrevented.StatsBlockers(ctx, repos, from, to)
}

func (c *readCounter) StatsBreaks(ctx context.Context, repos []string, from, to time.Time) ([]store.StatsBreak, error) {
	c.note("breaks")
	return c.fakePrevented.StatsBreaks(ctx, repos, from, to)
}

func (c *readCounter) StatsRuns(ctx context.Context, repos []string, since time.Time) ([]store.StatsRun, error) {
	c.note("runs")
	return c.fakePrevented.StatsRuns(ctx, repos, since)
}

func (c *readCounter) FlowFactDays(ctx context.Context, repos []string, from, to time.Time) ([]stats.FlowDay, error) {
	c.note("flow")
	return c.fakePrevented.FlowFactDays(ctx, repos, from, to)
}

func (c *readCounter) PreventedCounts(ctx context.Context, repo string, from, to time.Time) ([]stats.PreventedGroup, error) {
	c.note("prevented")
	return c.fakePrevented.PreventedCounts(ctx, repo, from, to)
}

// numbersSite is reportSnapSite with its reads counted, the repository's ID
// and settings known (so its finished numbers are kept), and saved facts that
// advise about five open tasks.
func numbersSite(t *testing.T) (string, *Server, *readCounter) {
	t.Helper()
	var tasks []stats.FlowTask
	for _, n := range []string{"1", "2", "3", "4", "5"} {
		tasks = append(tasks, stats.FlowTask{Ref: "#" + n, Title: "Split file " + n, Paths: []string{"internal/web/f" + n + ".go"}, AgentRuns: 1})
	}
	base, app := reportSnapSite(t, &MemoryPageSnaps{}, nil)
	reportSnap.save(app, "acme/app", reportFacts{Roots: map[string]route.BlockerRoot{}, OpenTasks: tasks}, false, statsNow)
	c := &readCounter{fakePrevented: &fakePrevented{fakeReportUsage: usageRows()}, n: map[string]int{}}
	app.Usage = c
	app.RepoIDs = &github.RepoIDs{Fetch: func(context.Context, string, string) (string, error) { return "7", nil }, Now: func() time.Time { return statsNow }}
	if _, err := app.RepoIDs.Current(t.Context(), "acme/app"); err != nil {
		t.Fatal(err)
	}
	return base, app, c
}

// One visit reads each kind of stored row once, over the longest period its
// parts need, whatever the period shown: it read them again for this week,
// last week and the days before. The other two reads of the days are the
// red days of the code host's own period and where counting began; the other
// count of what was prevented is of the last day. This week's advice comes from
// the saved facts, as the page's own does.
func TestReportVisitReadsTheRowsOnce(t *testing.T) {
	t.Parallel()
	for _, days := range []int{7, 30} {
		_, app, c := numbersSite(t)
		app.jobs["rj"].Days = days
		b := reportBodyOf(app, httptest.NewRequest(http.MethodGet, "/", nil), "acme/app", days, false, reportKeptNow)
		want := map[string]int{"days": 3, "agents": 1, "pulls": 1, "tasks": 1, "files": 1, "blockers": 1, "breaks": 1, "runs": 1, "flow": 1, "prevented": 2}
		if !maps.Equal(c.n, want) {
			t.Errorf("%d days: reads %v, want %v", days, c.n, want)
		}
		if b.Stats == nil || !b.Stats.Counted || b.Stats.Week == nil {
			t.Fatalf("%d days: no numbers: %+v", days, b.Stats)
		}
		if !slices.ContainsFunc(b.Stats.Week.Suggestions, func(s digest.WeekSuggestion) bool {
			return strings.Contains(s.Sentence, "file splits in internal/web")
		}) {
			t.Errorf("%d days: this week's advice isn't from the saved facts: %+v", days, b.Stats.Week.Suggestions)
		}
	}
}

// A visit while the numbers take long shows the last finished ones with their
// age, and the page asks for the new ones, which that request waits for.
func TestReportShowsTheLastNumbersWhileNewOnesAreRead(t *testing.T) {
	t.Parallel()
	base, app, c := numbersSite(t)
	var ago atomic.Int64
	app.Now = func() time.Time { return statsNow.Add(time.Duration(ago.Load())) }
	app.frameAfterFn = firedAfter // a wait for a slow read is over at once
	at, first := base+"/r/acme/app/report?days=7", ""
	if _, first = getReport(t, noFollow(), at); strings.Contains(first, "Numbers from") {
		t.Fatalf("a first visit shows old numbers\n%.2000s", mainOf(first))
	}
	settleBackground(t, app)

	ago.Store(int64(5 * time.Minute))
	c.fakeStats.mu.Lock()
	c.pulls = append(slices.Clone(c.pulls), store.StatsPull{Repo: "acme/app", PR: 99, Opened: day(12), Ended: day(12).Add(time.Hour), Outcome: stats.OutcomeMerged})
	c.fakeStats.mu.Unlock()
	merged := func(old time.Duration) (int, string, string) {
		b := reportBodyOf(app, httptest.NewRequest(http.MethodGet, "/", nil), "acme/app", 7, false, old)
		return b.Stats.Merged, b.Older, b.Again
	}
	release := c.holdReads()
	n, older, again := merged(reportKeptOldest)
	if n != 4 || older != "Numbers from 5 minutes ago · updating" || again != "load" {
		t.Errorf("while new ones are read: %d merged, %q, again %q; want the last 4 with their age, and to ask again", n, older, again)
	}
	release()
	if n, older, _ := merged(reportKeptNow); n != 5 || older != "" {
		t.Errorf("the page's next request: %d merged, %q; want the new 5", n, older)
	}
	settleBackground(t, app)
}

// The kept numbers are only for the same repository, settings and view of the
// usage; nothing is kept for one whose identity isn't known.
func TestReportKeptNumbersKey(t *testing.T) {
	t.Parallel()
	_, app, _ := numbersSite(t)
	key := func(usage bool) numbersKey {
		t.Helper()
		k, ok := numbersKeyOf(t.Context(), app, "acme/app", 7, usage)
		if !ok {
			t.Fatal("no key")
		}
		return k
	}
	was := key(true)
	if key(true) != was || key(false) == was {
		t.Error("the key must be the same for the same view, and another for who may not see the usage")
	}
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) {
		st.MaxAgents, st.RepoID, st.Host = 9, "7", app.GitHub.Host()
	}); err != nil {
		t.Fatal(err)
	}
	if key(true) == was {
		t.Error("a saved setting still finds the old numbers")
	}
	app.RepoIDs = nil
	if _, ok := numbersKeyOf(t.Context(), app, "acme/app", 7, true); ok {
		t.Error("numbers are kept for a repository whose ID isn't known")
	}
}

// Cutting a period from a longer read gives what the store gives when asked
// for that period, on both sides of each edge.
func TestRowsWithinIsTheStoresOwnRead(t *testing.T) {
	t.Parallel()
	url := testdb.Fresh(t, store.SchemaKey(), func(ctx context.Context, url string) error {
		db, err := store.Open(ctx, url)
		if err == nil {
			db.Close()
		}
		return err
	})
	db, err := store.Open(t.Context(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	var rows store.StatsRows
	for i := range 40 * 4 { // every 6 hours, a second before and at midnight included
		at := day(13).AddDate(0, 0, -36).Add(time.Duration(i) * 6 * time.Hour)
		if i%4 == 3 {
			at = at.Add(6*time.Hour - time.Second)
		}
		id := strconv.Itoa(i)
		ended := at
		if i%10 == 0 {
			ended = time.Time{}
		}
		rows.Pulls = append(rows.Pulls, store.StatsPull{PR: i + 1, Opened: at.Add(-time.Hour), Ended: ended, Outcome: stats.OutcomeMerged, ComputedAt: at})
		rows.Tasks = append(rows.Tasks, store.StatsTask{Task: "#" + id, Round: 1, Seen: at.Add(-time.Hour), Ended: ended, Outcome: "pr", ComputedAt: at})
		rows.Runs = append(rows.Runs, store.StatsRun{Run: id, Agent: "a", Started: at.Add(-30 * time.Hour), Ended: ended, ComputedAt: at})
		rows.Breaks = append(rows.Breaks, store.StatsBreak{PR: i + 1, MergeCommit: "c" + id, FailingFrom: at.Add(-30 * time.Hour), FailingTo: ended})
		if i%4 == 0 {
			rows.Days = append(rows.Days, store.StatsDay{Day: at, Merged: i, ComputedAt: at}, store.StatsDay{Day: at, Agent: "a", Runs: i, ComputedAt: at})
			rows.Files = append(rows.Files, store.StatsFile{Day: at, Path: "f", Pulls: i})
			rows.Blockers = append(rows.Blockers, store.StatsBlocker{Day: at, Blocker: "#1", TasksWaited: i})
		}
	}
	if err := db.SaveStats(t.Context(), "acme/app", rows); err != nil {
		t.Fatal(err)
	}
	now := day(13).Add(15 * time.Hour)
	rd, err := readReport(t.Context(), db, "acme/app", 14, now)
	if err != nil || rd.wide == nil {
		t.Fatal(rd, err)
	}
	for _, p := range [][2]int{{0, 13}, {0, 6}, {7, 13}, {0, 0}, {0, 27}} { // days before today: last, first
		from, to := day(13).AddDate(0, 0, -p[1]), day(13).AddDate(0, 0, -p[0])
		got, err := rd.within(t.Context(), from, to)
		if err != nil {
			t.Fatal(err)
		}
		want, err := readStatsRows(t.Context(), db, []string{"acme/app"}, from, to, now)
		if err != nil {
			t.Fatal(err)
		}
		in := periodWords(from, to)
		sameRows(t, in+" days", got.days, want.days)
		sameRows(t, in+" agents", got.agents, want.agents)
		sameRows(t, in+" pulls", got.pulls, want.pulls)
		sameRows(t, in+" tasks", got.tasks, want.tasks)
		sameRows(t, in+" files", got.files, want.files)
		sameRows(t, in+" blockers", got.blockers, want.blockers)
		sameRows(t, in+" breaks", got.breaks, want.breaks)
		sameRows(t, in+" runs", got.runs, want.runs)
	}
}

func sameRows[T any](t *testing.T, what string, got, want []T) {
	t.Helper()
	if len(want) == 0 || !reflect.DeepEqual(got, want) {
		t.Errorf("%s: %d rows cut from the longer read, %d read by themselves, want the same", what, len(got), len(want))
	}
}
