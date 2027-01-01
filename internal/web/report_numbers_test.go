package web

import (
	"context"
	"fmt"
	"html"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/replay"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web/weekrows"
)

// With enough numbers the Report shows the numbers, Where the time went,
// Wasted work and What to change, each in its panel with its parts.
func TestReportShowsWhatToChangeTimeAndWaste(t *testing.T) {
	t.Parallel()

	f := twoReposTwoDays()
	body := statsReport(t, f, true, 7)
	inBodyOrder(t, body, `id="report-line"`, `id="numbers"`, "Updated ", `<span id="time">Where the time went`, `<span id="red-title">Tests on main`, `<span id="waste">Wasted work`,
		`<span id="change">What to change`, "Why this?", "Mergepace makes a suggested change by itself only when it is never looser and costs nothing")
	for _, want := range []string{
		"broke the tests on main",
		"Most waiting: the reviewer agent.",
		"Time in all", "Times it started", "Average each time", "Share of waiting",
		"Waiting for the reviewer agent", "Agents worked 2 h on top of that (not counted as waiting).",
		"Runs that did nothing: 0 of 0.",
		"Tasks taken that ended without a pull request: 2 (1 given back, 1 ran out of time).",
		"Test runs stopped by a newer push: 1; the tests had run up to 4 minutes.",
		"Pull requests closed and started again: 1.", "Pull requests closed without merging: 1. They were open or in work for 8 min in all, waiting included.", "1 merge broke the tests on main; main's tests failed for 1 h after them.",
		"Some events from Thu 12 Nov were lost, so that day's numbers may be low.",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("no %q in:\n%s", want, body)
		}
	}
	for _, no := range []string{"Wait times after a pull request opens need", "need a database", "Not enough yet"} {
		if strings.Contains(body, no) {
			t.Errorf("page says %q", no)
		}
	}
}

// Every pull request's parts come from the rows, slowest first; open ones
// and ones that ended before the period are left out.
func TestReportSlowestPullRequests(t *testing.T) {
	t.Parallel()

	f := twoReposTwoDays()
	for i := range f.pulls {
		switch f.pulls[i].PR {
		case 10:
			f.pulls[i].Agent = "builder-a"
			f.pulls[i].Parts = map[string]store.StatsPart{stats.PartWorking: {Seconds: 1800, Starts: 1}, stats.PartReviewAgent: {Seconds: 1800, Starts: 1}}
		case 12:
			f.pulls[i].Parts = map[string]store.StatsPart{stats.PartReviewAgent: {Seconds: 7200, Starts: 1}}
		case 14:
			f.pulls[i].Parts = map[string]store.StatsPart{stats.PartMerge: {Seconds: 1800, Starts: 1}}
		}
	}
	body := statsReport(t, f, true, 7)
	_, body, _ = strings.Cut(body, "Slowest pull requests")
	inBodyOrder(t, "Slowest pull requests"+body, "Slowest pull requests", ">#12</a>", "2 h", "Waiting for the reviewer agent 2 h",
		">#10</a>", "builder-a", "Writing 30 min · Waiting for the reviewer agent 30 min",
		">#14</a>", "Waiting to merge 30 min", ">#30</a>")
	if strings.Contains(body, ">#16</a>") || strings.Contains(body, ">#31</a>") {
		t.Errorf("a pull request without time or an open one is listed:\n%s", body)
	}
}

// With the check off, wait times after opening aren't known: the Report
// says so with a link to Setup, shows the "Not known" line, and leaves out
// the suggestions that need the check (rules 2 to 7).
func TestReportNoCheck(t *testing.T) {
	t.Parallel()

	f := twoReposTwoDays()
	f.days[0].Parts[stats.PartReviewAgent] = store.StatsDayPart{Seconds: 20000, Starts: 5, Longest: 9000}
	f.days[0].Parts[stats.PartUnknown] = store.StatsDayPart{Seconds: 55440, Starts: 1}
	on := statsReport(t, f, true, 7)
	if !strings.Contains(on, "Reviews wait") {
		t.Fatalf("with the check on, the reviewer's wait is suggested:\n%s", on)
	}
	body := statsReport(t, f, false, 7)
	for _, want := range []string{"Wait times after a pull request opens need Mergepace's check.", `>Turn it on in Setup</a>`,
		"Not known: 15 h 24 min after pull requests opened (Mergepace's check isn't running here). Not counted as waiting.", "broke the tests on main"} {
		if !strings.Contains(body, want) {
			t.Errorf("no %q in:\n%s", want, body)
		}
	}
	if strings.Contains(body, "Reviews wait") {
		t.Errorf("the check is off, and rule 2 is shown:\n%s", body)
	}
	if strings.Contains(on, "Turn it on in Setup") {
		t.Error("the check is on and Setup is offered")
	}
}

