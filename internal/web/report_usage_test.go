package web

import (
	"context"
	"errors"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/replay"
	"github.com/mergepace/mergepace/internal/store"
)

// fakeReportUsage is the stats rows with the usage rollups the Report's
// Usage section reads.
type fakeReportUsage struct {
	*fakeStats
	udays  []store.UsageDay
	utasks []store.UsageTask
	upulls []store.UsagePull
	uerr   error
}

func (f *fakeReportUsage) UsageDays(_ context.Context, repos []string, from, to time.Time) ([]store.UsageDay, error) {
	if f.uerr != nil {
		return nil, f.uerr
	}
	return filter(f.fakeStats, f.udays, repos, func(d store.UsageDay) (string, bool) { return d.Repo, inDays(d.Day, from, to) }), nil
}

func (f *fakeReportUsage) UsageTasks(_ context.Context, repos []string, from, to time.Time) ([]store.UsageTask, error) {
	return filter(f.fakeStats, f.utasks, repos, func(k store.UsageTask) (string, bool) {
		return k.Repo, !k.Taken.Before(from) && k.Taken.Before(to.AddDate(0, 0, 1))
	}), nil
}

func (f *fakeReportUsage) UsagePulls(_ context.Context, _ string, prs []int) ([]store.UsagePull, error) {
	if f.uerr != nil {
		return nil, f.uerr
	}
	var out []store.UsagePull
	for _, p := range f.upulls {
		if slices.Contains(prs, p.PR) {
			out = append(out, p)
		}
	}
	return out, nil
}

func fptr(v float64) *float64 { return &v }

func iptr(v int64) *int64 { return &v }

// usageRows is twoReposTwoDays with usage: acme/app's merged pull
// requests 10, 12 and 14 by a standard task each and 16 by a strong one
// (16's runs didn't all report), builder-a and the reviewer with usage,
// and builder-b with runs that didn't report.
func usageRows() *fakeReportUsage {
	f := &fakeReportUsage{fakeStats: twoReposTwoDays()}
	tasks := map[int]string{10: "#1", 12: "#2", 14: "#3", 16: "#4"}
	for i := range f.pulls {
		if t, ok := tasks[f.pulls[i].PR]; ok && f.pulls[i].Repo == "acme/app" {
			f.pulls[i].Task = t
		}
	}
	f.days = append(f.days,
		store.StatsDay{Repo: "acme/app", Day: day(12), Agent: "builder-a", TasksTaken: 4, PRs: 4, Merged: 4, Runs: 6},
		store.StatsDay{Repo: "acme/app", Day: day(12), Agent: "reviewer", Reviews: 4, ReviewerRuns: 4, Runs: 4},
		store.StatsDay{Repo: "acme/app", Day: day(12), Agent: "builder-b", TasksTaken: 1, Runs: 2},
	)
	f.udays = []store.UsageDay{
		{Repo: "acme/app", Day: day(12), Agent: "builder-a", Role: "builder", Tier: "standard", Usage: fptr(800000), RunsReported: 6},
		{Repo: "acme/app", Day: day(12), Agent: "reviewer", Role: "reviewer", Tier: "standard", Usage: fptr(200000), RunsReported: 4},
		{Repo: "acme/app", Day: day(12), Agent: "builder-b", Role: "builder", Tier: "standard", RunsNotKnown: 2},
		// The repository's row: thrown-away usage, never usage.
		{Repo: "acme/app", Day: day(12), ThrownAway: map[string]float64{"did_nothing": 100000, "given_back": 150000}},
		// Another repository's usage is not counted.
		{Repo: "acme/web", Day: day(12), Agent: "builder-z", Usage: fptr(9e6), RunsReported: 9},
	}
	f.utasks = []store.UsageTask{
		{Repo: "acme/app", Task: "#1", Round: 1, Taken: day(11), Tier: "standard", Seconds: iptr(600)},
		{Repo: "acme/app", Task: "#2", Round: 1, Taken: day(11), Tier: "standard", Seconds: iptr(1200)},
		{Repo: "acme/app", Task: "#3", Round: 1, Taken: day(12), Tier: "standard", Seconds: iptr(1800)},
		{Repo: "acme/app", Task: "#4", Round: 1, Taken: day(12), Tier: "strong", Seconds: iptr(3600)},
		// Taken before the period: its tier counts, not as a task taken.
		{Repo: "acme/app", Task: "#5", Round: 1, Taken: day(1), Tier: "light"},
	}
	f.upulls = []store.UsagePull{
		{PR: 10, Usage: fptr(100000), ReviewRounds: 0},
		{PR: 12, Usage: fptr(200000), ReviewRounds: 1},
		{PR: 14, Usage: fptr(600000), ReviewRounds: 2},
		{PR: 16, ReviewRounds: 1},
	}
	return f
}

