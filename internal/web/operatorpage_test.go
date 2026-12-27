package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/notify"
	"github.com/mergepace/mergepace/internal/operator"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/weakspot"
)

// fakeOperatorDB is the operator's cases in memory, on top of the admin
// page's fake database.
type fakeOperatorDB struct {
	adminDB
	cases []store.OperatorCase
	// reports are the reports on cases, nil for none.
	reports *fakeReports
	weak    []weakspot.Day
}

// fakeReports is the reports in memory, by case ID.
type fakeReports struct {
	mu   sync.Mutex
	byID map[int64]*store.SavedReport
	next int64
}

func (f *fakeOperatorDB) ReportOfCase(_ context.Context, id int64) (store.SavedReport, bool, error) {
	if f.reports == nil {
		return store.SavedReport{}, false, nil
	}
	f.reports.mu.Lock()
	defer f.reports.mu.Unlock()
	r, ok := f.reports.byID[id]
	if !ok {
		return store.SavedReport{}, false, nil
	}
	out := *r
	out.Messages = slices.Clone(r.Messages)
	return out, true, nil
}

func (f *fakeOperatorDB) ReportTurns(context.Context, []int64) (map[int64]operator.Turn, error) {
	return nil, nil
}

func (f *fakeOperatorDB) AddReportMessage(_ context.Context, m store.NewReportMessage) (int64, error) {
	if f.reports == nil {
		return 0, store.ErrNoReport
	}
	f.reports.mu.Lock()
	defer f.reports.mu.Unlock()
	r, ok := f.reports.byID[m.Case]
	if !ok {
		return 0, store.ErrNoReport
	}
	if n := len(r.Messages); m.FromTeam && ((n == 0 && m.After != 0) || (n > 0 && r.Messages[n-1].ID != m.After)) {
		return 0, store.ErrReportMoved
	}
	f.reports.next++
	r.Messages = append(r.Messages, store.ReportMessage{ID: f.reports.next, FromTeam: m.FromTeam, By: m.By, Text: m.Text, At: m.At})
	return f.reports.next, nil
}

func (f *fakeOperatorDB) OperatorCases(_ context.Context, open bool, _ int64, _ int) ([]store.OperatorCase, error) {
	var out []store.OperatorCase
	for _, c := range f.cases {
		if c.Open() == open {
			out = append(out, c)
		}
	}
	return out, nil
}
func (f *fakeOperatorDB) OperatorCaseOf(_ context.Context, id int64) (store.OperatorCase, bool, error) {
	for _, c := range f.cases {
		if c.ID == id {
			return c, true, nil
		}
	}
	return store.OperatorCase{}, false, nil
}
func (f *fakeOperatorDB) CloseOperatorCase(context.Context, int64, string, string, time.Time) (bool, error) {
	return false, nil
}
func (f *fakeOperatorDB) LogOperatorAct(context.Context, store.OperatorAct) (int64, error) {
	return 1, nil
}
func (f *fakeOperatorDB) OperatorLog(context.Context, int64, int) ([]store.OperatorAct, error) {
	return nil, nil
}
func (f *fakeOperatorDB) OperatorRepoOrder(context.Context, string) ([]string, error) {
	return []string{"acme/app"}, nil
}
func (f *fakeOperatorDB) OperatorOpenCount(context.Context, int64) (int, error) {
	return len(f.cases), nil
}
func (f *fakeOperatorDB) OperatorRuns(context.Context, int64) ([]string, error) { return nil, nil }

// No report is a task here (operatortask_test.go keeps them).
func (f *fakeOperatorDB) OperatorCaseAct(context.Context, int64, string) (store.OperatorAct, bool, error) {
	return store.OperatorAct{}, false, nil
}
func (f *fakeOperatorDB) SaveOperatorCaseTask(context.Context, int64, int, time.Time) error {
	return nil
}
func (f *fakeOperatorDB) OperatorCaseTask(context.Context, int64) (int, error) { return 0, nil }
func (f *fakeOperatorDB) ClaimEventOnce(context.Context, string, string, time.Time) (bool, error) {
	return true, nil
}
func (f *fakeOperatorDB) ForgetEventOnce(context.Context, string, string) error { return nil }