// The states around the numbers: nothing stored yet, few days, nothing to
// suggest, no database and a database that can't be read.
func TestReportStatsStates(t *testing.T) {
	t.Parallel()

	merged := func(n int) []store.StatsPull {
		var out []store.StatsPull
		for i := range n {
			opened := statsNow.Add(-time.Duration(30+i) * time.Hour)
			out = append(out, store.StatsPull{Repo: "acme/app", PR: 10 + i, Opened: opened, Ended: opened.Add(time.Hour), Outcome: stats.OutcomeMerged})
		}
		return out
	}
	t.Run("no data yet", func(t *testing.T) {
		t.Parallel()
		body := statsReport(t, newFakeStats(), true, 7)
		for _, want := range []string{"Not enough yet: suggestions need at least 5 pull requests from agents in a repository. So far: 0.",
			"Wait times start counting now. The first numbers show within 15 minutes of the first pull request from an agent.",
			"Counting starts now: runs that did nothing, tasks given back, pull requests redone and merges that broke main show here from tomorrow."} {
			if !strings.Contains(body, want) {
				t.Errorf("no %q in:\n%s", want, body)
			}
		}
		if strings.Contains(body, "Waiting in all") || strings.Contains(body, "Runs that did nothing:") {
			t.Errorf("numbers without data:\n%s", body)
		}
	})
	t.Run("few days", func(t *testing.T) {
		t.Parallel()
		f := newFakeStats()
		f.pulls = merged(3)
		f.days = []store.StatsDay{{Repo: "acme/app", Day: day(12), ComputedAt: statsNow, Parts: map[string]store.StatsDayPart{stats.PartMerge: {Seconds: 600, Starts: 1}}}}
		body := statsReport(t, f, true, 7)
		for _, want := range []string{"Counting since Thu 12 Nov, so the 7 days show only 2. Only 3 pull requests from agents so far; the numbers get more useful with more.",
			"Not enough yet: suggestions need at least 5 pull requests from agents in a repository. So far: 3.",
			"Waiting in all: 10 min.", "Waiting to merge"} {
			if !strings.Contains(body, want) {
				t.Errorf("no %q in:\n%s", want, body)
			}
		}
	})
	t.Run("nothing to suggest", func(t *testing.T) {
		t.Parallel()
		f := newFakeStats()
		f.pulls = merged(5)
		body := statsReport(t, f, true, 7)
		if !strings.Contains(body, "Nothing to change right now. Mergepace checks again every 15 minutes.") || strings.Contains(body, "Why this?") {
			t.Errorf("nothing to suggest:\n%s", body)
		}
	})
	t.Run("no database", func(t *testing.T) {
		t.Parallel()
		body := statsReport(t, nil, true, 7)
		for _, want := range []string{"Wait times and suggestions need a database", "Whoever runs this server sets DATABASE_URL.", "https://docs.example/hosting.md"} {
			if !strings.Contains(body, want) {
				t.Errorf("no %q in:\n%s", want, body)
			}
		}
		for _, no := range []string{"What to change", "Where the time went", "Wasted work"} {
			if strings.Contains(body, no) {
				t.Errorf("without a database the page has %q", no)
			}
		}
		if !strings.Contains(body, `data-fold="tests-on-main"`) {
			t.Error("the replay's sections go on without a database")
		}
	})
	t.Run("database can't be read", func(t *testing.T) {
		t.Parallel()
		body := statsReport(t, unreachable(), true, 7)
		if !strings.Contains(body, msgStatsFailed) || strings.Contains(body, "What to change") || !strings.Contains(body, `data-fold="tests-on-main"`) {
			t.Errorf("not reachable:\n%s", body)
		}
	})
}

