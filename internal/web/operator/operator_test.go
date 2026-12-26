package operator

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	op "github.com/mergepace/mergepace/internal/operator"
	"github.com/mergepace/mergepace/internal/store"
)

var t0 = time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)

// me is the account ID of the person looking.
const me = 7

// fake is the cases and the log in memory.
type fake struct {
	mu    sync.Mutex
	cases []store.OperatorCase // by ID, 1-based
	acts  []store.OperatorAct
	repos map[string][]string
	down  bool
	// runs are the owners each person runs; runsDown fails the read.
	runs     map[int64][]string
	runsDown bool
	// wsDown fails one part of the workspace page: "workspace", "open",
	// "closed" or "log".
	wsDown map[string]bool
	// workspaces are the owners the workspace page finds.
	workspaces map[string]store.OrgRow
	// reports are the reports by case ID (reports_test.go); reportsDown
	// fails their reads, turnsDown the Cases list's read of whose turn.
	reports     map[int64]*store.SavedReport
	reportsDown bool
	turnsDown   bool
	lastMessage int64
	// once are the keys claimed (tasks_test.go); actsDown fails the read
	// of a case's log line.
	once     map[string]bool
	actsDown bool
	weak     weakFake // weakspots_test.go
}

var errDown = errors.New("down")

func (f *fake) OperatorCases(_ context.Context, open bool, _ int64, _ int) ([]store.OperatorCase, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return nil, errDown
	}
	var out []store.OperatorCase
	for i := len(f.cases) - 1; i >= 0; i-- { // newest first, as the store does
		if f.cases[i].Open() == open {
			out = append(out, f.cases[i])
		}
	}
	return out, nil
}

func (f *fake) OperatorCaseOf(_ context.Context, id int64) (store.OperatorCase, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return store.OperatorCase{}, false, errDown
	}
	for _, c := range f.cases {
		if c.ID == id {
			return c, true, nil
		}
	}
	return store.OperatorCase{}, false, nil
}

func (f *fake) CloseOperatorCase(_ context.Context, id int64, by, why string, now time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.cases {
		if f.cases[i].ID == id && f.cases[i].Open() {
			f.cases[i].Closed, f.cases[i].ClosedBy, f.cases[i].ClosedWhy = now, by, why
			return true, nil
		}
	}
	return false, nil
}

func (f *fake) LogOperatorAct(_ context.Context, a store.OperatorAct) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.acts = append(f.acts, a)
	return int64(len(f.acts)), nil
}

// logged is the log's lines so far.
func (f *fake) logged() []store.OperatorAct {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]store.OperatorAct(nil), f.acts...)
}

func (f *fake) OperatorLog(_ context.Context, _ int64, _ int) ([]store.OperatorAct, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []store.OperatorAct
	for i := len(f.acts) - 1; i >= 0; i-- {
		out = append(out, f.acts[i])
	}
	return out, nil
}

func (f *fake) OperatorRuns(_ context.Context, person int64) ([]string, error) {
	if f.runsDown {
		return nil, errDown
	}
	return f.runs[person], nil
}

func (f *fake) OperatorRepoOrder(_ context.Context, owner string) ([]string, error) {
	return f.repos[owner], nil
}

// site serves the pages, drawing a View as plain text of what the template
// would show, so a test reads what a person reads.
func site(t *testing.T, f *fake, admin bool, login string) *httptest.Server {
	t.Helper()
	return siteWith(t, f, admin, login, nil)
}

// siteWith is site with tune changing the Deps first (the workspace page's
// other reads).
func siteWith(t *testing.T, f *fake, admin bool, login string, tune func(*Deps)) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	d := Deps{
		IsAdmin: func(*http.Request) bool { return admin },
		Login:   func(*http.Request) string { return login },
		Person:  func(*http.Request) int64 { return me },
		Now:     func() time.Time { return t0 },
		Log:     slog.New(slog.NewTextHandler(io.Discard, nil)),
		Store: func() Store {
			if f == nil {
				return nil
			}
			return f
		},
		Weak:   func() Weak { return Weak{} },
		IsHX:   func(r *http.Request) bool { return r.Header.Get("HX-Request") != "" },
		Render: func(w http.ResponseWriter, _ *http.Request, v *View) { fmt.Fprint(w, text(v)) },
		Wrap:   func(h http.HandlerFunc) http.Handler { return h },
	}
	if tune != nil {
		tune(&d)
	}
	Register(mux, d)
	s := httptest.NewServer(mux)
	t.Cleanup(s.Close)
	return s
}