func (f *fakeOperatorDB) WeakDays(context.Context, store.WeakWho, time.Time, time.Time, time.Time) ([]weakspot.Day, error) {
	return f.weak, nil
}
func (f *fakeOperatorDB) WeakSpots(context.Context, time.Time) ([]weakspot.Watch, error) {
	return nil, nil
}
func (f *fakeOperatorDB) OpenWeakSpot(context.Context, weakspot.Watch) (bool, error) {
	return false, nil
}

// #737: the bar's link reads "Operator" with the number of open cases, the
// cases are at /admin, the old list is at /admin/workspaces, and nobody who
// doesn't run the server finds any of it.
func TestOperatorPagesInTheServer(t *testing.T) {
	t.Parallel()
	app, site := adminApp(t, &fakeOrgList{}, &fakeOrgDeletes{rows: map[string]store.OrgDelete{}})
	db := &fakeOperatorDB{adminDB: app.Launch.Store.(adminDB), cases: []store.OperatorCase{
		{ID: 5, Source: operator.Error, Title: "A page failed", Opened: time.Now()},
		{ID: 6, Owner: "acme", Source: operator.Stuck, Cause: "ci_stuck", Opened: time.Now(), Places: []store.OperatorPlace{{Repo: "acme/app", Ref: "#1", Since: time.Now()}}},
	}}
	app.Launch.Store = db
	_, body := get(t, noFollow(), site.URL+"/admin")
	inOrder(t, body, `href="/admin" aria-current="page">Cases (2)</a>`, "<h1>Cases</h1>", "Who needs help from us?", "2 cases need you.", "Mergepace: A page failed", "Look at it", "Look up", "Workspaces", "Log")
	_, body = get(t, noFollow(), site.URL+"/admin/case/6")
	if !strings.Contains(body, "Repository 1, #1") || strings.Contains(body, "acme/app") {
		t.Errorf("a repository is named, not numbered:\n%s", body)
	}
	for _, path := range []string{"/admin/workspaces", "/admin/log", "/admin/weak-spots", "/admin/server"} {
		if code, body := get(t, noFollow(), site.URL+path); code != http.StatusOK || strings.Count(body, `id="panel" class="mp-panel"`) != 1 || !strings.Contains(body, "<h1>Cases</h1>") {
			t.Errorf("%s: %d, no panel over Cases\n%s", path, code, body)
		}
	}

	settleBackground(t, app) // the page's own reads end before the server changes
	app.Config.WeakSpots.Own = []string{"acme"}
	db.weak = []weakspot.Day{{Workspace: "acme", Repo: "acme/app", Date: weakspot.Today(time.Now()).AddDate(0, 0, -1), Own: true,
		Spot: weakspot.Spot{Kind: weakspot.PromiseBroken, What: "idle_team"}, Count: 3, Chances: 40}}
	_, body = get(t, noFollow(), site.URL+"/admin/weak-spots")
	inOrder(t, body, "<h1>Cases</h1>", `tabindex="-1">Weak spots</h2>`, "Needs you", "Being fixed", "Fixed", "Would have opened a task", "Ready tasks wait while no agent starts", "3 times in 1 workspace")
	_, _, body = panelHX(t, noFollow(), site.URL, http.MethodGet, "/admin/weak-spots", nil) // the panel alone: Cases behind it names workspaces
	if !strings.Contains(body, "3 times in 1 workspace") || strings.Contains(body, "acme") {
		t.Errorf("the page names whose work it was:\n%s", body)
	}

	settleBackground(t, app) // the page's own reads end before the server changes
	app.Hosted = true        // nobody signed in runs the hosted server
	for _, path := range []string{"/admin", "/admin/case/6", "/admin/log", "/admin/workspaces", "/admin/weak-spots", "/admin/server"} {
		if code, _ := get(t, noFollow(), site.URL+path); code != http.StatusNotFound {
			t.Errorf("%s for someone who doesn't run the server: %d, want 404", path, code)
		}
	}
	if _, body := get(t, noFollow(), site.URL+"/"); strings.Contains(body, "Cases (") {
		t.Errorf("the case count shows to someone who doesn't run the server:\n%s", body)
	}
}