// The stats follow the period picker.
func TestReportStatsFollowThePeriod(t *testing.T) {
	t.Parallel()

	f := twoReposTwoDays()
	f.days = append(f.days, store.StatsDay{Repo: "acme/app", Day: day(5), Parts: map[string]store.StatsDayPart{stats.PartHeld: {Seconds: 5400, Starts: 3}}})
	if body := statsReport(t, f, true, 7); strings.Contains(body, "Held by the rules") {
		t.Errorf("7 days (from 7 Nov) show 5 Nov:\n%s", body)
	}
	if body := statsReport(t, f, true, 14); !strings.Contains(body, "Held by the rules") {
		t.Errorf("14 days leave out 5 Nov:\n%s", body)
	}
}

// Lost days read as one line, as a range when they follow each other.
func TestReportLostLines(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		days []string
		want string
	}{
		"one":        {[]string{"2026-11-15"}, "Some events from Sun 15 Nov were lost, so that day's numbers may be low."},
		"three":      {[]string{"2026-11-16", "2026-11-15", "2026-11-17"}, "Some events from 15–17 Nov were lost, so those days' numbers may be low."},
		"apart":      {[]string{"2026-11-15", "2026-11-20"}, "Some events from 15 Nov, 20 Nov were lost, so those days' numbers may be low."},
		"two months": {[]string{"2026-10-31", "2026-11-01"}, "Some events from 31 Oct–1 Nov were lost, so those days' numbers may be low."},
	} {
		if got := reportLostLines(c.days); len(got) != 1 || got[0] != c.want {
			t.Errorf("%s: %q", name, got)
		}
	}
	if got := reportLostLines(nil); len(got) != 0 {
		t.Errorf("no days: %q", got)
	}
}

// The day-by-day strip of tests on main takes a day with stored numbers
// from them (the main-red time other screens show), and a day without
// from the code host's failing runs; without a database it keeps the runs.
func TestReportStripFromStoredNumbers(t *testing.T) {
	t.Parallel()

	from := day(10)
	rep := &replay.Report{DefaultBranch: "main", From: from, To: from.Add(3 * 24 * time.Hour),
		// The runs say 10 and 11 Nov failed, 12 Nov passed.
		RedMain: []replay.Window{{Workflow: "tests", From: from.Add(2 * time.Hour), To: from.Add(30 * time.Hour)}}}
	strip := func(f *fakeStats) string {
		base, app := reportSite(t, readyJob(rep))
		app.Now = func() time.Time { return statsNow }
		if f != nil {
			app.Usage = f
		}
		_, body := getReport(t, noFollow(), base+"/r/acme/app/report")
		i := strings.Index(body, `<div class="daystrip" aria-hidden="true">`)
		if i < 0 {
			t.Fatalf("no strip in:\n%s", body)
		}
		j := strings.Index(body[i:], "</div>")
		return body[i : i+j]
	}
	cell := `<span class="ok"></span>`
	red := `<span class="red"></span>`

	f := newFakeStats()
	f.days = []store.StatsDay{
		// Stored: 11 Nov passed, 12 Nov failed; 10 Nov has no stored day.
		{Repo: "acme/app", Day: day(11)},
		{Repo: "acme/app", Day: day(12), MainRedSeconds: 1800},
		// An agent's own row isn't the repository's.
		{Repo: "acme/app", Day: day(11), Agent: "builder-a", MainRedSeconds: 99999},
	}
	if got, want := strip(f), `<div class="daystrip" aria-hidden="true">`+red+cell+red; got != want {
		t.Errorf("stored days:\n got %s\nwant %s", got, want)
	}
	if got, want := strip(nil), `<div class="daystrip" aria-hidden="true">`+red+red+cell; got != want {
		t.Errorf("no database:\n got %s\nwant %s", got, want)
	}
}