// usageReport is the Report of acme/app over 7 days with f's rows,
// without sign-in (whoever runs the server sees usage).
func usageReport(t *testing.T, f *fakeReportUsage) string {
	t.Helper()
	j := readyJob(&replay.Report{DefaultBranch: "main"})
	base, app := reportSite(t, j)
	app.Now = func() time.Time { return statsNow }
	app.Usage = f
	_, body := getReport(t, noFollow(), base+"/r/acme/app/report?days=7")
	return html.UnescapeString(body)
}

// The Usage section comes before Wasted work, with the explanation line, the
// four numbers each with what it covers, and the tier comparison; the
// Agents table gains Usage.
func TestReportUsageSection(t *testing.T) {
	t.Parallel()

	body := usageReport(t, usageRows())
	inBodyOrder(t, body, `<span id="agents-title">Agents`, `<span id="usage-title">Usage`, "about 1M tokens",
		"Usage is a weighted count of tokens, so it won't match your agent's own number.",
		`<span class="lbl">Usage in all</span>`, "from 10 of 12 runs; 2 not known (7–13 Nov)",
		"On work thrown away", "25% of usage",
		"Runs not known", "2 of 12", "These agents don't report usage",
		"Light, standard and strong agents compared", `Usage per merged</th><th scope="col">Usual time to merge`,
		`<span id="waste">Wasted work`)
	// The six headline numbers have no tokens: they stay in Usage.
	if strings.Contains(body, `data-number="tokens"`) {
		t.Errorf("Numbers still has the tokens per merged pull request:\n%s", body)
	}
	for _, want := range []string{
		// Standard: 3 tasks taken, 3 merged, (0+1+2)/3 rounds, 300k each, 20 min usually.
		"Standard<br><span class=\"hint\">For most tasks</span></th><td>3</td><td>3</td><td>1.0</td><td>about 300k</td><td>20 min</td>",
		// Strong: 16's runs didn't all report, so its usage isn't known (never 0).
		"Strong<br><span class=\"hint\">For big or risky tasks</span></th><td>1</td><td>1</td><td>1.0</td><td>not known</td><td>1 h</td>",
		`<th scope="col">Given back</th><th scope="col">Usage</th><th scope="col">Reviews</th>`,
		"<td>800k · about 200k per merged, wasted work included</td>",
		"<td>200k · about 50k per review</td>",
		"<td>not known</td>",
		"Usage is the total (the rows add up to Usage in all, in Tokens)",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("no %q in:\n%s", want, body)
		}
	}
	// Light: no task taken in the period and nothing merged: no row.
	for _, no := range []string{"Light<br>", "9M", "No agent reports its usage here yet"} {
		if strings.Contains(body, no) {
			t.Errorf("page says %q", no)
		}
	}
}

// no_usage_reports: no run reported usage, so the section says how to set
// up the reports instead of numbers, and agents' usage is "not known".
func TestReportUsageNoReports(t *testing.T) {
	t.Parallel()

	f := usageRows()
	f.udays = []store.UsageDay{{Repo: "acme/app", Day: day(12), Agent: "builder-a", RunsNotKnown: 6}}
	body := usageReport(t, f)
	for _, want := range []string{
		"No agent reports its usage here yet.",
		`<a class="button ui-act" href="/settings?repo=acme/app&open=setup#setup-usage_report">Set up usage reports</a>`,
		"<td>not known</td>",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("no %q in:\n%s", want, body)
		}
	}
	for _, no := range []string{`<span class="lbl">Usage in all</span>`, "Light, standard and strong agents compared"} {
		if strings.Contains(body, no) {
			t.Errorf("page says %q", no)
		}
	}
}

