package web

import (
	"context"
	"html"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/digest"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/operator"
	"github.com/mergepace/mergepace/internal/replay"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web/panels"
	"github.com/mergepace/mergepace/internal/web/weekrows"
)

// The Report is one question and seven rows; each opens its chart and its
// parts in a panel that keeps the period.
func TestReportIsSevenRows(t *testing.T) {
	t.Parallel()
	base, app := reportSite(t, nil)
	app.Usage = usageRows()
	_, page := get(t, noFollow(), base+"/r/acme/app/report?days=30")
	page = html.UnescapeString(page)
	inBodyOrder(t, page, "<h1>Report</h1>", "How did the week go, and what could be better?", `id="report-line"`, "What happened",
		`id="feature-rp1"`, `id="feature-rp2"`, `id="feature-rp3"`, `id="feature-rp4"`, `id="feature-rp5"`, "What could be better", `id="feature-rp6"`, `id="feature-rp7"`)
	for _, id := range weekrows.IDs {
		if !strings.Contains(page, `href="/r/acme/app/report?days=30&open=`+id+`"`) || !strings.Contains(page, `hx-get="/r/acme/app/panel/`+id+`?days=30"`) {
			t.Errorf("row %s doesn't keep the period", id)
		}
	}
	for _, no := range []string{`class="mp-bars"`, "<details"} {
		if strings.Contains(page[strings.Index(page, `id="report-body"`):strings.Index(page, `</main>`)], no) {
			t.Errorf("the page itself holds %s", no)
		}
	}
}

// What the Report shows is in the panel its links open: every part a message
// or a page leads to is there.
func TestReportPartsAreInTheirPanel(t *testing.T) {
	t.Parallel()
	body := usageReport(t, usageRows())
	parts := strings.Split(body, `<div id="panel"`)
	panels := parts[len(parts)-len(weekrows.IDs):]
	for i, id := range weekrows.IDs {
		for _, m := range regexp.MustCompile(` id="([a-z-]+)"`).FindAllStringSubmatch(panels[i], -1) {
			if to := weekrows.Of(m[1]); to != "" && to != id {
				t.Errorf("#%s is in %s, and its links open %s", m[1], id, to)
			}
		}
	}
	for part, id := range map[string]string{"numbers": "rp1", "all": "rp1", "download": "rp1", "time-fold": "rp2", "hot": "rp2", "red-main": "rp3", "agents": "rp4",
		"usage": "rp5", "waste-fold": "rp5", "change-fold": "rp7"} {
		if weekrows.Of(part) != id || !strings.Contains(panels[strings.Index("1234567", id[2:])], ` id="`+part+`"`) {
			t.Errorf("#%s isn't in %s", part, id)
		}
	}
}

// Without script a link opens the page with the panel in it, once.
func TestReportOpensWithAPanel(t *testing.T) {
	t.Parallel()
	base, _ := reportSite(t, nil)
	_, page := get(t, noFollow(), base+"/r/acme/app/report?days=30&open=rp5")
	if strings.Count(page, `id="report-panel"`) != 1 || !strings.Contains(page, `data-panel="rp5"`) || !strings.Contains(page, `data-self="/r/acme/app/panel/rp5?days=30"`) {
		t.Errorf("the panel isn't in the page:\n%s", page)
	}
	if !strings.Contains(html.UnescapeString(page), `hx-get="/r/acme/app/report/part?days=30&full=1&panel=rp5"`) {
		t.Error("the panel doesn't bring its own numbers")
	}
}

// With a git host that never answers, the Report shows its frame, its rows and
// what is saved at once, and a panel too.
func TestReportShowsItsFrameAtOnce(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	get(t, p.c, p.srv.URL+"/r/acme/app/report") // the person's access is known now
	next := p.app.GitHub.HTTP.Transport
	if next == nil {
		next = http.DefaultTransport
	}
	// A read that got here would wait until the test's own end.
	host := &hostFor{next: next, prefix: "/", answer: func(r *http.Request) (int, string) {
		<-r.Context().Done()
		return http.StatusGatewayTimeout, `{}`
	}}
	gh := *p.app.GitHub.HTTP
	gh.Transport = host
	settleBackground(t, p.app) // the page's own reads end before the server changes
	p.app.GitHub.HTTP = &gh
	code, page := get(t, p.c, p.srv.URL+"/r/acme/app/report?open=rp6")
	if code != http.StatusOK {
		t.Fatalf("the page: %d", code)
	}
	wantIn(t, "page", html.UnescapeString(page), "<h1>Report</h1>", `id="feature-rp1"`, `id="feature-rp7"`, "Reading the last 7 days", `data-panel="rp6"`)
	host.mu.Lock()
	defer host.mu.Unlock()
	if host.asked > 0 {
		t.Errorf("the page asked the code host %d times", host.asked)
	}
}

// roleRunStore is a launcher store that also counts what each role did.
type roleRunStore struct {
	LauncherStore
	runs map[string]int
}

func (s roleRunStore) RoleRuns(context.Context, string, time.Time) (map[string]int, error) {
	return s.runs, nil
}