// Each measure shows one number on the Report, from one function, named
// with its days (#3221): the tiles agree with This week vs last week,
// Wasted work and the Agents table, never with the code host's other
// counts (all merges, all cancelled runs).
func TestReportShowsEachMeasureOnce(t *testing.T) {
	t.Parallel()
	f := twoReposTwoDays()
	f.days = append(f.days, store.StatsDay{Repo: "acme/app", Day: day(12), Agent: "builder-a", Runs: 4, RunsIdle: 1, RunsSilent: 2})
	// GitHub's read covers its own days, 6 Nov 15:00 to 13 Nov 15:00: the
	// tile counted from it names those, not the stored numbers' (#3266).
	j := readyJob(&replay.Report{DefaultBranch: "main", From: statsNow.AddDate(0, 0, -7), To: statsNow,
		PullsMerged: 603, MergeHoursMedian: 99, MergeHoursP90: 98, Runs: 200, RunsCancelled: 109, CancelledMinutes: 33, SameFileTimes: 12})
	base, app := reportSite(t, j)
	app.Now = func() time.Time { return statsNow }
	app.Usage = f
	_, raw := getReport(t, noFollow(), base+"/r/acme/app/report?days=7")
	body := html.UnescapeString(raw)
	for _, want := range []string{
		// Merged a day: the agents' pull requests of 7-13 Nov.
		`data-number="merged"><span class="lbl">Agents' pull requests merged a day</span>`,
		"Test runs stopped by a newer push: 1; the tests had run up to 4 minutes.",
		// Runs that did nothing: Wasted work, the week's row and the Agents table.
		"Runs that did nothing: 3 of 4.",
		"<td><strong>3 of 4</strong></td>",
		// Open to merged: the same 4 pull requests as Merged, in the details
		// beside From start to merged, not GitHub's all pull requests.
		`<strong>Open to merged:</strong> 1 h usual, 1 in 10 took over 1 h.`,
		// The same file: the fold's one count, and no "never" sentence
		// beside it.
		`data-fold="files-changed-together"`, `<span class="hint">12 pairs of pull requests</span>`,
		"No file came up more than once.",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("no %q in:\n%s", want, body)
		}
	}
	for _, no := range []string{">603<", ">109<", ">99 h<", ">98 h<", "of CI runs cancelled", "No file was changed by several pull requests"} {
		if strings.Contains(body, no) {
			t.Errorf("the Report shows %q, a second number for the same measure", no)
		}
	}
	// No pull request changed the same file: then, and only then, the
	// sentence says so.
	j0 := readyJob(&replay.Report{DefaultBranch: "main"})
	base0, app0 := reportSite(t, j0)
	app0.Now = func() time.Time { return statsNow }
	app0.Usage = twoReposTwoDays()
	_, raw0 := getReport(t, noFollow(), base0+"/r/acme/app/report?days=7")
	if !strings.Contains(raw0, "No file was changed by several pull requests at the same time.") || strings.Contains(raw0, "No file came up more than once.") {
		t.Errorf("count 0: want only the empty sentence:\n%s", raw0)
	}
}

