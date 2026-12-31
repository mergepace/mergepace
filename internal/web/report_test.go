package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/readfail"
	"github.com/mergepace/mergepace/internal/replay"
)

// The report's timeline places each red stretch of main at its share of
// the period (x and width in percent, a stretch from before the period
// starts at 0), and each file's bar at its share of the most overlapped.
func TestReportDrawsSpansInPercent(t *testing.T) {
	t.Parallel()

	app, err := New(nil, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	from := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	rep := &replay.Report{
		Repo: "acme/app", DefaultBranch: "main", From: from, To: from.Add(20 * time.Hour),
		RedMain: []replay.Window{
			{Workflow: "tests", From: from.Add(10 * time.Hour), To: from.Add(15 * time.Hour)},
			{Workflow: "lint", From: from.Add(-2 * time.Hour), To: from.Add(4 * time.Hour)},
		},
		RedMainHours: 11,
		HotFiles: []replay.HotFile{
			{Path: "go.mod", Pulls: 4, AvgOverlap: 2, MaxOverlap: 3},
			{Path: "main.go", Pulls: 2, AvgOverlap: 0.5, MaxOverlap: 1},
		},
	}
	var b bytes.Buffer
	if err := app.pageTemplates("replay").ExecuteTemplate(&b, "report", rep); err != nil {
		t.Fatal(err)
	}
	page := b.String()
	for _, want := range []string{
		`<rect class="red" x="50.00%" y="0" width="25.00%" height="100%">`,
		`<rect class="red" x="0.00%" y="0" width="20.00%" height="100%">`,
		`<rect width="100.0%" height="100%" rx="5">`,
		`<rect width="25.0%" height="100%" rx="5">`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("report without %s:\n%s", want, page)
		}
	}
}

