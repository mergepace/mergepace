package web

import (
	"html"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/replay"
	"github.com/mergepace/mergepace/internal/stats"
)

// the 12 Dec episodes: one fixed by a pull request, one that passed on a
// re-run, one that Mergepace reverted, as events of one afternoon.
func redDec12(at func(h, m int) time.Time) []events.Event {
	return []events.Event{
		{Kind: events.MainRed, At: at(8, 0), PR: 41, Detail: "aaaaaaaaaaaa1"},
		{Kind: events.PRMerged, At: at(8, 40), PR: 42},
		{Kind: events.MainGreen, At: at(9, 0), Detail: "bbbbbbbbbbbb1"},
		{Kind: events.MainRed, At: at(11, 0), Detail: "cccccccccccc1"},
		{Kind: events.MainGreen, At: at(11, 30), Detail: "cccccccccccc1"},
		{Kind: events.PRRerunAfterMain, At: at(11, 31), PR: 50},
		{Kind: events.MainRed, At: at(14, 0), PR: 60, Detail: "dddddddddddd1"},
		{Kind: events.AutoReverted, At: at(14, 20), PR: 60},
		{Kind: events.MainGreen, At: at(14, 40), Detail: "eeeeeeeeeeee1"},
	}
}

// The Report lists each red episode with its cause in plain words, the
// episodes per week, the flaky share and the time to green, from saved events.
func TestReportShowsMainRedEpisodes(t *testing.T) {
	t.Parallel()
	day := statsNow.AddDate(0, 0, -1)
	at := func(h, m int) time.Time {
		return time.Date(day.Year(), day.Month(), day.Day(), h, m, 0, 0, time.UTC)
	}
	body := reportWithFlaky(t, redDec12(at)...)
	for _, want := range []string{
		`<span id="mainred">Time the default branch was broken`, "3 times",
		"Tests on the default branch failed 3 times in this period.",
		"33% passed on a re-run (flaky).",
		"The usual time until the tests passed again was 40 min.",
		"Fixed by a pull request", "Passed on a re-run", "Mergepace reverted the merge",
		"#60", "Time the default branch was broken, by day",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("no %q in:\n%s", want, body)
		}
	}
}

// A repository whose main stayed green has no section.
func TestReportNoMainRedSection(t *testing.T) {
	t.Parallel()
	body := reportWithFlaky(t)
	if strings.Contains(body, `id="mainred"`) {
		t.Error("the Main red time section shows with no red episode")
	}
}

// The episodes' causes, the numbers per week and the cap, with no page.
func TestReportMainRedFor(t *testing.T) {
	t.Parallel()
	now := statsNow
	at := func(h, m int) time.Time {
		return time.Date(now.Year(), now.Month(), now.Day(), h, m, 0, 0, time.UTC).AddDate(0, 0, -1)
	}
	eps := stats.MainRedEpisodes(redDec12(at), now)
	from, to := statsPeriod(7, now)
	v := reportMainRedFor(eps, from, to, now)
	if v == nil || len(v.Rows) != 3 {
		t.Fatalf("section = %+v, want 3 rows", v)
	}
	want := []string{"Mergepace reverted the merge", "Passed on a re-run", "Fixed by a pull request"} // newest first
	for i, r := range v.Rows {
		if r.Cause != want[i] {
			t.Errorf("row %d cause = %q, want %q", i, r.Cause, want[i])
		}
	}
	if v.Rows[2].Lasted != "1 h" || v.Rows[0].Commit != "#60" || v.Rows[1].Held != "1" {
		t.Errorf("rows = %+v", v.Rows)
	}
	cell := string(v.Table().Rows[0][0])
	if !strings.Contains(cell, "<time datetime=\""+v.Rows[0].Started.UTC().Format(time.RFC3339)+"\">") || !strings.Contains(cell, " UTC</time>") {
		t.Errorf("Started cell = %q, want a when time with a UTC fallback", cell)
	}
	if reportMainRedFor(eps, from.AddDate(0, 0, -30), from.AddDate(0, 0, -20), now) != nil {
		t.Error("a period with no episode has a section")
	}
	var w stats.Week
	fillRed(&w, eps, from, to, now)
	if w.RedEpisodes != 3 || w.RedToGreen != 40*time.Minute {
		t.Errorf("week = %+v", w)
	}
}

// The weekly review fills the new red rows from saved events.
func TestWeeklyReviewShowsRedEpisodes(t *testing.T) {
	t.Parallel()
	app := statsPage(t, twoReposTwoDays())
	app.Now = func() time.Time { return statsNow }
	at := func(h, m int) time.Time {
		return time.Date(statsNow.Year(), statsNow.Month(), statsNow.Day(), h, m, 0, 0, time.UTC).AddDate(0, 0, -1)
	}
	for _, e := range redDec12(at) {
		e.Repo = "acme/app"
		app.Events.Add(e)
	}
	w, ok := app.weeklyReview(t.Context(), "acme/app", false, func(h string) string { return h })
	if !ok {
		t.Fatal("the week can't be read")
	}
	got := map[string]string{}
	for _, r := range w.Numbers {
		got[r.Label] = r.This
	}
	// A week counted from fewer days adds " (may be low)".
	for label, want := range map[string]string{"Times main went red": "3", "Of those, passed on re-run (flaky)": "33%", "Median time to green": "40 min"} {
		if !strings.HasPrefix(got[label], want) {
			t.Errorf("%s = %q, want %q", label, got[label], want)
		}
	}
}

// The section comes from saved events: with a git host that never answers,
// the Report still shows it.
func TestReportMainRedNeverWaitsOnTheHost(t *testing.T) {
	t.Parallel()
	base, app := reportSite(t, readyJob(&replay.Report{DefaultBranch: "main"}))
	app.Now = func() time.Time { return statsNow }
	app.Usage = twoReposTwoDays()
	stuck := make(chan struct{})
	ghe := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-stuck:
		}
	}))
	t.Cleanup(ghe.Close)
	t.Cleanup(func() { close(stuck) })
	app.App = ghapp.New(1, testAppKey(t), ghe.URL+"/api/v3")
	day := statsNow.AddDate(0, 0, -1)
	at := func(h, m int) time.Time { return time.Date(day.Year(), day.Month(), day.Day(), h, m, 0, 0, time.UTC) }
	for _, e := range redDec12(at) {
		e.Repo = "acme/app"
		app.Events.Add(e)
	}
	_, body := getReport(t, noFollow(), base+"/r/acme/app/report?days=7")
	if !strings.Contains(html.UnescapeString(body), "Fixed by a pull request") {
		t.Errorf("no episodes with a host that never answers:\n%s", body)
	}
}