// "Wasted" is one thing, runs that did nothing, on Today, the Report, the
// digest, the workspace's page and the API, and the changes that closed
// without merging are said on their own (#1576): 6 of 18 runs is 33%
// everywhere, never 50% with 3 closed changes added.
func TestWastedMeansOneThing(t *testing.T) {
	t.Parallel()
	f := newFakeStats()
	f.days = []store.StatsDay{{Repo: "acme/app", Day: day(12), TasksTaken: 1},
		{Repo: "acme/app", Agent: "builder-a", Day: day(12), Runs: 18, RunsIdle: 4, RunsSilent: 2}}
	for i := range 12 {
		p := store.StatsPull{Repo: "acme/app", PR: 10 + i, Opened: statsNow.Add(-30 * time.Hour), Ended: statsNow.Add(-29 * time.Hour), Outcome: stats.OutcomeMerged}
		if i >= 9 {
			p.Outcome, p.Parts = stats.OutcomeClosed, map[string]store.StatsPart{stats.PartWorking: {Seconds: 160, Starts: 1}}
		}
		f.pulls = append(f.pulls, p)
	}
	ctx := context.Background()

	base, app := reportSite(t, readyJob(&replay.Report{DefaultBranch: "main", PullsOpened: 14, AgentPulls: 1, PullsMerged: 14}))
	app.Now, app.Usage = func() time.Time { return statsNow }, f
	_, raw := getReport(t, noFollow(), base+"/r/acme/app/report?days=7")
	report := html.UnescapeString(raw)
	week := app.weekFor(ctx, "acme/app")
	digestWeek, ok := app.digestWeek(ctx, "acme/app", false, func(h string) string { return h })
	if !ok {
		t.Fatal("the digest has no week")
	}

	share := map[string]string{"Today": week.Tiles[3].Num + " " + week.Tiles[3].Hint, "the digest": digestWeek.Numbers[3].This}
	for page, got := range share {
		if !strings.Contains(got, "33%") || !strings.Contains(got, "6 of 18 runs") {
			t.Errorf("%s says %q", page, got)
		}
	}
	closed := map[string]string{"Today": week.Tiles[0].Num + " " + week.Tiles[0].Hint, "the digest": digestWeek.Numbers[0].This}
	for page, got := range closed {
		if !strings.Contains(got, "1.3 a day") || !strings.Contains(got, "9 merged, 3 closed without merging") {
			t.Errorf("%s says %q", page, got)
		}
	}
	for _, want := range []string{"33% of runs did nothing", "6 of 18 runs did nothing.", "Runs that did nothing: 6 of 18.",
		">1.3 a day<", "9 merged, 3 closed without merging", "Pull requests closed without merging: 3. They were open or in work for 8 min in all, waiting included.",
		"Merged counts every change an agent worked on, whoever opened it. Opened from an agent's branch or account: 1 of 14."} {
		if !strings.Contains(report, want) {
			t.Errorf("the Report has no %q in:\n%s", want, report)
		}
	}
	if strings.Contains(report, "50% of runs did nothing") || strings.Contains(report, ">1 a day<") {
		t.Error("the Report has a second number for the same week")
	}

	org := orgStatsSite(t, f).orgPage(keptIDsOnly(ctx), []string{"acme/app"})
	for _, want := range []string{"Runs that did nothing: 6 of 18.", "Pull requests closed without merging: 3. They were open or in work for 8 min in all, waiting included."} {
		if !slices.Contains(org.Stats.Wasted, want) {
			t.Errorf("the workspace says %v, want %q", org.Stats.Wasted, want)
		}
	}

	api, u := statsAPI(t, f)
	tok, _, _ := listed(t, api)(api.Tokens.Make("acme/app", "octo", time.Now()))
	if _, body := getStats(t, u+"?repo=acme/app", tok); !strings.Contains(body, `"runs": 18`) || !strings.Contains(body, `"runs_idle": 6`) || !strings.Contains(body, `"prs_closed_unmerged": 3`) {
		t.Errorf("the API says %s", body)
	}
}

// Today and the Report say that it's too early for the same weeks, and the same
// usual time when where it went isn't known (#1576).
func TestTooFewAndUsualTimeAreOne(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		merged        int
		today, report string
	}{{4, "–", "Not yet"}, {5, "13 min usual", "13 min usual"}} {
		f := newFakeStats()
		f.days = []store.StatsDay{{Repo: "acme/app", Day: day(12), TasksTaken: 1}}
		for i := range c.merged {
			ended := statsNow.Add(-29 * time.Hour)
			f.pulls = append(f.pulls, store.StatsPull{Repo: "acme/app", PR: 10 + i, Opened: ended.Add(-13 * time.Minute), Ended: ended, Outcome: stats.OutcomeMerged})
		}
		_, app := reportSite(t, readyJob(&replay.Report{DefaultBranch: "main"}))
		app.Now, app.Usage = func() time.Time { return statsNow }, f
		if got := app.weekFor(context.Background(), "acme/app").Tiles[1].Num; got != c.today {
			t.Errorf("%d merged: Today says %q, want %q", c.merged, got, c.today)
		}
		b := reportBodyOf(app, httptest.NewRequest("GET", "/", nil), "acme/app", 7, false, reportKeptNow)
		if _, got, _ := weekrows.Say(weekrows.Time, weekFactsOf(b, statsNow)); got != c.report {
			t.Errorf("%d merged: the Report says %q, want %q", c.merged, got, c.report)
		}
	}
}