// Each suggestion on the Report shows its one action: a setting, a guide,
// "Mergepace does this" or "Not available on this server yet"; the revert
// suggestion is never shown.
func TestReportSuggestionsShowTheirAction(t *testing.T) {
	t.Parallel()

	rep := &replay.Report{
		Repo: "acme/app", DefaultBranch: "main",
		Suggestions: []replay.Suggestion{
			{Rule: "pace", Title: "Pace the work", Evidence: "e1"},
			{Rule: "ci", Title: "Wait before CI", Evidence: "e2"},
			{Rule: "routing", Title: "Route work", Evidence: "e3"},
			{Rule: "revert", Title: "Revert it", Evidence: "e4"},
		},
	}
	render := func(app *Server) string {
		t.Helper()
		var b bytes.Buffer
		if err := app.pageTemplates("replay").ExecuteTemplate(&b, "report", rep); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	newApp := func() *Server {
		app, err := New(nil, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
		if err != nil {
			t.Fatal(err)
		}
		return app
	}

	off := render(newApp())
	for _, want := range []string{
		`href="/r/acme/app/agents?open=atonce"`, // pace: the setting
		`Not available on this server yet`,      // routing: nothing to open yet
	} {
		if !strings.Contains(off, want) {
			t.Errorf("report without %q:\n%s", want, off)
		}
	}
	// ci: its page is outside the guide, so it opens only when
	// MERGEPACE_DOCS_URL is set (#1881).
	if strings.Contains(off, "See how") {
		t.Errorf("ci suggestion links to docs this server doesn't have:\n%s", off)
	}
	withDocs := newApp()
	withDocs.DocsBase = "https://docs.example/docs"
	if got := render(withDocs); !strings.Contains(got, `href="https://docs.example/docs/ci.md"`) || !strings.Contains(got, "See how") {
		t.Errorf("with docs set, the ci suggestion lacks its link:\n%s", got)
	}
	if strings.Contains(off, "Not available on this server yet") != strings.Contains(off, replay.NotAvailable) {
		t.Errorf("the screen's words and replay.NotAvailable differ")
	}
	if strings.Contains(off, "Revert it") || strings.Contains(off, "Already on") {
		t.Errorf("revert shown, or done with the dispatcher off:\n%s", off)
	}

	// The dispatcher runs, but acme/app has no launcher that can start
	// agents: pace is still the person's to set.
	app := newApp()
	app.Launch.Held = func(string) []dispatch.HeldReason { return nil }
	app.Launch.Store = &fakeLaunchers{saved: map[string]launcher.Launcher{
		"paused": {ID: "paused", Repo: "acme/app", Kind: "webhook", Role: launcher.RoleBuilder, Paused: true},
		"other":  {ID: "other", Repo: "acme/other", Kind: "webhook", Role: launcher.RoleBuilder},
	}}
	none := render(app)
	if strings.Contains(none, "Already on") || !strings.Contains(none, `href="/r/acme/app/agents?open=atonce"`) {
		t.Errorf("pace with no working launcher for the repository should be a setting:\n%s", none)
	}

	app.Launch.Store = &fakeLaunchers{saved: map[string]launcher.Launcher{
		"web": {ID: "web", Repo: "acme/app", Kind: "webhook", Role: launcher.RoleBuilder},
	}}
	on := render(app)
	if !strings.Contains(on, "Already on") || strings.Contains(on, `href="/r/acme/app/agents?open=atonce"`) {
		t.Errorf("pace with the dispatcher on should be done, with no action:\n%s", on)
	}
}

// "Download the data (JSON)": the stored report for the period as a file,
// the same access as the page, and 202 with Retry-After while no report is
// ready or its changed files are still being read. Asked for before any
// read, it starts one (once), so asking again gets the file (#3062); a
// request another site makes starts nothing.
func TestReportDownload(t *testing.T) {
	t.Parallel()

	site, _, app := signinApp(t)
	var started []*job
	app.mu.Lock()
	app.runReport = func(j *job) { started = append(started, j) } // under s.mu; reads nothing
	app.mu.Unlock()
	c, _ := signIn(t, site, "good")
	url := site.URL + "/r/acme/app/report.json?days=14"

	// From another site: 202, and no read starts.
	req, _ := http.NewRequest(http.MethodGet, url, nil)
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	app.mu.Lock()
	n := len(started)
	app.mu.Unlock()
	if resp.StatusCode != http.StatusAccepted || n != 0 {
		t.Fatalf("cross-site: %d, %d reads started", resp.StatusCode, n)
	}

	// No report yet: 202 with Retry-After, and the read starts.
	resp, err = c.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted || strings.TrimSpace(string(body)) != `{"status":"reading"}` || resp.Header.Get("Retry-After") != "5" {
		t.Fatalf("no report: %d %s %v", resp.StatusCode, body, resp.Header)
	}
	if cd := resp.Header.Get("Content-Disposition"); cd != "" {
		t.Errorf("a download header %q while reading", cd)
	}
	// Asked again while it runs: still 202, and no second read.
	if resp, _ = c.Get(url); resp.StatusCode != http.StatusAccepted || resp.Header.Get("Retry-After") != "5" {
		t.Errorf("running: %d, want 202 with Retry-After", resp.StatusCode)
	}
	app.mu.Lock()
	n = len(started)
	if n == 1 {
		started[0].Done, started[0].Err, started[0].Ended = true, "failed", app.Now() // out of the way of the reads below
	}
	app.mu.Unlock()
	if n != 1 || started[0].Days != 14 || started[0].Repo != "acme/app" {
		t.Fatalf("the download started %d reads, want one of 14 days", n)
	}
	app.mu.Lock()
	app.jobs["run"] = &job{ID: "run", Repo: "acme/app", Days: 14, Started: app.Now()} // still running
	app.mu.Unlock()
	if resp, _ = c.Get(url); resp.StatusCode != http.StatusAccepted {
		t.Errorf("running: %d, want 202", resp.StatusCode)
	}

	// The numbers are in but the changed files are still being read: the
	// file would say same_file_times 0 and no hot files, so it waits too.
	app.mu.Lock()
	app.jobs["files"] = &job{ID: "files", Repo: "acme/app", Days: 14, Started: app.Now(), Done: true,
		Report: &replay.Report{Repo: "acme/app", FilesPending: true}}
	app.mu.Unlock()
	resp, err = c.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted || strings.TrimSpace(string(body)) != `{"status":"reading"}` || resp.Header.Get("Content-Disposition") != "" {
		t.Errorf("files still being read: %d %s, want 202 reading", resp.StatusCode, body)
	}

	app.mu.Lock()
	app.jobs["done"] = &job{ID: "done", Repo: "acme/app", Days: 14, Started: app.Now(), Done: true,
		Report: &replay.Report{Repo: "acme/app", SameFileTimes: 3}}
	app.mu.Unlock()
	resp, err = c.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "application/json" ||
		resp.Header.Get("Content-Disposition") != `attachment; filename="acme-app-report-14d.json"` {
		t.Fatalf("report: %d %v", resp.StatusCode, resp.Header)
	}
	var got struct {
		Repo          string `json:"repo"`
		SameFileTimes int    `json:"same_file_times"`
	}
	if err := json.Unmarshal(body, &got); err != nil || got.Repo != "acme/app" || got.SameFileTimes != 3 {
		t.Errorf("body %s (%v)", body, err)
	}

	// A period the page doesn't offer falls back to 7 days, as the page does.
	resp, _ = c.Get(site.URL + "/r/acme/app/report.json?days=99")
	if resp.StatusCode != http.StatusAccepted {
		t.Errorf("days=99 with no 7-day report: %d, want 202", resp.StatusCode)
	}

	// A repository the person can't see: 404, nothing of its report.
	app.mu.Lock()
	app.jobs["other"] = &job{ID: "other", Repo: "acme/other", Days: 7, Started: app.Now(), Done: true, Report: &replay.Report{Repo: "acme/other"}}
	app.mu.Unlock()
	resp, _ = c.Get(site.URL + "/r/acme/other/report.json")
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound || strings.Contains(string(body), "same_file_times") || resp.Header.Get("Content-Disposition") != "" {
		t.Errorf("unseen repository: %d %s", resp.StatusCode, body)
	}
}

// reportSite is a site with a stored 7-day read of acme/app.
func reportSite(t *testing.T, j *job) (string, *Server) {
	t.Helper()
	site, app := settingsSite(t)
	if j != nil {
		j.Repo, j.ID = "acme/app", "rj"
		if j.Days == 0 {
			j.Days = 7
		}
		app.mu.Lock()
		app.jobs[j.ID] = j
		app.mu.Unlock()
	}
	return site.URL, app
}

func readyJob(rep *replay.Report) *job {
	return &job{Started: time.Now(), Done: true, Progress: "Done", Report: rep}
}

// Every state of the Report: nothing read yet (the page asks for the
// read), reading (with the step), failed (with "Try again") and ready.
func TestReportStates(t *testing.T) {
	t.Parallel()

	c := noFollow()
	t.Run("nothing read yet", func(t *testing.T) {
		t.Parallel()
		base, _ := reportSite(t, nil)
		_, body := getReport(t, c, base+"/r/acme/app/report?days=14")
		for _, want := range []string{`hx-trigger="load, every 5s"`, `report/part?days=14&amp;full=1`,
			"Reading the last 14 days from GitHub: Starting. This takes about a minute the first time."} {
			if !strings.Contains(body, want) {
				t.Errorf("no %q in:\n%s", want, body)
			}
		}
	})
	t.Run("reading", func(t *testing.T) {
		t.Parallel()
		base, _ := reportSite(t, &job{Started: time.Now(), Progress: "Reading CI runs"})
		_, body := getReport(t, c, base+"/r/acme/app/report")
		for _, want := range []string{"Reading the last 7 days from GitHub: Reading CI runs. This takes about a minute the first time.", `hx-trigger="every 2s"`} {
			if !strings.Contains(body, want) {
				t.Errorf("no %q in:\n%s", want, body)
			}
		}
		if strings.Contains(body, "Numbers") {
			t.Error("numbers shown while reading")
		}
	})
	t.Run("failed", func(t *testing.T) {
		t.Parallel()
		base, _ := reportSite(t, &job{Started: time.Now(), Done: true, Err: readfail.Text(context.Background(), errors.New("x"), "GitHub")})
		_, body := getReport(t, c, base+"/r/acme/app/report")
		for _, want := range []string{`role="alert"`, "The read stopped, and Mergepace", "Try again", "report/part?days=7&amp;full=1&amp;retry=1"} {
			if !strings.Contains(body, want) {
				t.Errorf("no %q in:\n%s", want, body)
			}
		}
	})
	t.Run("ready", func(t *testing.T) {
		t.Parallel()
		base, _ := reportSite(t, readyJob(&replay.Report{
			DefaultBranch: "main", PullsOpened: 9, AgentPulls: 4, PullsMerged: 6, MergeHoursMedian: 2, MergeHoursP90: 7,
			Runs: 10, RunsCancelled: 3, CancelledMinutes: 70.6, SameFileTimes: 5,
		}))
		_, body := getReport(t, noFollow(), base+"/r/acme/app/report")
		// Without stored numbers, all cancelled runs keep their own label
		// and nothing calls them stopped by a newer push (#3221).
		for _, want := range []string{"Updated ", "Merged counts every change an agent worked on, whoever opened it. Opened from an agent's branch or account: 4 of 9.",
			`data-fold="files-changed-together"`, `<span class="hint">5 pairs of pull requests</span>`,
			"No file came up more than once."} {
			if !strings.Contains(body, want) {
				t.Errorf("no %q in:\n%s", want, body)
			}
		}
		if !strings.Contains(body, "Each day runs midnight to midnight UTC.") {
			t.Errorf("no sentence about UTC days in:\n%s", body)
		}
		if b, err := os.ReadFile("templates/report.html"); err != nil || strings.Count(string(b), "midnight UTC") != 1 {
			t.Errorf("the page says it more than once (%v)", err)
		}
		if !strings.Contains(body, `<a class="button" href="/r/acme/app/report.json?days=7" download>Download (JSON)</a>`) || strings.Contains(body, `data-download="waiting"`) {
			t.Errorf("ready: the download isn't on:\n%s", body)
		}
		for _, no := range []string{"agents only", "hx-trigger", "Test runs stopped by a newer push", "No file was changed by several pull requests", "Usual time to merge", "Slowest 1 in 10"} {
			if strings.Contains(mainOf(body), no) { // the bar's Find asks as a person types
				t.Errorf("ready page says %q", no)
			}
		}
	})
	// An old read shows at once and is read again behind it: before, only a
	// page with nothing to show asked for a read, so the first one stayed
	// for a week.
	t.Run("ready but old", func(t *testing.T) {
		t.Parallel()
		j := readyJob(&replay.Report{DefaultBranch: "main", PullsOpened: 9, AgentPulls: 4})
		j.Started = time.Now().Add(-2 * time.Hour)
		base, app := reportSite(t, j)
		started := 0
		app.mu.Lock()
		app.runReport = func(*job) { started++ } // under app.mu
		app.mu.Unlock()
		body := func(path string) string {
			t.Helper()
			req, _ := http.NewRequest(http.MethodGet, base+path, nil)
			req.Header.Set("HX-Request", "true")
			res, err := noFollow().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			b, _ := io.ReadAll(res.Body)
			return string(b)
		}
		_, page := getReport(t, noFollow(), base+"/r/acme/app/report")
		if !strings.Contains(page, `hx-trigger="load"`) || !strings.Contains(page, "Merged counts every change an agent worked on, whoever opened it. Opened from an agent's branch or account: 4 of 9.") {
			t.Fatalf("an old read doesn't show at once and ask for a new one:\n%s", page)
		}
		for range 2 {
			if part := body("/r/acme/app/report/part?days=7&full=1&panel=rp1"); !strings.Contains(part, `hx-trigger="every 15s"`) || !strings.Contains(part, "4 of 9.") {
				t.Fatalf("while it is read again:\n%s", part)
			}
		}
		app.mu.Lock()
		defer app.mu.Unlock()
		if started != 1 {
			t.Errorf("%d reads started, want 1", started)
		}
	})
	t.Run("changed files still loading", func(t *testing.T) {
		t.Parallel()
		base, _ := reportSite(t, readyJob(&replay.Report{DefaultBranch: "main", FilesPending: true}))
		_, body := getReport(t, noFollow(), base+"/r/acme/app/report")
		if !strings.Contains(body, "Reading the changed files of each pull request") || !strings.Contains(body, `hx-trigger="every 2s"`) {
			t.Errorf("pending files:\n%s", body)
		}
		// The file would have no changed files yet: the download waits.
		if !strings.Contains(body, `data-download="waiting"`) || strings.Contains(body, "report.json") {
			t.Errorf("pending files: the download isn't off:\n%s", body)
		}
	})
}

// The Period group links keep ?days=, mark the current one with a tick
// and aria-current (a link is never pressed), and no tab is current; before a read the download
// button is off (the part that polls turns it on, out of band).
func TestReportPeriodSwitch(t *testing.T) {
	t.Parallel()

	base, _ := reportSite(t, nil)
	label := map[int]string{7: "Week", 30: "Month"}
	for _, days := range []int{3, 7, 14, 30} {
		_, body := getReport(t, noFollow(), fmt.Sprintf("%s/r/acme/app/report?days=%d", base, days))
		for _, n := range []int{7, 30} {
			cur := ""
			if n == days {
				cur = ` aria-current="true"`
			}
			want := fmt.Sprintf(`href="?days=%d"%s>%s</a>`, n, cur, label[n])
			if !strings.Contains(body, want) {
				t.Errorf("days=%d: no %q", days, want)
			}
		}
		// Week and Month only (#196); 3 and 14 days still open, with neither on.
		pressed := 0
		if label[days] != "" {
			pressed = 1
		}
		if got := strings.Count(body, `aria-current="true"`) - 1; got != pressed { // the period; one is the list's filter
			t.Errorf("days=%d: %d pressed, want %d", days, got, pressed)
		}
		// Nothing read yet: the button is off and says why (#3062).
		if !strings.Contains(body, `data-download="waiting"`) || !strings.Contains(body, `disabled aria-describedby="report-download-why">Download (JSON)</button>`) ||
			!strings.Contains(body, "reading from GitHub") || strings.Contains(body, "report.json") {
			t.Errorf("days=%d: the download isn't off before the read", days)
		}
		if strings.Contains(body, "hx-swap-oob") {
			t.Errorf("days=%d: the page itself swaps out of band", days)
		}
		if !strings.Contains(body, `aria-current="page">Report</a>`) {
			t.Errorf("days=%d: Report isn't the current tab", days)
		}
	}
}

// The sections come in the design's order (without a database the stats
// sections are one note), and what a later design adds isn't there.
func TestReportSectionOrder(t *testing.T) {
	t.Parallel()

	base, _ := reportSite(t, readyJob(&replay.Report{DefaultBranch: "main", HotFiles: []replay.HotFile{{Path: "go.mod", Pulls: 4, AvgOverlap: 2, MaxOverlap: 2}}}))
	_, body := getReport(t, noFollow(), base+"/r/acme/app/report")
	last := -1
	for _, s := range []string{"Back to Today", "<h1>Report</h1>", `aria-label="Period"`, `id="report-line"`, `id="feature-rp1"`,
		`id="numbers"`, "Updated ", `data-fold="everything-that-happened"`, `aria-label="Show"`, `id="download"`, "Download (JSON)", `data-fold="files-changed-together"`, "go.mod", "3 at once", `id="chart-main"`, `data-fold="tests-on-main"`} {
		i := strings.Index(body, s)
		if i < 0 || i < last {
			t.Fatalf("%q at %d, after %d", s, i, last)
		}
		last = i
	}
	for _, no := range []string{`id="change"`, `data-fold="where-the-time-went"`, `data-fold="wasted-work"`, `data-fold="usage"`, "Download everything"} {
		if strings.Contains(body, no) {
			t.Errorf("the page has %q, which a later design adds", no)
		}
	}
}

func addEvents(app *Server, es ...events.Event) {
	for _, e := range es {
		e.Repo = "acme/app"
		app.Events.Add(e)
	}
}

// Each filter shows its own events; the links work without script and
// say which is current; the part swaps only the list.
func TestReportFilters(t *testing.T) {
	t.Parallel()

	base, app := reportSite(t, readyJob(&replay.Report{DefaultBranch: "main"}))
	at := time.Now().Add(-time.Hour)
	addEvents(app,
		events.Event{At: at, Kind: events.PRMerged, PR: 11},
		events.Event{At: at, Kind: events.CIFailed, PR: 12, Detail: "tests"},
		events.Event{At: at, Kind: events.ClaimExpired, Task: "#13", Agent: "b1"},
		events.Event{At: at, Kind: events.MergeCheck, PR: 14, Detail: "failure"},
		events.Event{At: at, Kind: events.MergeCheck, PR: 15, Detail: "success"},
		events.Event{At: at, Kind: events.MainRed, Detail: "abc"},
		events.Event{At: at, Kind: events.Approved, PR: 16, Detail: "abc"},
		events.Event{At: at, Kind: events.Review, PR: 17, Agent: "r1", Detail: "changes_asked abc"},
		events.Event{At: at, Kind: events.ClaimGranted, Task: "#18", Agent: "b2"},
	)
	for _, tc := range []struct {
		show string
		in   []string
		out  []string
	}{
		{"", []string{"#11 merged", "Tests failed on #12", "#13 was given back", "#16", "#17", "took #18"}, nil},
		{"merged", []string{"Pull request #11 merged"}, []string{"#12", "#16", "#18"}},
		{"problems", []string{"Tests failed on #12", "#13 was given back", "tests on main started failing"}, []string{"#11", "#16", "#18"}},
		{"reviews", []string{"#16", "#17"}, []string{"#11", "#12", "#18"}},
		{"tasks", []string{"took #18"}, []string{"#11", "#12", "#16"}},
	} {
		for _, u := range []string{"/r/acme/app/report?days=7&show=" + tc.show, "/r/acme/app/report/activity?days=7&show=" + tc.show} {
			_, body := getReport(t, noFollow(), base+u)
			i := strings.Index(body, `id="all-body"`)
			if i < 0 {
				t.Fatalf("%s: no list", u)
			}
			list := body[i:]
			for _, w := range tc.in {
				if !strings.Contains(list, w) {
					t.Errorf("%s: no %q", u, w)
				}
			}
			for _, w := range tc.out {
				if strings.Contains(list, w) {
					t.Errorf("%s: has %q", u, w)
				}
			}
			if tc.show == "problems" && (strings.Contains(list, "#14") != true || strings.Contains(list, "#15")) {
				t.Errorf("%s: Mergepace's check counts only when it failed", u)
			}
			if got := strings.Count(list, `aria-current="true"`); got != 1 {
				t.Errorf("%s: %d filters pressed, want 1", u, got)
			}
		}
	}
	// The list alone has no page around it; the links work without script.
	_, part := get(t, noFollow(), base+"/r/acme/app/report/activity?days=3&show=merged")
	if strings.Contains(part, "<html") || !strings.Contains(part, `href="/r/acme/app/report?days=3&amp;show=reviews&amp;open=rp1#all"`) ||
		!strings.Contains(part, `hx-get="/r/acme/app/report/activity?days=3&amp;show=reviews"`) {
		t.Errorf("part:\n%s", part)
	}
	// An unknown filter is Everything.
	if _, body := get(t, noFollow(), base+"/r/acme/app/report/activity?show=x"); !strings.Contains(body, "#11 merged") && !strings.Contains(body, "Pull request #11 merged") {
		t.Errorf("show=x:\n%s", body)
	}
}

// "Show older" loads the next 50 and goes away when nothing older is held.
func TestReportShowOlder(t *testing.T) {
	t.Parallel()

	base, app := reportSite(t, readyJob(&replay.Report{DefaultBranch: "main"}))
	at := time.Now().Add(-time.Hour)
	for i := 1; i <= 120; i++ {
		addEvents(app, events.Event{At: at.Add(time.Duration(i) * time.Second), Kind: events.PRMerged, PR: i})
	}
	count := func(u string) (int, string) {
		_, body := getReport(t, noFollow(), base+u)
		return strings.Count(body, `<li><span class="when">`), body
	}
	n, body := count("/r/acme/app/report/activity?days=7")
	if n != 50 || !strings.Contains(body, "Show older") || !strings.Contains(body, `href="/r/acme/app/report?days=7&amp;limit=100&amp;open=rp1#all"`) ||
		!strings.Contains(body, `hx-get="/r/acme/app/report/activity?days=7&amp;limit=100"`) {
		t.Fatalf("first 50: %d\n%s", n, body)
	}
	if !strings.Contains(body, "#120") || strings.Contains(body, "#70 ") {
		t.Errorf("newest first, 50 of them:\n%s", body)
	}
	if n, body = count("/r/acme/app/report?days=7&limit=100"); n != 100 || !strings.Contains(body, "Show older") {
		t.Errorf("next 50: %d", n)
	}
	n, body = count("/r/acme/app/report?days=7&limit=150")
	if n != 120 || strings.Contains(body, "Show older") {
		t.Errorf("all 120: %d, button %v", n, strings.Contains(body, "Show older"))
	}
	// A filter starts over at 50, and a silly limit is the first 50.
	if n, _ = count("/r/acme/app/report/activity?limit=-5"); n != 50 {
		t.Errorf("limit=-5: %d", n)
	}
}

// "Try again" starts a new read once the last one failed, and only from a
// page's own request; a plain visit starts nothing.
func TestReportTryAgain(t *testing.T) {
	t.Parallel()

	base, app := reportSite(t, &job{Started: time.Now(), Done: true, Err: readfail.Text(context.Background(), errors.New("x"), "GitHub")})
	app.runReport = func(j *job) { // reads nothing
		app.mu.Lock()
		j.Progress = "Reading CI runs"
		app.mu.Unlock()
	}
	jobs := func() int {
		app.mu.Lock()
		defer app.mu.Unlock()
		return len(app.jobs)
	}
	get(t, noFollow(), base+"/r/acme/app/report/part?days=7&full=1&retry=1") // no HX-Request
	if jobs() != 1 {
		t.Fatalf("a plain request started a read: %d jobs", jobs())
	}
	req, _ := http.NewRequest(http.MethodGet, base+"/r/acme/app/report/part?days=7&full=1&retry=1", nil)
	req.Header.Set("HX-Request", "true")
	resp, err := noFollow().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if jobs() != 2 {
		t.Errorf("Try again started %d jobs, want 2 in all", jobs())
	}
}

// statsReport is the Report page of acme/app with a stored read, the stats
// in f (nil: no database) and the check on or off, as text.
func statsReport(t *testing.T, f *fakeStats, checkOn bool, days int) string {
	t.Helper()
	j := readyJob(&replay.Report{DefaultBranch: "main"})
	j.Days = days
	base, app := reportSite(t, j)
	app.DocsBase = "https://docs.example"
	app.Now = func() time.Time { return statsNow }
	app.keepRequire("acme/app", requireEntry{state: "no", at: statsNow}) // known, so the Report may suggest requiring it
	if f != nil {
		app.Usage = f
	}
	if checkOn {
		app.App = ghapp.New(1, testAppKey(t), "http://127.0.0.1:1")
	}
	_, body := getReport(t, noFollow(), fmt.Sprintf("%s/r/acme/app/report?days=%d", base, days))
	return html.UnescapeString(body)
}

// inOrder fails the test unless every text is in body, one after another.
func inBodyOrder(t *testing.T, body string, texts ...string) {
	t.Helper()
	last := -1
	for _, s := range texts {
		i := strings.Index(body, s)
		if i < 0 || i < last {
			t.Fatalf("%q at %d, after %d in:\n%s", s, i, last, body)
		}
		last = i
	}
}

func readRows(t *testing.T, f *fakeStats, repo string, days int) statsRows {
	t.Helper()
	from, to := statsPeriod(days, statsNow)
	rows, err := readStatsRows(context.Background(), f, []string{repo}, from, to, statsNow)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

// The Overview's "You can change" shows the button that opens a pull request
// only to someone who may change the setup; a reader sees the guide link
// instead (the server's refusal of the press stays, in the setup tests).
func TestOverviewHidesOpenAPullRequestFromReaders(t *testing.T) {
	t.Parallel()
	_, app, _ := starterApp(t, "admin")
	app.ChangeHost = newFakeChanges(map[string]string{})
	app.DocsBase = "https://docs.example/docs"
	app.suggestionViews(ciReport(), true) // starts the read behind the button
	settleBackground(t, app)
	render := func(canChange bool) string {
		t.Helper()
		var b bytes.Buffer
		d := historyData{Repo: "acme/app", Days: 7, CanChange: canChange, Job: &job{Done: true, Report: ciReport()}}
		if err := app.pageTemplates("repo").ExecuteTemplate(&b, "history", d); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	if page := render(true); !strings.Contains(page, `action="/r/acme/app/setup/ci-first-step"`) || !strings.Contains(page, "Open a pull request") {
		t.Errorf("an admin should see the button:\n%s", page)
	}
	page := render(false)
	if strings.Contains(page, "ci-first-step") || strings.Contains(page, "Open a pull request") || !strings.Contains(page, "See how") {
		t.Errorf("a reader should see only the guide link:\n%s", page)
	}
}

// The weekly review counts every time main broke in the week from the saved
// events: memory holds only a busy repository's newest few hours.
func TestWeeklyReviewCountsSavedBreaks(t *testing.T) {
	t.Parallel()
	now, f := statsNow, twoReposTwoDays()
	var saved []events.Event
	for _, h := range []time.Duration{120, 60} {
		saved = append(saved,
			events.Event{Kind: events.MainRed, Repo: "acme/app", At: now.Add(-h * time.Hour)},
			events.Event{Kind: events.MainGreen, Repo: "acme/app", At: now.Add(-(h - 2) * time.Hour)})
	}
	app := statsPage(t, f)
	app.Now = func() time.Time { return now }
	app.Usage = savedMain{fakeStats: f, main: saved}
	w, ok := app.weeklyReview(t.Context(), "acme/app", false, func(h string) string { return h })
	if !ok {
		t.Fatal("no weekly review")
	}
	got := ""
	for _, r := range w.Numbers {
		if r.Label == "Times main went red" {
			got = r.This
		}
	}
	// A week counted from fewer days adds " (may be low)".
	if !strings.HasPrefix(got, "2") {
		t.Errorf("times main went red %q, want 2: %+v", got, w.Numbers)
	}
}
