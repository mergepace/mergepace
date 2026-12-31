package web

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/replay"
	"github.com/mergepace/mergepace/internal/store"
)

// The tests-on-main strip has a cell per day, red where a failing stretch
// touched it, and the sentence carries the same.
func TestReportTestsOnMain(t *testing.T) {
	t.Parallel()

	// The period ends now: a report that ended long ago isn't shown as
	// current (#104).
	from := time.Now().UTC().Truncate(24 * time.Hour).Add(-3 * 24 * time.Hour)
	rep := &replay.Report{DefaultBranch: "main", From: from, To: from.Add(3 * 24 * time.Hour),
		RedMain: []replay.Window{{Workflow: "tests", From: from.Add(30 * time.Hour), To: from.Add(31 * time.Hour)}, {Workflow: "lint", From: from.Add(60 * time.Hour), To: from.Add(70 * time.Hour), Ongoing: true}}}
	base, _ := reportSite(t, readyJob(rep))
	_, body := getReport(t, noFollow(), base+"/r/acme/app/report")
	if !strings.Contains(body, `<div class="daystrip" aria-hidden="true"><span class="ok"></span><span class="red"></span><span class="red"></span></div>`) {
		t.Errorf("strip:\n%s", body)
	}
	if !strings.Contains(body, "Failing: tests, ") || !strings.Contains(body, " and lint, ") || !strings.Contains(body, "(still failing)") || !strings.Contains(body, "Passing") {
		t.Errorf("sentence or legend:\n%s", body)
	}
	if got := dayCells(&replay.Report{From: from, To: from.Add(25 * time.Hour)}, nil); len(got) != 2 {
		t.Errorf("a period of 25 hours has %d cells, want 2", len(got))
	}
}

// Nothing stored for the week isn't "main was fine": the tile is "–" (#2775).
func TestMainTotalsForNothingStored(t *testing.T) {
	t.Parallel()
	f := newFakeStats()
	app := statsPage(t, f)
	if _, ok := app.mainTotalsFor(context.Background(), "acme/app", weekDays); ok {
		t.Error("a week with no stored days reads as zero merges that broke main")
	}
	f.days = []store.StatsDay{{Repo: "acme/app", Day: day(11), MainBreaks: 2}}
	if t2, ok := app.mainTotalsFor(context.Background(), "acme/app", weekDays); !ok || t2.Merges != 2 {
		t.Errorf("stored days: %+v %v", t2, ok)
	}
}

// The Overview says how long main's tests failed once (#2923): "This
// week" gives the stored time, from the same function as the Report's
// Wasted work, with a hint saying what it measures; the "Last N days"
// summary has no failing-tests tile of its own, red or not.
func TestOverviewMainFailingOnce(t *testing.T) {
	t.Parallel()

	app, _ := tokenServer(t)
	now := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	app.Now = func() time.Time { return now }
	f := newFakeStats()
	f.days = []store.StatsDay{{Repo: "acme/app", Day: now.Add(-24 * time.Hour), MainBreaks: 10, MainRedSeconds: 19800, MainRedSecondsAfterMerge: 15120}}
	app.Usage = f

	var b bytes.Buffer
	if err := app.pageTemplates("repo").ExecuteTemplate(&b, "thisweek", app.weekFor(context.Background(), "acme/app")); err != nil {
		t.Fatal(err)
	}
	week := b.String()
	// Main's tests are one headline number, "Main was working", that opens the
	// Report's part on main; the hours stay on the Report.
	if !strings.Contains(week, `<a href="/r/acme/app/report?days=7&amp;open=rp3#mainred">Main was working</a>`) || strings.Contains(week, "main was broken") {
		t.Errorf("This week:\n%s", week)
	}
	// The Report's Wasted work says the same time, from the same numbers.
	from, to := statsPeriod(weekDays, now)
	rows, err := readStatsRows(context.Background(), f, []string{"acme/app"}, from, to, now)
	if err != nil {
		t.Fatal(err)
	}
	wasted := reportWastedLines(sumStats([]string{"acme/app"}, weekDays, now, rows, statsFacts{}).Wasted, 0, 0)
	if !slices.Contains(wasted, "10 merges broke the tests on main; main's tests failed for 4 h 12 min after them.") {
		t.Errorf("Wasted work: %v", wasted)
	}

	// "Last 7 days" from the code host's runs: no second total.
	rep := &replay.Report{Repo: "acme/app", DefaultBranch: "main", From: now.Add(-7 * 24 * time.Hour), To: now, PullsMerged: 3,
		RedMain: []replay.Window{{Workflow: "tests", From: now.Add(-6 * time.Hour), To: now.Add(-30 * time.Minute)}}, RedMainHours: 5.5}
	b.Reset()
	if err := app.pageTemplates("repo").ExecuteTemplate(&b, "history", historyData{Repo: "acme/app", Days: 7, Job: &job{Done: true, Report: rep}}); err != nil {
		t.Fatal(err)
	}
	hist := b.String()
	if strings.Contains(hist, "was red") || strings.Contains(hist, "bad") || !strings.Contains(hist, "pull requests merged") || !strings.Contains(hist, "of CI runs cancelled") {
		t.Errorf("Last 7 days:\n%s", hist)
	}
}