func TestPeriodWords(t *testing.T) {
	t.Parallel()
	d := func(m time.Month, n int) time.Time { return time.Date(2026, m, n, 0, 0, 0, 0, time.UTC) }
	for _, c := range []struct {
		from, to time.Time
		want     string
	}{
		{d(11, 7), d(11, 13), "7–13 Nov"},
		{d(10, 31), d(11, 6), "31 Oct–6 Nov"},
		{d(11, 13), d(11, 13), "13 Nov"},
	} {
		if got := periodWords(c.from, c.to); got != c.want {
			t.Errorf("periodWords(%s, %s) = %q, want %q", c.from, c.to, got, c.want)
		}
	}
}

// The Overview's "This week" merged count is the Report's Merged tile at 7
// days (#3266): mergedIn's count once anything is stored, never GitHub's
// count of all pull requests; nothing is shown while nothing is counted.
func TestWeekMergedIsTheReportsTile(t *testing.T) {
	t.Parallel()
	merged := func(app *Server) string {
		t.Helper()
		for _, tl := range app.weekFor(context.Background(), "acme/app").Tiles {
			if tl.Label == "Agents' pull requests merged a day" { // N merged, under the rate
				n, _, _ := strings.Cut(tl.Hint, " ")
				return n
			}
		}
		t.Fatal("no merged tile")
		return ""
	}
	tile := func(base string) string {
		t.Helper()
		_, raw := getReport(t, noFollow(), base+"/r/acme/app/report?days=7")
		_, rest, ok := strings.Cut(html.UnescapeString(raw), `data-number="merged"><span class="lbl">Agents' pull requests merged a day</span>`)
		if !ok {
			t.Fatalf("no Merged tile in:\n%s", raw)
		}
		_, rest, _ = strings.Cut(rest, `<span class="sub">`) // "N merged", under the rate
		n, _, _ := strings.Cut(rest, " ")
		return n
	}
	rep := func() *replay.Report {
		return &replay.Report{DefaultBranch: "main", From: statsNow.AddDate(0, 0, -7), To: statsNow, PullsMerged: 603}
	}

	base, app := reportSite(t, readyJob(rep()))
	app.Now = func() time.Time { return statsNow }
	app.Usage = twoReposTwoDays()
	if w, r := merged(app), tile(base); w != "4" || w != r {
		t.Errorf("stored numbers: This week %q, the Report's tile %q; want both 4", w, r)
	}

	// Stored rows, none of them a merge: 0, not GitHub's 603.
	f := newFakeStats()
	f.days = []store.StatsDay{{Repo: "acme/app", Day: day(12), TasksTaken: 1}}
	base0, app0 := reportSite(t, readyJob(rep()))
	app0.Now = func() time.Time { return statsNow }
	app0.Usage = f
	if w, r := merged(app0), tile(base0); w != "0" || w != r {
		t.Errorf("nothing merged: This week %q, the Report's tile %q; want both 0", w, r)
	}

	// Nothing counted yet: Today has no merged number (the Report's tile
	// shows GitHub's count, 603, while nothing is counted).
	_, appG := reportSite(t, readyJob(rep()))
	appG.Now = func() time.Time { return statsNow }
	if w := merged(appG); w != "" {
		t.Errorf("nothing counted: This week %q, want no count", w)
	}
}

func TestReportDroppedLine(t *testing.T) {
	t.Parallel()
	if got := reportDroppedLine(0); got != "" {
		t.Errorf("none dropped: %q", got)
	}
	if got := reportDroppedLine(1); !strings.HasPrefix(got, "1 event was dropped") {
		t.Errorf("one: %q", got)
	}
	if got := reportDroppedLine(1200); !strings.HasPrefix(got, "1,200 events were dropped") {
		t.Errorf("many: %q", got)
	}
}