// Rows that can't be read say so, and the Agents table has no Usage column.
func TestReportUsageFailed(t *testing.T) {
	t.Parallel()

	f := usageRows()
	f.uerr = errors.New("down")
	body := usageReport(t, f)
	if !strings.Contains(body, "Usage couldn't be read just now. Reload in a minute.") {
		t.Errorf("no failed note in:\n%s", body)
	}
	if strings.Contains(body, `<th scope="col">Usage</th>`) || strings.Contains(body, "Usage in all") {
		t.Errorf("usage drawn though it couldn't be read:\n%s", body)
	}
}

// Without a store of usage rollups there is no Usage section and no column.
func TestReportUsageWithoutStore(t *testing.T) {
	t.Parallel()

	body := statsReport(t, twoReposTwoDays(), true, 7)
	if strings.Contains(body, `id="usage"`) || strings.Contains(body, `<th scope="col">Usage</th>`) {
		t.Errorf("usage drawn without a store of usage:\n%s", body)
	}
}

// A merged pull request whose task's tier isn't known is left out of the
// comparison, and the note says so; with one tier the note names it.
func TestReportUsageTierNote(t *testing.T) {
	t.Parallel()

	f := usageRows()
	f.utasks = slices.DeleteFunc(f.utasks, func(k store.UsageTask) bool { return k.Task == "#4" })
	body := usageReport(t, f)
	for _, want := range []string{
		"Only standard agents ran in this period.",
		"1 merged pull request has no known kind of agent and is left out.",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("no %q in:\n%s", want, body)
		}
	}
}

// Who sees usage: with sign-in, the Usage section's numbers and the
// Agents table's Usage column show to people with write access and, on a
// private repository, to anyone who can see it (#4493); others see "Usage
// is shown to people with write access." and no numbers.
func TestReportUsageOnlyForWriters(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		perm  string
		shown bool
	}{{`{"push":true}`, true}, {`{"admin":true}`, true}, {`{"pull":true,"triage":true}`, false},
		{`{"pull":true},"private":true`, true}, {`{"pull":true},"private":false`, false}} {
		gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/login/oauth/access_token":
				io.WriteString(w, `{"access_token":"ghu_user","expires_in":28800}`)
			case "/user":
				io.WriteString(w, `{"login":"octo","id":1}`)
			case "/user/installations":
				io.WriteString(w, `{"installations":[{"id":7}]}`)
			case "/user/installations/7/repositories":
				io.WriteString(w, `{"repositories":[{"full_name":"acme/app","permissions":`+c.perm+`}]}`)
			case "/repos/acme/app":
				io.WriteString(w, `{"default_branch":"main"}`)
			default:
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(gh.Close)
		site, _, app := signinAppOn(t, gh)
		app.Now = func() time.Time { return statsNow }
		app.Usage = usageRows()
		j := readyJob(&replay.Report{DefaultBranch: "main"})
		j.Repo, j.ID, j.Days = "acme/app", "rj", 7
		app.mu.Lock()
		app.jobs[j.ID] = j
		app.mu.Unlock()
		browser, _ := signIn(t, site, "good")
		code, page := getReport(t, browser, site.URL+"/r/acme/app/report?days=7")
		page = html.UnescapeString(page)
		if code != http.StatusOK || !strings.Contains(page, `<span id="usage-title">Usage`) {
			t.Fatalf("%s: %d, no Usage section:\n%s", c.perm, code, page)
		}
		for _, s := range []string{"Usage in all", "about 1M tokens", `<th scope="col">Usage</th>`, "800k · about 200k per merged"} {
			if got := strings.Contains(page, s); got != c.shown {
				t.Errorf("%s: %q shown %v, want %v", c.perm, s, got, c.shown)
			}
		}
		if got := strings.Contains(page, "Usage is shown to people with write access."); got == c.shown {
			t.Errorf("%s: hidden note shown %v, want %v", c.perm, got, !c.shown)
		}
	}
}
