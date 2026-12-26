package web

import (
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/setupcheck"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/store"
)

// The Report's Agents section: the rows kept by stable agent name (two
// start IDs of one agent are one row), accounts apart, and the code host's
// reviews on a line of their own.
func TestReportShowsAgentsTable(t *testing.T) {
	t.Parallel()

	f := twoReposTwoDays()
	var fast, slow stats.Histogram
	fast.Add(20 * time.Minute)
	slow.Add(20 * time.Minute)
	f.days = append(f.days,
		store.StatsDay{Repo: "acme/app", Day: day(11), Agent: "builder-a", TasksTaken: 2, TasksGivenBack: 1, PRs: 2, Merged: 1,
			ChangesAsked: 1, Runs: 4, RunsIdle: 1, RunsSilent: 1, TimeToMerge: fast},
		store.StatsDay{Repo: "acme/app", Day: day(12), Agent: "builder-a", TasksTaken: 1, PRs: 1, Merged: 1, ChangesAsked: 2,
			Runs: 2, TimeToMerge: slow},
		store.StatsDay{Repo: "acme/app", Day: day(12), Agent: "reviewer", Reviews: 5, ReviewerRuns: 3, Runs: 3},
		store.StatsDay{Repo: "acme/app", Day: day(12), Agent: "alice", Account: true, PRs: 1, Merged: 1, TimeToMerge: fast},
		// Another repository's agent is not shown.
		store.StatsDay{Repo: "acme/web", Day: day(12), Agent: "other-agent", PRs: 9},
	)
	f.host = []store.StatsHostReview{
		{Repo: "acme/app", Day: day(11), Account: "sjn", Approved: 10, ChangesAsked: 3},
		{Repo: "acme/app", Day: day(12), Account: "sjn", Approved: 4, ChangesAsked: 1},
	}
	body := statsReport(t, f, true, 7)
	// The chart "What each agent did" (#196) names the agents too; the
	// table is the Agents fold.
	if i := strings.Index(body, `data-fold="for-engineers"`); i >= 0 {
		body = body[i:]
	}
	inBodyOrder(t, body, `<span id="waste">Wasted work`, `<span id="agents-title">Agents`, `<th scope="col">Tasks taken`, "Changes asked, average",
		`<th scope="col">Did nothing`, `<th scope="col">Given back`, "builder-a", "Not through Mergepace", "alice", "Reviews on GitHub (by account, not by agent): sjn 14 approved, 4 changes asked.")
	// builder-a: 3 tasks, 3 pull requests, 2 merged, 1.5 changes asked on
	// average, 6 runs of which 2 did nothing, 1 given back.
	for _, want := range []string{
		"<th scope=\"row\">builder-a</th><td>3</td><td>3</td><td>2</td><td>1.5</td>",
		"<td>6</td><td>2 of 6</td><td>1</td><td>—</td>",
		"<th scope=\"row\">reviewer</th><td>—</td>",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("no %q in:\n%s", want, body)
		}
	}
	if strings.Contains(body, "other-agent") {
		t.Errorf("another repository's agent is shown")
	}
}

// #3246: stored names that differ only by start ID are one row with the
// plain name and the summed counts.
func TestReportAgentsGroupsByShownName(t *testing.T) {
	t.Parallel()

	f := twoReposTwoDays()
	f.days = slices.DeleteFunc(f.days, func(d store.StatsDay) bool { return d.Agent != "" || d.Account })
	f.days = append(f.days,
		store.StatsDay{Repo: "acme/app", Day: day(11), Agent: "octo/builder-a-s-c5c0a44389", TasksTaken: 1, PRs: 1, Runs: 1},
		store.StatsDay{Repo: "acme/app", Day: day(12), Agent: "octo/builder-a-s-7f3c01a9b2", TasksTaken: 2, PRs: 2, Runs: 2},
	)
	body := statsReport(t, f, true, 7)
	if i := strings.Index(body, `<span id="agents-title">`); i >= 0 {
		body = body[i:] // the Agents table, not the chart above it (#196)
	}
	if n := strings.Count(body, `<th scope="row">octo/builder-a</th>`); n != 1 {
		t.Fatalf("%d rows for octo/builder-a, want 1:\n%s", n, body)
	}
	if !strings.Contains(body, "<th scope=\"row\">octo/builder-a</th><td>3</td><td>3</td><td>0</td>") {
		t.Errorf("counts not summed:\n%s", body)
	}
	if strings.Contains(body, "-s-c5c0") || strings.Contains(body, "-s-7f3c") {
		t.Errorf("start ID on screen:\n%s", body)
	}
}