// The page names the days it covers, in full, for every period (#196).
func TestReportLineTitleFollowsPeriod(t *testing.T) {
	t.Parallel()

	for days, want := range map[int]string{7: "7 to 13 November", 3: "11 to 13 November", 14: "31 October to 13 November", 30: "15 October to 13 November"} {
		base, app := reportSite(t, func() *job { j := readyJob(&replay.Report{DefaultBranch: "main"}); j.Days = days; return j }())
		app.Now = func() time.Time { return statsNow }
		_, page := getReport(t, noFollow(), fmt.Sprintf("%s/r/acme/app/report?days=%d", base, days))
		if !strings.Contains(page, `data-line="period">`+want) {
			t.Errorf("%d days: it doesn't say %q in:\n%s", days, want, page)
		}
		if days != 7 && strings.Contains(page, "this week") {
			t.Errorf("%d days: still says this week", days)
		}
	}
}

// The Flaky tests and Usage folds carry their number beside the name, so
// nobody has to open them to see if anything is there.
func TestReportFoldsCarryTheirNumber(t *testing.T) {
	t.Parallel()

	body := reportWithFlaky(t,
		flakyEvent(20*time.Hour, 4, "bbbbbbbbbbbb", "test", "TestSlow"),
		flakyEvent(2*time.Hour, 6, "dddddddddddd", "lint"),
	)
	if !strings.Contains(body, `<span id="flaky">Flaky tests</span> <span class="hint">2 flaky tests</span>`) {
		t.Errorf("flaky summary has no count:\n%s", body)
	}

	body = weekReport(t, &fakePrevented{fakeReportUsage: usageRows()})
	if !strings.Contains(body, `<span id="usage-title">Usage</span> <span class="hint">about `) || !strings.Contains(body, ` tokens</span></summary>`) {
		t.Errorf("usage summary has no total:\n%s", body)
	}
}

// "Mergepace fixed by itself" counts each self-heal of the period by kind
// (#3952), even where Usage is hidden, and leaves out those before it.
func TestReportCountsSelfHeals(t *testing.T) {
	t.Parallel()
	body := weekReport(t, &fakePrevented{fakeReportUsage: usageRows(), evs: []stats.Event{
		preventedEvent(time.Hour, events.WatchdogHealed, "", "idle_team"),
		preventedEvent(2*time.Hour, events.WatchdogHealed, "", "idle_team"),
		preventedEvent(3*time.Hour, events.WatchdogHealed, "", "merge_stop_stale"),
		preventedEvent(30*24*time.Hour, events.WatchdogHealed, "", "approved_not_merged"), // outside the period
	}})
	for _, want := range []string{"Mergepace fixed by itself", "3 this week", "2 × agent started because tasks were ready", "1 merge stop ended after main was green again"} {
		if !strings.Contains(body, want) {
			t.Errorf("no %q in:\n%s", want, body)
		}
	}
	if strings.Contains(body, "merge checked again") {
		t.Errorf("a self-heal outside the period is counted:\n%s", body)
	}
}

func TestSelfHealedOfNothingAndUnknown(t *testing.T) {
	t.Parallel()
	if v := selfHealedOf(nil, 7); v.Total != 0 || v.Hint != "none this week" || len(v.Lines) != 0 {
		t.Fatalf("nothing: %+v", v)
	}
	v := selfHealedOf(map[string]int{"new_rule": 1, "idle_team": 1}, 30)
	if v.Hint != "2 in the last 30 days" || len(v.Lines) != 2 || !strings.HasPrefix(v.Lines[1], "1 new rule") {
		t.Fatalf("unknown kind last: %+v", v)
	}
}