// operatorReportSite is the server with the operator signed in, and db its
// database with one report, mona's, sent from route with happened: case 9,
// in acme. Set app.Launch.Store to db (or a database on top of it).
func operatorReportSite(t *testing.T, route, happened string) (app *Server, site *httptest.Server, c *http.Client, db *fakeOperatorDB) {
	t.Helper()
	app, site, c = removeSite(t, &fakeOrgList{}, &fakeOrgDeletes{rows: map[string]store.OrgDelete{}})
	reports := &fakeReports{byID: map[int64]*store.SavedReport{9: {
		ReportFacts: operator.ReportFacts{PersonID: 77, Login: "mona", Owner: "acme", Route: route},
		Case:        9, Happened: happened, Expected: "A list", Sent: time.Now(),
	}}}
	db = &fakeOperatorDB{adminDB: app.Launch.Store.(adminDB), reports: reports,
		cases: []store.OperatorCase{{ID: 9, Owner: "acme", Source: operator.Report, Cause: "report:9", Opened: time.Now()}}}
	return app, site, c, db
}

// A report's case in the real server (#862): its words are text only, an
// answer goes only from a person signed in on the page (never a key with
// no sign-in), and the person is told once, as from Mergepace's team.
func TestOperatorAnswersAReportInTheServer(t *testing.T) {
	t.Parallel()
	app, site, c, db := operatorReportSite(t, "/r/{owner}/{name}", `See <a href="https://evil.example">here</a> <img src=x onerror=alert(1)> **bold**`)
	notes := notify.NewMemory()
	app.Notify = notes
	app.Launch.Store = db

	_, page := get(t, c, site.URL+"/admin/case/9")
	inOrder(t, page, "What they sent", "See &lt;a href=", "&lt;img src=x onerror=alert(1)&gt; **bold**", "Messages", `action="/admin/case/9/answer"`, `name="after" value="0"`, "Send answer")
	if strings.Contains(page, `href="https://evil.example"`) || strings.Contains(page, "<img src=x") || strings.Contains(page, "<strong>bold") {
		t.Errorf("a report's words became markup:\n%s", page)
	}

	// A key is no sign-in: nothing goes.
	req, _ := http.NewRequest(http.MethodPost, site.URL+"/admin/case/9/answer", strings.NewReader("text=hi&after=0"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Authorization", "Bearer mpk_agentkey")
	req.Header.Set("Origin", site.URL)
	resp, err := noFollow().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode < 400 {
		t.Errorf("a key without a sign-in: %d, want refused", resp.StatusCode)
	}
	if r, _, _ := app.Launch.Store.(*fakeOperatorDB).ReportOfCase(context.Background(), 9); len(r.Messages) != 0 {
		t.Fatalf("a key sent an answer: %+v", r.Messages)
	}

	resp, body := hxPost(t, c, site.URL, "/admin/case/9/answer", url.Values{"text": {"Open Work, then press Retry."}, "after": {"0"}})
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "Answer sent.") {
		t.Fatalf("send: %d\n%s", resp.StatusCode, body)
	}
	if resp, body := hxPost(t, c, site.URL, "/admin/case/9/answer", url.Values{"text": {"Open Work, then press Retry."}, "after": {"0"}}); !strings.Contains(body, "Your answer was sent already.") {
		t.Errorf("second press: %d\n%s", resp.StatusCode, body)
	}
	items, err := notes.Items(context.Background(), 77, time.Time{}, 10)
	if err != nil || len(items) != 1 || items[0].Kind != notify.KindReportAnswer || items[0].Text != "Mergepace's team answered your report." || !strings.HasSuffix(items[0].Link, "/support/9") {
		t.Errorf("their notifications: %+v %v", items, err)
	}
	if strings.Contains(strings.ToLower(items[0].Text+items[0].Link), "octo") {
		t.Errorf("the notification names the operator: %+v", items[0])
	}
}