// With saved runs for a role in the last 7 days its row says the count; with
// none saved for that role it says nothing about numbers.
func TestRowSaysWhatItDid(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	p.app.Launch.Store = roleRunStore{LauncherStore: p.app.Launch.Store, runs: map[string]int{string(launcher.RolePlanner): 4}}
	r, _ := http.NewRequest(http.MethodGet, "/", nil)
	v := &panelValues{s: p.app, r: r, ctx: r.Context(), sp: panelSpot{repo: "acme/app", base: "/r/acme/app"}}
	line := func(id string) string {
		f, ok := featureAt(id)
		if !ok {
			t.Fatalf("no feature %s", id)
		}
		row := panels.Row(f, v, v.sp.at(f))
		didRow(v, f, &row)
		return row.Line
	}
	if got := line("planner"); !strings.HasSuffix(got, "Started 4 times in the last 7 days.") {
		t.Errorf("the planner's row says %q", got)
	}
	for _, id := range []string{"builders", "reviewers", "security", "qa", "docs", "sorter", "improver"} {
		if got := line(id); strings.Contains(got, "days") || got == "" {
			t.Errorf("%s has no saved run, and its row says %q", id, got)
		}
	}
	// The page's own rows say it too.
	req := httptest.NewRequest(http.MethodGet, "/r/acme/app/agents", nil)
	page := &agentsPageView{}
	p.app.agentsRows(req.Context(), req, "acme/app", page)
	said := map[string]string{}
	// The jobs that are off are folded, so they are read from there too.
	for _, sec := range append(slices.Clone(page.Sections), page.OffJobs) {
		for _, row := range sec.Rows {
			said[row.ID] = row.Line
		}
	}
	if !strings.HasSuffix(said["feature-planner"], "Started 4 times in the last 7 days.") || strings.Contains(said["feature-qa"], "days") {
		t.Errorf("Agents says %q", said)
	}
}

// TestReportPassBrowser opens the Report with a week of numbers and each of its
// panels in a real browser, as TestPhonePassBrowser does every page.
func TestReportPassBrowser(t *testing.T) {
	if os.Getenv("MERGEPACE_E2E") != "1" {
		t.Skip("browser test: set MERGEPACE_E2E=1 (see e2e/README.md)")
	}
	t.Parallel()
	base, app := reportSite(t, readyJob(&replay.Report{DefaultBranch: "main", PullsOpened: 9, PullsMerged: 6}))
	app.Now = func() time.Time { return statsNow }
	app.Usage = usageRows()
	pages := []phonePage{{"Report week", "/r/acme/app/report?days=7", true}}
	for _, id := range weekrows.IDs {
		pages = append(pages, phonePage{"Report " + id, "/r/acme/app/report?days=7&open=" + id, true})
	}
	browserPass(t, base, pages)
}

// The same for Cases and the panels over it.
func TestCasesPassBrowser(t *testing.T) {
	if os.Getenv("MERGEPACE_E2E") != "1" {
		t.Skip("browser test: set MERGEPACE_E2E=1 (see e2e/README.md)")
	}
	t.Parallel()
	app, site := adminApp(t, &fakeOrgList{}, &fakeOrgDeletes{rows: map[string]store.OrgDelete{}})
	now := time.Now()
	app.Launch.Store = &fakePeopleDB{fakeOperatorDB{adminDB: app.Launch.Store.(adminDB), cases: []store.OperatorCase{
		{ID: 5, Source: operator.Error, Title: "A background job keeps failing", Opened: now.Add(-36 * time.Hour)},
		{ID: 6, Owner: "acme", Source: operator.Stuck, Cause: "changes_not_fixed", Opened: now.Add(-5 * time.Hour), Places: []store.OperatorPlace{{Repo: "acme/app", Ref: "#4", Since: now.Add(-4 * time.Hour)}}},
	}}}
	browserPass(t, site.URL, []phonePage{{"Cases", "/admin", false}, {"Cases case", "/admin/case/6", false}, {"Cases people", "/admin/people", false},
		{"Cases person", "/admin/person/2", false}, {"Cases log", "/admin/log", false}, {"Cases server", "/admin/server", false}, {"Cases weak spots", "/admin/weak-spots", false}, {"Cases workspaces", "/admin/workspaces", false}})
}

// Every part the app links to, by weekrows.At or by a headline number, is in a
// panel: no link leads to the Report with nothing open.
func TestReportLinksNameAPart(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	var used []string
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range regexp.MustCompile(`weekrows\.At\(.*?, "([a-z-]+)"\)`).FindAllStringSubmatch(string(b), -1) {
			used = append(used, m[1])
		}
	}
	if len(used) < 6 {
		t.Fatalf("only %d links found: %q", len(used), used)
	}
	for _, key := range []string{digest.HeadlineMerged, digest.HeadlineReady, digest.HeadlineFirst, digest.HeadlineWasted, digest.HeadlineMain, digest.HeadlineWait} {
		used = append(used, headlineAnchor(key))
	}
	for _, part := range used {
		if weekrows.Of(part) == "" {
			t.Errorf("a link opens #%s, which no panel holds", part)
		}
	}
}