// newClient is a client with connections of its own. The tests here run side
// by side, and httptest closes the idle connections of http's default
// transport each time a server closes: a request another test was sending on
// one then fails.
func newClient() *http.Client {
	return &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
}

func do(t *testing.T, method, url string, form url.Values) (int, string, string) {
	t.Helper()
	c := newClient()
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	req, _ := http.NewRequest(method, url, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header.Get("Location"), string(b)
}

// text is what a person would read on the page, one line each.
func text(v *View) string {
	var b strings.Builder
	fmt.Fprintf(&b, "page=%s\n%s\n%s\n", v.Page, v.Head.Title, v.Head.Line)
	if v.Needs != "" {
		b.WriteString(v.Needs + "\n")
	}
	for _, x := range []struct {
		on  bool
		say string
	}{{v.NoDB, "NoDB"}, {v.Unread, "Unread"}} {
		if x.on {
			b.WriteString(x.say + "\n")
		}
	}
	for _, m := range []string{v.Empty, v.Problem, v.Notice} {
		if m != "" {
			b.WriteString(m + "\n")
		}
	}
	if v.Weak != nil {
		b.WriteString(lists(v.Weak) + v.Weak.Since + "\n")
	}
	if v.Day != nil {
		b.WriteString("day: " + v.Day.Label() + "\n")
	}
	for _, r := range v.Rows {
		fmt.Fprintf(&b, "%s | %s | %s", r.Title, r.Line, r.Value)
		if r.Pill != nil {
			b.WriteString(" (" + r.Pill.Text + ")")
		}
		b.WriteString("\n")
	}
	for _, s := range v.Sections {
		for _, r := range s.Rows {
			if strings.HasPrefix(r.ID, "look-") {
				b.WriteString("look: " + r.Title + " | " + r.Value + "\n")
			}
		}
	}
	for _, r := range v.Conns {
		fmt.Fprintf(&b, "conns: %s | %s (%s %s)\n", r.Title, r.Line, r.Pill.Text, r.Pill.Tone)
	}
	if c := v.Case; c != nil {
		for _, l := range append([]string{c.Sentence}, c.Facts...) {
			b.WriteString(l + "\n")
		}
		for _, p := range c.Places {
			b.WriteString(p.Text + "\n")
			if p.Fix != "" {
				b.WriteString("fix: " + string(p.Fix) + "\n")
			}
		}
		b.WriteString(c.EndedLine + "\n")
	}
	if rv := v.Report; rv != nil {
		b.WriteString(reportText(rv))
	}
	if tv := v.Task; tv != nil {
		b.WriteString(taskText(tv))
	}
	for _, e := range v.Timeline.Events {
		fmt.Fprintf(&b, "%s | %s\n", e.What, e.Why)
	}
	if w := v.Workspace; w != nil {
		b.WriteString(workspaceText(w))
	}
	return b.String()
}

func twoCases() *fake {
	return &fake{
		cases: []store.OperatorCase{
			{ID: 1, Owner: "acme", Source: op.Stuck, Cause: "changes_not_fixed", Opened: t0.Add(-5 * time.Hour), LastSeen: t0,
				Places: []store.OperatorPlace{{Repo: "acme/secret-app", Ref: "#4", Since: t0.Add(-4 * time.Hour)}}},
			{ID: 2, Source: op.Error, Cause: "k", Title: "A page failed", Opened: t0.Add(-time.Hour), LastSeen: t0, Version: "v9"},
		},
		repos: map[string][]string{"acme": {"acme/first", "acme/secret-app"}},
	}
}

func TestEveryRouteIsNotFoundForAnyoneWhoDoesNotRunTheServer(t *testing.T) {
	t.Parallel()
	f := twoCases()
	s := site(t, f, false, "someone")
	for _, c := range []struct{ method, path string }{
		{"GET", "/admin"}, {"GET", "/admin/case/1"}, {"POST", "/admin/case/1/close"}, {"GET", "/admin/log"},
		{"GET", "/admin/case/99"}, // the same answer as for a case that doesn't exist
	} {
		code, _, body := do(t, c.method, s.URL+c.path, url.Values{"why": {"fixed"}})
		if code != http.StatusNotFound {
			t.Errorf("%s %s: %d, want 404\n%s", c.method, c.path, code, body)
		}
	}
	if f.cases[0].Closed != (time.Time{}) || len(f.acts) != 0 {
		t.Error("a refused close changed something")
	}
	// A case that doesn't exist reads the same for the one who runs it.
	admin := site(t, f, true, "me")
	if code, _, _ := do(t, "GET", admin.URL+"/admin/case/99", nil); code != http.StatusNotFound {
		t.Errorf("unknown case: %d", code)
	}
	if code, _, _ := do(t, "GET", admin.URL+"/admin/case/x", nil); code != http.StatusNotFound {
		t.Errorf("bad id: %d", code)
	}
}

func TestListShowsTheOldestFirst(t *testing.T) {
	t.Parallel()
	s := site(t, twoCases(), true, "me")
	_, _, body := do(t, "GET", s.URL+"/admin", nil)
	a, b := strings.Index(body, "acme: work is stuck in 1 place (requested changes not made)."), strings.Index(body, "Mergepace: A page failed")
	if a < 0 || b < 0 || a > b {
		t.Fatalf("not the oldest first (%d, %d):\n%s", a, b, body)
	}
	if n := strings.Count(body, "| Look at it\n"); n != 2 {
		t.Errorf("%d rows to look at, want 2:\n%s", n, body)
	}
	if !strings.Contains(body, "2 cases need you.") {
		t.Errorf("no count:\n%s", body)
	}
}

// Stuck work in a workspace the person looking runs is on its own Today
// page, so their list leaves it out. Someone else's list has it, and so
// does theirs when who runs what can't be read.
func TestListLeavesOutStuckWorkInWorkspacesYouRun(t *testing.T) {
	t.Parallel()
	const stuck = "acme: work is stuck"
	for _, c := range []struct {
		name string
		runs map[int64][]string
		down bool
		want bool
	}{
		{"theirs", map[int64][]string{me: {"acme"}}, false, false},
		{"someone else's", map[int64][]string{me + 1: {"acme"}}, false, true},
		{"unread", map[int64][]string{me: {"acme"}}, true, true},
	} {
		f := twoCases()
		f.runs, f.runsDown = c.runs, c.down
		_, _, body := do(t, "GET", site(t, f, true, "me").URL+"/admin", nil)
		if strings.Contains(body, stuck) != c.want || !strings.Contains(body, "Mergepace: A page failed") {
			t.Errorf("%s: stuck work shown should be %v\n%s", c.name, c.want, body)
		}
		// The case is still there to open.
		if code, _, _ := do(t, "GET", site(t, f, true, "me").URL+"/admin/case/1", nil); code != http.StatusOK {
			t.Errorf("%s: case 1 answers %d", c.name, code)
		}
	}
	f := twoCases()
	f.cases, f.runs = f.cases[:1], map[int64][]string{me: {"acme"}}
	if _, _, body := do(t, "GET", site(t, f, true, "me").URL+"/admin", nil); !strings.Contains(body, "Nothing needs you.") || !strings.Contains(body, "is on its Today page.") {
		t.Errorf("only their own: %s", body)
	}
}

func TestListStates(t *testing.T) {
	t.Parallel()
	_, _, body := do(t, "GET", site(t, &fake{}, true, "me").URL+"/admin", nil)
	if !strings.Contains(body, "No open cases. New ones show up here by themselves.") {
		t.Errorf("empty:\n%s", body)
	}
	_, _, body = do(t, "GET", site(t, &fake{down: true}, true, "me").URL+"/admin", nil)
	if !strings.Contains(body, "Unread\n") {
		t.Errorf("unreadable:\n%s", body)
	}
	_, _, body = do(t, "GET", site(t, nil, true, "me").URL+"/admin", nil)
	if !strings.Contains(body, "NoDB\n") {
		t.Errorf("no database:\n%s", body)
	}
}

func TestOldListLinksLeadToItsNewPlace(t *testing.T) {
	t.Parallel()
	s := site(t, twoCases(), true, "me")
	for _, q := range []string{"after=org099", "removed=acme"} {
		code, loc, _ := do(t, "GET", s.URL+"/admin?"+q, nil)
		if code != http.StatusSeeOther || loc != "/admin/workspaces?"+q {
			t.Errorf("?%s: %d %q", q, code, loc)
		}
	}
}

func TestARepositoryIsANumberNeverAName(t *testing.T) {
	t.Parallel()
	s := site(t, twoCases(), true, "me")
	for _, path := range []string{"/admin", "/admin/case/1", "/admin/log"} {
		_, _, body := do(t, "GET", s.URL+path, nil)
		if strings.Contains(body, "secret-app") || strings.Contains(body, "acme/") {
			t.Errorf("%s names a repository:\n%s", path, body)
		}
	}
	_, _, body := do(t, "GET", s.URL+"/admin/case/1", nil)
	if !strings.Contains(body, "Repository 2, #4: stuck since 4 hours ago.") {
		t.Errorf("the place isn't numbered by when it was added:\n%s", body)
	}
	// One that can't be found is not guessed.
	f := twoCases()
	f.repos = nil
	_, _, body = do(t, "GET", site(t, f, true, "me").URL+"/admin/case/1", nil)
	if !strings.Contains(body, "A repository, #4") || strings.Contains(body, "secret-app") {
		t.Errorf("unknown repository:\n%s", body)
	}
}

func TestClosingAsksForAReasonAndWritesTheLog(t *testing.T) {
	t.Parallel()
	f := twoCases()
	s := site(t, f, true, "ada")
	if code, _, body := do(t, "POST", s.URL+"/admin/case/1/close", url.Values{}); code != http.StatusBadRequest || !strings.Contains(body, "Pick why it closes") {
		t.Errorf("no reason: %d\n%s", code, body)
	}
	if code, _, _ := do(t, "POST", s.URL+"/admin/case/1/close", url.Values{"why": {"because"}}); code != http.StatusBadRequest {
		t.Errorf("a reason that isn't on the list: %d", code)
	}
	if !f.cases[0].Open() || len(f.acts) != 0 {
		t.Fatal("a refused close changed something")
	}
	code, loc, _ := do(t, "POST", s.URL+"/admin/case/1/close", url.Values{"why": {"they_handle_it"}})
	if code != http.StatusSeeOther || loc != "/admin" {
		t.Fatalf("close: %d %q", code, loc)
	}
	if c := f.cases[0]; c.Open() || c.ClosedBy != "ada" || c.ClosedWhy != "They'll handle it" {
		t.Errorf("case %+v", c)
	}
	if len(f.acts) != 1 || f.acts[0].By != "ada" || f.acts[0].Why != "They'll handle it" || f.acts[0].Case != 1 || f.acts[0].Owner != "acme" || !f.acts[0].At.Equal(t0) {
		t.Errorf("log %+v", f.acts)
	}
	// A second press says it is closed already, and logs nothing more.
	code, _, body := do(t, "POST", s.URL+"/admin/case/1/close", url.Values{"why": {"fixed"}})
	if code != http.StatusOK || !strings.Contains(body, "This case is closed already.") || len(f.acts) != 1 {
		t.Errorf("second press: %d, %d log lines\n%s", code, len(f.acts), body)
	}
	_, _, body = do(t, "GET", s.URL+"/admin/log", nil)
	if !strings.Contains(body, "Closed a case") || !strings.Contains(body, "ada, in acme: They'll handle it") {
		t.Errorf("log page:\n%s", body)
	}
}

func TestLogShowsNewestFirst(t *testing.T) {
	t.Parallel()
	f := &fake{acts: []store.OperatorAct{{At: t0.Add(-time.Hour), By: "ada", What: "First thing"}, {At: t0, By: "bo", What: "Second thing", OwnerGone: true}}}
	_, _, body := do(t, "GET", site(t, f, true, "me").URL+"/admin/log", nil)
	if a, b := strings.Index(body, "Second thing"), strings.Index(body, "First thing"); a < 0 || b < 0 || a > b {
		t.Errorf("order:\n%s", body)
	}
	if !strings.Contains(body, "bo, in a deleted workspace") {
		t.Errorf("deleted workspace:\n%s", body)
	}
	_, _, body = do(t, "GET", site(t, &fake{}, true, "me").URL+"/admin/log", nil)
	if !strings.Contains(body, "Nothing has been done yet") {
		t.Errorf("empty log:\n%s", body)
	}
}

func TestClosingWithHTMXAnswersWithTheListAndSaysSoOnASecondPress(t *testing.T) {
	t.Parallel()
	f := twoCases()
	s := site(t, f, true, "ada")
	press := func() (int, string) {
		req, _ := http.NewRequest("POST", s.URL+"/admin/case/2/close", strings.NewReader(url.Values{"why": {"fixed"}}.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("HX-Request", "true")
		c := newClient()
		c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	code, body := press()
	if code != http.StatusOK || !strings.Contains(body, "page=cases") || strings.Contains(body, "A page failed") {
		t.Errorf("first press: %d\n%s", code, body)
	}
	// htmx swaps in only a 2xx answer, so the second press is a 200 too.
	code, body = press()
	if code != http.StatusOK || !strings.Contains(body, "This case is closed already.") {
		t.Errorf("second press: %d\n%s", code, body)
	}
}

func TestListDrawsTheLast24HoursBySource(t *testing.T) {
	t.Parallel()
	f := twoCases()
	f.cases = append(f.cases, store.OperatorCase{ID: 3, Source: op.Report, Opened: t0.Add(-2 * time.Hour), Closed: t0.Add(-time.Hour)},
		store.OperatorCase{ID: 4, Source: op.Report, Opened: t0.Add(-30 * time.Hour), Closed: t0.Add(-29 * time.Hour)})
	s := site(t, f, true, "")
	code, _, body := do(t, "GET", s.URL+"/admin/server", nil)
	if code != 200 || !strings.Contains(body, "Reports: 1. Stuck work: 1. Server errors: 1. Plan: 0.") {
		t.Fatalf("%d %s", code, body)
	}
}

// A report whose answer's email didn't go says so on its case, in its
// place among the messages (#864); a log that can't be read leaves the
// page as it is.
func TestCaseSaysTheAnswersEmailDidntGo(t *testing.T) {
	t.Parallel()
	f := withReports()
	f.acts = append(f.acts, store.OperatorAct{At: t0.Add(-8 * time.Hour).Add(time.Minute), What: AnswerEmailAct, Why: AnswerEmailWhy, Case: 4})
	_, _, body := do(t, "GET", site(t, f, true, "me").URL+"/admin/case/4", nil)
	want := "me answered, for Mergepace's team | \nThe answer's email didn't go | They still see the answer in Mergepace.\n"
	if !strings.Contains(body, want) {
		t.Errorf("no %q:\n%s", want, body)
	}
	if _, _, body := do(t, "GET", site(t, f, true, "me").URL+"/admin/case/3", nil); strings.Contains(body, AnswerEmailAct) {
		t.Errorf("another case says it:\n%s", body)
	}
	f.actsDown = true
	if code, _, body := do(t, "GET", site(t, f, true, "me").URL+"/admin/case/4", nil); code != http.StatusOK || strings.Contains(body, AnswerEmailAct) || !strings.Contains(body, "me answered, for Mergepace's team |") {
		t.Errorf("log unread: %d\n%s", code, body)
	}
}

// withConns is the fake with the database's connections: use, or err.
type withConns struct {
	*fake
	use op.ConnUse
	err error
}

func (w withConns) ReadConnUse(context.Context) (op.ConnUse, error) { return w.use, w.err }

// #1208: This server shows the database's connections in use out of
// the most allowed, read as it opens; a database that doesn't say its
// most reads "not known", and one that can't be read says so. Its row on Cases
// says how full it is, also while the cases themselves can't be read.
func TestServerPanelShowsTheDatabaseConnections(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		st   withConns
		want string
	}{
		{"known", withConns{fake: twoCases(), use: op.ConnUse{InUse: 12, Most: 97}},
			"conns: Database connections | 12 of 97 in use (12%), by all server copies. A case opens at 80% for 5 minutes. (12% ok)"},
		{"high", withConns{fake: &fake{}, use: op.ConnUse{InUse: 90, Most: 100}},
			"conns: Database connections | 90 of 100 in use (90%), by all server copies. A case opens at 80% for 5 minutes. (90% bad)"},
		{"not known", withConns{fake: twoCases(), use: op.ConnUse{InUse: 5}},
			"conns: Database connections | 5 in use, by all server copies. The most allowed is not known: the database doesn't say. (Not known )"},
		{"unread", withConns{fake: twoCases(), err: errDown},
			"conns: Database connections | Couldn't read them just now. Reload in a minute. (Not read warn)"},
		{"cases unread", withConns{fake: &fake{down: true}, use: op.ConnUse{InUse: 1, Most: 10}},
			"conns: Database connections | 1 of 10 in use (10%)"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := siteWith(t, nil, true, "me", func(d *Deps) { d.Store = func() Store { return c.st } })
			_, _, body := do(t, "GET", s.URL+"/admin/server", nil)
			if !strings.Contains(body, c.want) {
				t.Errorf("want %q in:\n%s", c.want, body)
			}
			_, _, page := do(t, "GET", s.URL+"/admin", nil)
			if c.st.fake.down != strings.Contains(page, "Unread\n") {
				t.Errorf("the cases' own state changed:\n%s", page)
			}
			pill := c.want[strings.LastIndex(c.want, "(")+1:]
			pill = strings.TrimSuffix(strings.TrimSpace(strings.NewReplacer(" ok)", "", " bad)", "", " warn)", "", ")", "").Replace(pill)), " ")
			if !strings.Contains(page, "look: This server | "+pill) {
				t.Errorf("its row doesn't say %q:\n%s", pill, page)
			}
		})
	}
	// A store that can't say shows no row.
	if _, _, body := do(t, "GET", site(t, twoCases(), true, "me").URL+"/admin/server", nil); strings.Contains(body, "conns:") {
		t.Errorf("a row without a way to read them:\n%s", body)
	}
}