// Without agent rows the section says so, in the mockup's words.
func TestReportAgentsNoDataYet(t *testing.T) {
	t.Parallel()

	f := twoReposTwoDays()
	f.days = slices.DeleteFunc(f.days, func(d store.StatsDay) bool { return d.Agent != "" || d.Account })
	body := statsReport(t, f, true, 7)
	if !strings.Contains(body, "No agent has asked for work since counting started. Agents show here after their first request.") {
		t.Errorf("no empty state in:\n%s", body)
	}
}

// alertsRowOf is the Setup checker's security alerts row with n open.
func alertsRowOf(t *testing.T, n int) setupcheck.Row {
	t.Helper()
	for _, r := range setupcheck.Rows(setupcheck.Facts{Alerts: setupcheck.Yes, OpenAlerts: n, AlertSource: "Dependabot"}) {
		if r.Key == setupcheck.KeyAlerts {
			return r
		}
	}
	t.Fatal("no security alerts row")
	return setupcheck.Row{}
}

// #2667: the Setup page's open count shows only to people who may see the repository's alerts on
// the code host (write access or more, as All repositories, #343). A
// read-only viewer, or one whose access the repository list doesn't say
// (fail closed), gets a Setup row without the number. The Overview has no
// alerts number any more (#2928).
func TestAlertCountOnlyForWriters(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		perm  string // acme/app's permissions in the person's repository list
		shown bool
	}{{`{"push":true}`, true}, {`{"admin":true}`, true}, {`{"pull":true,"triage":true}`, false}, {"", false}} {
		gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/login/oauth/access_token":
				io.WriteString(w, `{"access_token":"ghu_user","expires_in":28800}`)
			case "/user":
				io.WriteString(w, `{"login":"octo","id":1}`)
			case "/user/installations":
				io.WriteString(w, `{"installations":[{"id":7}]}`)
			case "/user/installations/7/repositories":
				item := `{"full_name":"acme/app"`
				if c.perm != "" {
					item += `,"permissions":` + c.perm
				}
				io.WriteString(w, `{"repositories":[`+item+`}]}`)
			case "/repos/acme/app":
				io.WriteString(w, `{"default_branch":"main"}`)
			default:
				http.NotFound(w, r)
			}
		}))
		site, _, app := signinAppOn(t, gh)
		app.Setup = alertsSetup{"acme/app": {alertsRowOf(t, 3)}}
		browser, _ := signIn(t, site, "good")
		code, page := get(t, browser, site.URL+"/r/acme/app/today")
		if code != http.StatusOK || !strings.Contains(page, `<h2 id="week-title">This week</h2>`) {
			t.Fatalf("%s Overview: %d\n%s", c.perm, code, page)
		}
		if strings.Contains(page, "security alerts open") {
			t.Errorf("%s Overview: shows the security alerts number", c.perm)
		}
		code, page = get(t, browser, site.URL+"/settings?repo=acme/app&open=setup")
		if code != http.StatusOK || !strings.Contains(page, "Dependabot alerts are on.") {
			t.Fatalf("%s Setup: %d, doesn't say alerts are on:\n%s", c.perm, code, page)
		}
		if got := strings.Contains(page, "3 open."); got != c.shown {
			t.Errorf("%s Setup: count shown %v, want %v", c.perm, got, c.shown)
		}
	}
}
