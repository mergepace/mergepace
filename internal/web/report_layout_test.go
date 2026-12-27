package web

import (
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/replay"
	"github.com/mergepace/mergepace/internal/web/weekrows"
)

// getReport is get for the Report's page with the panels of its seven rows
// after it, as one text: what the Report shows, wherever it is.
func getReport(t *testing.T, c *http.Client, address string) (int, string) {
	t.Helper()
	code, page := get(t, c, address)
	u, err := url.Parse(address)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(u.Path, "/report") {
		return code, page // a part of it
	}
	for _, id := range weekrows.IDs {
		page += reportPanelOf(t, c, u, id)
	}
	return code, page
}

// reportPanelOf is row id's panel, as htmx gets it from the page at u.
func reportPanelOf(t *testing.T, c *http.Client, u *url.URL, id string) string {
	t.Helper()
	p := *u
	p.Path = strings.TrimSuffix(p.Path, "/report") + "/panel/" + id
	req, err := http.NewRequest(http.MethodGet, p.String(), nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("HX-Request", "true")
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return string(b)
}

// The Report follows its design's order (docs/design/lean): Back to Today, its
// question with the Period, the answer, the rows, then a panel for each. The
// tests look at element ids and data-* keys, not at sentences (#3759).
func TestReportLayoutOrder(t *testing.T) {
	t.Parallel()

	body := usageReport(t, usageRows())
	inBodyOrder(t, body,
		`class="back" href="/r/acme/app/today"`, `<h1>Report</h1>`, `aria-label="Period"`, `id="report-line"`,
		`id="feature-rp1"`, `id="feature-rp7"`, `id="numbers"`, `id="download"`, `id="change"`)
	if n := strings.Count(body, `<h1`); n != 1 {
		t.Errorf("%d titles, want 1", n)
	}
	// What the amendment drops: no second list of the same numbers.
	for _, no := range []string{`id="week"`, `aria-label="Summary"`} {
		if strings.Contains(body, no) {
			t.Errorf("the page still has %s", no)
		}
	}
}

// Each number shows once, with its own key.
func TestReportLayoutNumbersShowOnce(t *testing.T) {
	t.Parallel()

	body := usageReport(t, usageRows())
	for _, key := range []string{"merged", "ready", "first", "wasted", "main", "wait"} {
		if n := strings.Count(body, `data-number="`+key+`"`); n != 1 {
			t.Errorf("number %q shows %d times, want once", key, n)
		}
	}
	inBodyOrder(t, body, `data-number="merged"`, `data-number="ready"`, `data-number="first"`, `data-number="wasted"`, `data-number="main"`, `data-number="wait"`)
	// The answer and Numbers count the same merged pull requests.
	line := regexp.MustCompile(`Agents merged (\d+) change`).FindStringSubmatch(body)
	tile := regexp.MustCompile(`data-number="merged">.*?<span class="sub">(\d+) merged`).FindStringSubmatch(body)
	if line == nil || tile == nil || line[1] != tile[1] {
		t.Errorf("one line %v, Numbers tile %v: want the same count", line, tile)
	}
}

// Under its chart a panel is folded: every part is a closed <details> with its
// key, and a browser without script can open each one.
func TestReportLayoutPartsAreFolded(t *testing.T) {
	t.Parallel()

	body := usageReport(t, usageRows())
	more := body[strings.Index(body, `id="report-panel"`):]
	for _, key := range []string{"where-the-time-went", "wasted-work", "agents", "tests-on-main", "files-changed-together", "everything-that-happened", "github-calls"} {
		m := regexp.MustCompile(`<details[^>]*data-fold="` + key + `"[^>]*>\s*<summary>`).FindString(more)
		if m == "" {
			t.Errorf("no closed fold %q in a panel", key)
		} else if strings.Contains(m, " open") {
			t.Errorf("fold %q starts open", key)
		}
	}
	if n := strings.Count(more, "<details") - strings.Count(more, "</details>"); n != 0 {
		t.Errorf("%d folds not closed", n)
	}
}

// Download stays off while the report is read, with the reason beside it,
// and is on once it's ready.
func TestReportLayoutDownload(t *testing.T) {
	t.Parallel()

	base, _ := reportSite(t, nil)
	_, body := getReport(t, noFollow(), base+"/r/acme/app/report?days=30")
	for _, want := range []string{`id="download"`, `data-download="waiting"`, `id="report-download-why"`, `disabled aria-describedby="report-download-why"`} {
		if !strings.Contains(body, want) {
			t.Errorf("reading: no %s", want)
		}
	}
	if strings.Contains(body, "report.json") {
		t.Error("reading: the download link is on")
	}

	ready := usageReport(t, usageRows())
	if !strings.Contains(ready, `href="/r/acme/app/report.json?days=7"`) || strings.Contains(ready, `data-download="waiting"`) {
		t.Errorf("ready: the download isn't on")
	}
}

// When the polled part reaches ready, it also carries the answer out of
// band, so it isn't left saying "shows when the report is read".
func TestReportLayoutPartCarriesLine(t *testing.T) {
	t.Parallel()

	j := readyJob(&replay.Report{DefaultBranch: "main"})
	base, app := reportSite(t, j)
	app.Now = func() time.Time { return statsNow }
	_, part := get(t, noFollow(), base+"/r/acme/app/report/part?days=7&full=1")
	for _, want := range []string{`id="report-line" hx-swap-oob="true"`, `id="report-answer" class="status-card"`} {
		if !strings.Contains(part, want) {
			t.Errorf("ready part: no %s", want)
		}
	}
	if strings.Contains(part, `data-line="waiting"`) {
		t.Error("ready part: the line still says it waits")
	}
	// The full page draws the line itself, not out of band.
	_, page := getReport(t, noFollow(), base+"/r/acme/app/report?days=7")
	if strings.Count(page, `id="report-line"`) != 1 || strings.Contains(page, `id="report-line" hx-swap-oob`) {
		t.Error("full page: the line is missing or out of band")
	}
}

// The Report and Organization pages are built from the shared components
// (#4148): no banner, empty state or table is made by hand in their
// templates, the replay page's "report" block included.
func TestReportAndOrgUseSharedComponents(t *testing.T) {
	t.Parallel()

	for _, file := range []string{"templates/report.html", "templates/org.html"} {
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		src := string(b)
		for _, hand := range []string{
			`<table`, `class="muted"`, `error-card`, `progress-line`, `class="card status`, `type="radio"`,
			`role="note"`, `class="going`, `class="table-wrap"`, `class="skel skel-title"`,
		} {
			if n := strings.Count(src, hand); n != 0 {
				t.Errorf("%s: %d hand-made %s, want the shared component", file, n, hand)
			}
		}
	}
}

// The replay page's file table is the shared table, with a bar and the
// generated tag, and its text is escaped (#4148).
func TestReplayHotTable(t *testing.T) {
	t.Parallel()

	r := &replay.Report{HotFiles: []replay.HotFile{
		{Path: "a/<b>.go", Pulls: 3, AvgOverlap: 2, MaxOverlap: 4},
		{Path: "gen.pb.go", Pulls: 1, AvgOverlap: 1, MaxOverlap: 1, Generated: true},
	}}
	tb := replayHotTable(r)
	if len(tb.Rows) != 2 || len(tb.Head) != 3 || !tb.RowHead {
		t.Fatalf("table %+v: want 2 rows, 3 columns, row heads", tb)
	}
	row := string(tb.Rows[0][0]) + string(tb.Rows[0][2])
	if strings.Contains(row, "<b>") || !strings.Contains(row, "2.0 (up to 4)") || !strings.Contains(row, `width="100.0%"`) {
		t.Errorf("first row %q: want escaped path, label and a full bar", row)
	}
	if !strings.Contains(string(tb.Rows[1][0]), "generated") || !strings.Contains(string(tb.Rows[1][2]), `width="50.0%"`) {
		t.Errorf("second row %v: want the generated tag and a half bar", tb.Rows[1])
	}
}

// The admin, digest, report and tasks pages use the shared table, rows and
// list styles, and the styles they had of their own are gone (#4189).
func TestPagesUseSharedStylesNotCopies(t *testing.T) {
	t.Parallel()
	read := func(name string) string {
		t.Helper()
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	css := read("static/app.css")
	for _, copied := range []string{"org-table", "table.bars", ".suggestions", ".table-wrap {"} {
		if strings.Contains(css, copied) {
			t.Errorf("app.css still has its own %q: use the shared component", copied)
		}
	}
	for file, hand := range map[string][]string{
		"templates/admin.html":  {`class="org-table"`},
		"templates/digest.html": {`class="bars"`},
		"templates/report.html": {`class="suggestions"`},
	} {
		src := read(file)
		for _, h := range hand {
			if strings.Contains(src, h) {
				t.Errorf("%s still has hand-made %s", file, h)
			}
		}
	}
	if !strings.Contains(read("templates/admin.html"), `class="ui-table stack"`) || !strings.Contains(read("templates/digest.html"), `class="ui-table"`) {
		t.Error("admin and digest tables aren't the shared table")
	}
	// Lists made with <ol class="rows"> (Report's activity, the digest) are
	// styled like <ul class="rows">: no list numbers, the time apart.
	if !strings.Contains(css, "ul.rows, ol.rows {") || !strings.Contains(css, "ul.rows li, ol.rows li {") {
		t.Error("app.css doesn't style ol.rows")
	}
	// On a phone the stacked table (admin's organizations) labels only the
	// cells that have a label, so the actions cell shows no lone ": ", and a
	// long state pill wraps inside its row instead of running off it.
	if strings.Contains(css, ".ui-table.stack td::before") || !strings.Contains(css, ".ui-table.stack td[data-label]::before") {
		t.Error("the stacked table labels cells that have no data-label")
	}
	if !strings.Contains(css, ".ui-table.stack .going, .ui-table.stack .pill { white-space: normal;") {
		t.Error("a long pill in the stacked table doesn't wrap")
	}
}

// "Already on" and "You can change" are the shared rows: title, what it is
// based on and, for a change, its action (#4189).
func TestSuggestionRows(t *testing.T) {
	t.Parallel()
	g := suggestionGroups{
		Done: []suggestionView{{Suggestion: replay.Suggestion{Title: "Merge for you", Evidence: "On since May."}, Done: true}},
		Todo: []suggestionView{
			{Suggestion: replay.Suggestion{Title: "A", Evidence: "Seen 3 times."}, Href: "/r/x/rules", Label: "Change it"},
			{Suggestion: replay.Suggestion{Title: "B", Evidence: "Seen twice."}, Unavailable: true},
		},
	}
	done, todo := g.DoneRows(), g.TodoRows()
	if len(done) != 1 || done[0].Title != "Merge for you" || done[0].Line != "On since May." || done[0].Action != nil {
		t.Errorf("done rows %+v", done)
	}
	if len(todo) != 2 || todo[0].Action == nil || todo[0].Action.Href != "/r/x/rules" || todo[0].Action.Label != "Change it" {
		t.Fatalf("todo rows %+v", todo)
	}
	if todo[1].Action != nil || !strings.Contains(todo[1].Line, replay.NotAvailable) {
		t.Errorf("an unavailable suggestion row %+v, want the not-available line and no action", todo[1])
	}
}