// Numbers are the six headline numbers, from the function Today uses: the
// same period shows the same value on both, each against the days before,
// and the numbers that left the headline are not tiles (reviews and
// cancelled runs stay in the details; open to merged sits beside ready to
// merged).
func TestReportNumbersAreTheSixHeadline(t *testing.T) {
	t.Parallel()
	base, app := reportSite(t, readyJob(&replay.Report{DefaultBranch: "main", From: statsNow.AddDate(0, 0, -7), To: statsNow}))
	app.Now = func() time.Time { return statsNow }
	app.Usage = twoReposTwoDays()
	_, raw := getReport(t, noFollow(), base+"/r/acme/app/report?days=7")
	body := html.UnescapeString(raw)

	today := app.weekFor(context.Background(), "acme/app").Tiles
	if len(today) != 6 {
		t.Fatalf("Today has %d tiles, want 6", len(today))
	}
	keys := []string{"merged", "ready", "first", "wasted", "main", "wait"}
	for i, tl := range today {
		_, rest, ok := strings.Cut(body, `data-number="`+keys[i]+`"><span class="lbl">`+tl.Label+`</span><span class="num">`+html.EscapeString(tl.Num)+`</span>`)
		if !ok {
			t.Errorf("Report has no %q tile with Today's value %q", tl.Label, tl.Num)
			continue
		}
		tileHTML, _, _ := strings.Cut(rest, "</div>")
		if keys[i] != "wait" && !strings.Contains(tileHTML, "vs. the 7 days before: ") {
			t.Errorf("tile %q doesn't say what it is against: %s", keys[i], tileHTML)
		}
		if !strings.Contains(tileHTML, `href="`+weekrows.At("/r/acme/app", 7, headlineAnchor(keys[i]))+`"`) {
			t.Errorf("tile %q doesn't open its part: %s", keys[i], tileHTML)
		}
	}
	for _, key := range []string{"reviews", "cancelled", "tokens", "time-to-merge"} {
		if strings.Contains(body, `data-number="`+key+`"`) {
			t.Errorf("%q is still a headline tile", key)
		}
	}
	for _, want := range []string{"<strong>From start to merged:</strong>", "<strong>Open to merged:</strong>", "Test runs stopped by a newer push: 1;", "Reviews"} {
		if !strings.Contains(body, want) {
			t.Errorf("details lack %q in:\n%s", want, body)
		}
	}
}

// A default branch no test ever ran on isn't one that "didn't break": the
// Report says it isn't known, as Today does.
func TestReportMainWithNoTests(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		untested bool
		runs     int
		want     string
	}{{true, 0, "Not known"}, {false, 0, "100%"}, {true, 3, "100%"}} {
		f := newFakeStats()
		f.days = []store.StatsDay{{Repo: "acme/app", Day: day(12), TasksTaken: 1}}
		_, app := reportSite(t, readyJob(&replay.Report{DefaultBranch: "main", MainRuns: c.runs}))
		app.Now, app.Usage = func() time.Time { return statsNow }, f
		facts := &reportFacts{MainUntested: c.untested}
		b := app.reportBodyFor(context.Background(), "acme/app", 7, "", 10, "", false, false, false, nil, facts, reportKeptNow)
		if _, got, _ := weekrows.Say(weekrows.Main, weekFactsOf(b, statsNow)); got != c.want {
			t.Errorf("untested %v, %d runs: %q, want %q", c.untested, c.runs, got, c.want)
		}
	}
}

// Past the last step of the counts nobody knows how long a merge took: it
// says "over 2 days", never a made-up number.
func TestUsualTimePastTheLastStep(t *testing.T) {
	t.Parallel()
	var long, short stats.Histogram
	long.Add(70 * time.Hour)
	short.Add(61 * time.Minute)
	v := &reportStatsView{}
	err := v.agents(context.Background(), newFakeStats(), []string{"acme/app"}, day(12), day(13), []store.StatsDay{
		{Repo: "acme/app", Agent: "octo/long", Day: day(12), Merged: 1, TimeToMerge: long},
		{Repo: "acme/app", Agent: "octo/short", Day: day(12), Merged: 1, TimeToMerge: short},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, a := range v.Agents {
		got[a.Name] = a.Usual
	}
	for name, want := range map[string]string{"octo/long": "over 2 days", "octo/short": "1 h 30 min"} {
		if got[name] != want {
			t.Errorf("%s: %q, want %q (%v)", name, got[name], want, got)
		}
	}
}
