package web

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/replay"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/store"
)

// The last report is days old and a newer one is being read: the file waits
// for it, its changed files included, and the page's button is off and says
// why. When that read fails, the old report is offered again.
func TestDownloadWaitsForTheNewerReport(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 24, 15, 0, 0, 0, time.UTC)
	old := now.Add(-5 * 24 * time.Hour)
	j := readyJob(&replay.Report{Repo: "acme/app", DefaultBranch: "main", From: old.Add(-7 * 24 * time.Hour), To: old, PullsMerged: 144})
	j.Started = old
	base, app := reportSite(t, j)
	app.Now = func() time.Time { return now }
	newer := &job{ID: "newer", Repo: "acme/app", Days: 7, Started: now.Add(-time.Minute)}
	set := func(f func()) {
		app.mu.Lock()
		defer app.mu.Unlock()
		app.jobs["newer"] = newer
		f()
	}
	// check asks for the file and the page: offered or not, the same on both.
	check := func(when string, offered bool) {
		t.Helper()
		code, body := get(t, noFollow(), base+"/r/acme/app/report.json?days=7")
		if got := code == http.StatusOK; got != offered || !offered && code != http.StatusAccepted {
			t.Errorf("%s: the file answered %d %.80s", when, code, body)
		}
		_, page := getReport(t, noFollow(), base+"/r/acme/app/report?days=7")
		if got := strings.Contains(page, `days=7" download>`); got != offered {
			t.Errorf("%s: the button is on: %v, want %v", when, got, offered)
		}
		if got := strings.Contains(page, "reading the newest numbers from GitHub"); got == offered {
			t.Errorf("%s: the page says a newer read runs: %v", when, got)
		}
	}

	set(func() {})
	check("reading", false)
	set(func() { newer.Done, newer.Report = true, &replay.Report{Repo: "acme/app", To: now, FilesPending: true} })
	check("reading the changed files", false)
	set(func() { newer.Report, newer.Err = nil, "failed" })
	check("that read failed", true)
}

// The file's stats are the page's: for the days that end today though the
// report was made yesterday, main failing for as long as the page says, and
// a pull request known not to be open is never the one to merge first.
func TestDownloadSaysWhatThePageSays(t *testing.T) {
	t.Parallel()

	f := twoReposTwoDays()
	f.blockers = []store.StatsBlocker{{Repo: "acme/app", Day: day(12), Blocker: "pr:278", TasksWaited: 3, WaitedSeconds: 3 * 24 * 3600}}
	for i, ref := range []string{"#1", "#2", "#3"} {
		f.tasks = append(f.tasks, store.StatsTask{Repo: "acme/app", Task: ref, Round: 1, Seen: day(11).Add(time.Duration(i) * time.Minute), Blockers: []string{"pr:278"}})
	}
	for i := range f.pulls {
		f.pulls[i].Repo = "acme/app"
	}
	j := readyJob(&replay.Report{Repo: "acme/app", DefaultBranch: "main", To: statsNow.Add(-20 * time.Hour), FailingHours: 9})
	j.Started = statsNow
	base, app := reportSite(t, j)
	app.Now = func() time.Time { return statsNow }
	app.Usage = f
	app.App = ghapp.New(1, testAppKey(t), "http://127.0.0.1:1") // the check runs
	app.readReportFactsFn = func(context.Context, string) (reportFacts, bool) {
		return reportFacts{Roots: map[string]route.BlockerRoot{}, PullsKnown: true}, false
	}
	read := func() (hours float64, st statsAnswer) {
		t.Helper()
		_, body := get(t, noFollow(), base+"/r/acme/app/report.json?days=7")
		var out struct {
			Hours float64     `json:"default_branch_failing_hours"`
			Stats statsAnswer `json:"stats"`
		}
		if err := json.Unmarshal([]byte(body), &out); err != nil {
			t.Fatalf("%v in %s", err, body)
		}
		return out.Hours, out.Stats
	}
	read() // the first look reads the facts behind it
	app.WaitReportReads()
	hours, st := read()
	if hours != 1 {
		t.Errorf("main failing %v h, want the page's 1 h", hours)
	}
	if st.State != statsReady || st.To != statsNow.Format(time.DateOnly) {
		t.Errorf("stats %s to %s, want ready to today", st.State, st.To)
	}
	for _, sg := range st.Suggestions {
		if sg.ID == stats.SuggestWaitsOnTask {
			t.Errorf("asks for a pull request that isn't open: %s", sg.Sentence)
		}
	}
}