// The replay's failing-tests tile is red only while main is still failing
// at the end of the period, not for failing time that is over (#2923).
func TestReplayFailingTileRedOnlyNow(t *testing.T) {
	t.Parallel()

	app, err := New(nil, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	from := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	render := func(ongoing bool) string {
		t.Helper()
		rep := &replay.Report{Repo: "acme/app", DefaultBranch: "main", From: from, To: from.Add(48 * time.Hour), RedMainHours: 5.5,
			RedMain: []replay.Window{{Workflow: "tests", From: from.Add(time.Hour), To: from.Add(6*time.Hour + 30*time.Minute), Ongoing: ongoing}}}
		var b bytes.Buffer
		if err := app.pageTemplates("replay").ExecuteTemplate(&b, "summary", rep); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	if b := render(false); strings.Contains(b, `class="tile bad"`) || !strings.Contains(b, "main was red") {
		t.Errorf("passing now, but red:\n%s", b)
	}
	if b := render(true); !strings.Contains(b, `class="tile bad"`) || !strings.Contains(b, "; still failing") {
		t.Errorf("failing now, not red:\n%s", b)
	}
}

// The Report's Numbers and More agree with Today on how long main failed
// (the stored days, not the code host's runs), and "Updated" is when the
// stored numbers were worked out, not when an old read began (#5651).
func TestReportMainFailingAndUpdated(t *testing.T) {
	t.Parallel()

	from := day(10)
	rep := &replay.Report{DefaultBranch: "main", From: from, To: from.Add(3 * 24 * time.Hour), RedMainHours: 10,
		RedMain: []replay.Window{{Workflow: "tests", From: from.Add(2 * time.Hour), To: from.Add(12 * time.Hour)}}}
	j := readyJob(rep)
	j.Started = statsNow.Add(-9 * 24 * time.Hour)
	base, app := reportSite(t, j)
	app.Now = func() time.Time { return statsNow }
	f := newFakeStats()
	f.days = []store.StatsDay{
		{Repo: "acme/app", Day: day(11), MainRedSeconds: 7200},
		{Repo: "acme/app", Day: day(12), MainRedSeconds: 5760},
		{Repo: "acme/app", Day: day(12), Agent: "builder-a", MainRedSeconds: 99999},
	}
	app.Usage = f
	_, body := getReport(t, noFollow(), base+"/r/acme/app/report")
	if !strings.Contains(body, "3 h 36 min failing") || strings.Contains(body, "10 h failing") {
		t.Errorf("tests on main total:\n%s", body)
	}
	if want := `datetime="` + statsNow.Format(time.RFC3339) + `">` + whenText(statsNow); !strings.Contains(body, want) {
		t.Errorf("want %q in:\n%s", want, body)
	}
	if got := mainRedIn(f.days); got != 216*time.Minute {
		// 7200 + 5760 seconds = 3 h 36 min.
		t.Errorf("mainRedIn = %v", got)
	}
}
