package help

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/operator"
	"github.com/mergepace/mergepace/internal/store"
)

var t0 = time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)

// me is the signed-in person's account ID.
const me = 7

// fake is the reports in memory, keeping what SaveReport is given.
type fake struct {
	mu      sync.Mutex
	saved   []store.SavedReport // by case ID, 1-based
	saveErr error
	listErr error
}

func (f *fake) SaveReport(_ context.Context, r operator.ReportFacts, happened, expected string, now time.Time) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.saveErr != nil {
		return 0, f.saveErr
	}
	if err := operator.CheckReport(happened, expected); err != nil {
		return 0, err
	}
	id := int64(len(f.saved) + 1)
	f.saved = append(f.saved, store.SavedReport{ReportFacts: r, Case: id, Happened: happened, Expected: expected, Sent: now, Turn: operator.OursTurn})
	return id, nil
}

func (f *fake) ReportsOf(_ context.Context, person, _ int64, _ int) ([]store.SavedReport, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []store.SavedReport
	for i := len(f.saved) - 1; i >= 0; i-- {
		if f.saved[i].PersonID == person {
			out = append(out, f.saved[i])
		}
	}
	return out, f.listErr
}

func (f *fake) ReportFor(_ context.Context, person, id int64) (store.SavedReport, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if id < 1 || id > int64(len(f.saved)) || f.saved[id-1].PersonID != person {
		return store.SavedReport{}, false, nil
	}
	return f.saved[id-1], true, nil
}

// site is the pages on a mux with the server's own pages beside them.
type site struct {
	mux  *http.ServeMux
	db   *fake
	on   bool // reports on
	who  int64
	open map[string]bool // repositories the person can open now
	// mayOpen are those a first paint may name.
	mayOpen map[string]bool
	support string
	hx      bool // every request is an htmx press
	mu      sync.Mutex
	told    []int64
	asked   []string // CanOpen's questions
	last    *View
}

func newSite(t *testing.T) *site {
	t.Helper()
	s := &site{mux: http.NewServeMux(), db: &fake{}, on: true, who: me,
		open: map[string]bool{"acme/app": true}, mayOpen: map[string]bool{"acme/app": true}}
	page := func(w http.ResponseWriter, r *http.Request) {}
	s.mux.HandleFunc("GET /r/{owner}/{name}", page)
	s.mux.HandleFunc("GET /r/{owner}/{name}/pr/{n}", page)
	s.mux.HandleFunc("GET /r/{owner}/{name}/task/{id}", page)
	s.mux.HandleFunc("GET /settings", page)
	s.mux.HandleFunc("GET /docs/{page...}", page)
	Register(s.mux, Deps{
		SupportURL: func() string { return s.support },
		Hosted:     func() bool { return false },
		Reports: func() Store {
			if !s.on {
				return nil
			}
			return s.db
		},
		Person: func(*http.Request) (string, int64) {
			if s.who == 0 {
				return "", 0
			}
			return "octo", s.who
		},
		SignIn:  func(back string) string { return "/login?next=" + url.QueryEscape(back) },
		MayOpen: func(_ *http.Request, repo string) bool { return s.mayOpen[repo] },
		CanOpen: func(_ *http.Request, repo string) bool {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.asked = append(s.asked, repo)
			return s.open[repo]
		},
		Told: func(_ context.Context, id int64) {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.told = append(s.told, id)
		},
		Version:     func() string { return "abc1234" },
		SecurityURL: "https://security.example/new",
		Now:         func() time.Time { return t0 },
		Log:         slog.New(slog.DiscardHandler),
		Render: func(w http.ResponseWriter, _ *http.Request, v *View) {
			s.mu.Lock()
			s.last = v
			s.mu.Unlock()
			if v.Code != 0 {
				w.WriteHeader(v.Code)
			}
		},
		IsHX:     func(*http.Request) bool { return s.hx },
		NotFound: http.NotFound,
		Wrap:     func(h http.HandlerFunc) http.Handler { return h },
	})
	return s
}

func (s *site) get(t *testing.T, path string) (*httptest.ResponseRecorder, *View) {
	t.Helper()
	s.mu.Lock()
	s.last = nil
	s.mu.Unlock()
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec, s.last
}

func (s *site) send(t *testing.T, form url.Values) (*httptest.ResponseRecorder, *View) {
	t.Helper()
	s.mu.Lock()
	s.last = nil
	s.mu.Unlock()
	req := httptest.NewRequest(http.MethodPost, "/support", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	return rec, s.last
}

func report(from string, names bool) url.Values {
	v := url.Values{"from": {from}, "happened": {"It never merges.\nSix others too."}, "expected": {"It merges."}}
	if names {
		v.Set("names", "on")
	}
	return v
}

// Without reports, /support is the support address to copy or "not
// found", and the form's addresses aren't there.
func TestReportsOffAsBefore(t *testing.T) {
	t.Parallel()
	s := newSite(t)
	s.on = false
	if rec, _ := s.get(t, "/support"); rec.Code != http.StatusNotFound {
		t.Errorf("no address: code %d, want 404", rec.Code)
	}
	s.support = "mailto:help@example.com"
	rec, v := s.get(t, "/support?from=/r/acme/app%3Ftoken=x")
	if rec.Code != http.StatusOK || v == nil || v.Page != PageEmail || v.Email.Address != "help@example.com" || strings.Contains(v.Email.Open, "token") {
		t.Fatalf("code %d, view %+v", rec.Code, v)
	}
	if rec, _ := s.send(t, report("/r/acme/app", false)); rec.Code != http.StatusNotFound {
		t.Errorf("send: code %d, want 404", rec.Code)
	}
	if rec, _ := s.get(t, "/support/1"); rec.Code != http.StatusNotFound {
		t.Errorf("a report: code %d, want 404", rec.Code)
	}
	if len(s.db.saved) != 0 {
		t.Errorf("saved %d reports with reports off", len(s.db.saved))
	}
}

// Signed out, someone sees the address to copy, or how to sign in when
// there is none.
func TestReportsSignedOut(t *testing.T) {
	t.Parallel()
	s := newSite(t)
	s.who = 0
	_, v := s.get(t, "/support?from=/settings")
	if v == nil || v.Page != PageSignIn || v.SignIn != "/login?next="+url.QueryEscape("/support?from="+url.QueryEscape("/settings")) {
		t.Fatalf("view %+v", v)
	}
	s.support = "mailto:help@example.com"
	if _, v = s.get(t, "/support"); v == nil || v.Page != PageEmail {
		t.Fatalf("with an address: %+v", v)
	}
	rec, v := s.send(t, report("/settings", false))
	if rec.Code != http.StatusForbidden || v == nil || v.Page != PageSignIn || len(s.db.saved) != 0 {
		t.Fatalf("send signed out: code %d, view %+v, saved %d", rec.Code, v, len(s.db.saved))
	}
}

// Unticked, nothing of the page's names is saved: only its route pattern,
// the version and the time.
func TestReportUntickedSavesNoName(t *testing.T) {
	t.Parallel()
	s := newSite(t)
	_, v := s.get(t, "/support?from=/r/acme/app/pr/12")
	if v == nil || v.Page != PageForm || strings.Join(v.Form.Names, ",") != "acme/app,pull request #12" || v.Form.Route != "/r/{owner}/{name}/pr/{n}" {
		t.Fatalf("form %+v", v.Form)
	}
	rec, _ := s.send(t, report("/r/acme/app/pr/12", false))
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/support/1?sent=1" {
		t.Fatalf("code %d, location %q", rec.Code, rec.Header().Get("Location"))
	}
	got := s.db.saved[0]
	if got.Owner != "" || len(got.Names) != 0 || got.Route != "/r/{owner}/{name}/pr/{n}" || got.Version != "abc1234" || !got.Sent.Equal(t0) || got.PersonID != me {
		t.Errorf("saved %+v", got.ReportFacts)
	}
	if len(s.asked) != 0 {
		t.Errorf("asked the code host %v with the box unticked", s.asked)
	}
	if len(s.told) != 1 || s.told[0] != 1 {
		t.Errorf("told %v, want the new case", s.told)
	}
	_, v = s.get(t, "/support/1?sent=1")
	if v == nil || v.Page != PageReport || !strings.HasPrefix(v.Notice, "Sent. Whoever runs this Mergepace answers on this page") || v.Report.Happened != "It never merges.\nSix others too." {
		t.Fatalf("report page %+v", v)
	}
}

// Ticked, the names go only for a repository the person can open when
// they send, asked again then; the form's own names are never read.
func TestReportTickedNamesCheckedAgain(t *testing.T) {
	t.Parallel()
	s := newSite(t)
	form := report("/r/acme/app/task/mp-4", true)
	form.Set("names_list", "evil/repo")
	if rec, _ := s.send(t, form); rec.Code != http.StatusSeeOther {
		t.Fatalf("code %d", rec.Code)
	}
	got := s.db.saved[0]
	if got.Owner != "acme" || strings.Join(got.Names, ",") != "acme/app,task mp-4" || got.Route != "/r/{owner}/{name}/task/{id}" {
		t.Fatalf("saved %+v", got.ReportFacts)
	}
	if strings.Join(s.asked, ",") != "acme/app" {
		t.Errorf("asked %v", s.asked)
	}
	// They can't open it any more: nothing is sent, the text stays.
	s.open["acme/app"] = false
	rec, v := s.send(t, report("/r/acme/app", true))
	if rec.Code != http.StatusForbidden || v == nil || v.Form == nil || v.Form.Happened != "It never merges.\nSix others too." || !v.Form.Send ||
		!strings.Contains(v.Problem, "Untick the box") || len(s.db.saved) != 1 {
		t.Fatalf("code %d, view %+v, saved %d", rec.Code, v, len(s.db.saved))
	}
}

// A repository the first paint can't name shows no box.
func TestReportFormNoBoxWithoutAccess(t *testing.T) {
	t.Parallel()
	s := newSite(t)
	s.mayOpen = map[string]bool{}
	if _, v := s.get(t, "/support?from=/r/acme/app"); v == nil || len(v.Form.Names) != 0 || v.Form.Route != "/r/{owner}/{name}" {
		t.Fatalf("form %+v", v.Form)
	}
	if _, v := s.get(t, "/support?from=/settings"); v == nil || len(v.Form.Names) != 0 || v.Form.Route != "/settings" {
		t.Fatalf("settings form %+v", v.Form)
	}
}

// The route pattern is one of the server's own: never a name or a query,
// whatever the address says.
func TestReportRouteHoldsNoName(t *testing.T) {
	t.Parallel()
	s := newSite(t)
	s.mux.HandleFunc("GET /w/{owner}/", func(http.ResponseWriter, *http.Request) {})
	for from, want := range map[string]string{
		"/r/acme/app?x=secret":     "/r/{owner}/{name}",
		"/r/acme/app/pr/7/../../x": "",
		"/nowhere/acme":            "",
		"/w/acme":                  "/w/{owner}/", // a redirect to the page that pattern serves
		"/w/acme/x":                "/w/{owner}/",
		"/r/{owner}/{name}":        "",
		"/docs/hosting":            "/docs/{page...}",
	} {
		got := s.page(CleanFrom(from)).Route
		if got != want {
			t.Errorf("%q: route %q, want %q", from, got, want)
		}
	}
}

func (s *site) page(from string) pageOf {
	h := &handler{mux: s.mux}
	return h.page(from)
}

// What was typed stays in the form when sending fails, with a plain reason.
func TestReportFailedSendKeepsText(t *testing.T) {
	t.Parallel()
	s := newSite(t)
	form := report("/settings", false)
	form.Set("expected", "  ")
	rec, v := s.send(t, form)
	if rec.Code != http.StatusBadRequest || v.Form.Happened != form.Get("happened") || v.Problem != "Say what you expected to happen, then press Send again." {
		t.Fatalf("code %d, problem %q, form %+v", rec.Code, v.Problem, v.Form)
	}
	s.db.saveErr = &operator.TooMany{Again: t0.Add(time.Hour)}
	if rec, v = s.send(t, report("/settings", false)); rec.Code != http.StatusTooManyRequests || !strings.Contains(v.Problem, "You can send again at 10:00 UTC") || v.Form.Expected != "It merges." {
		t.Fatalf("too many: code %d, problem %q", rec.Code, v.Problem)
	}
	s.db.saveErr = errors.New("down")
	if rec, v = s.send(t, report("/settings", false)); rec.Code != http.StatusServiceUnavailable || v.Problem != msgSendFailed || v.Form.Happened == "" {
		t.Fatalf("down: code %d, problem %q", rec.Code, v.Problem)
	}
	if len(s.told) != 0 {
		t.Errorf("told %v for reports never saved", s.told)
	}
}

// Someone else's report answers as one that doesn't exist; the person's
// own list shows whose turn each is.
func TestReportsOnlyTheirOwn(t *testing.T) {
	t.Parallel()
	s := newSite(t)
	s.send(t, report("/settings", false))
	s.who = 8
	if rec, _ := s.get(t, "/support/1"); rec.Code != http.StatusNotFound {
		t.Fatalf("someone else's: code %d", rec.Code)
	}
	if _, v := s.get(t, "/support"); len(v.Reports) != 0 {
		t.Fatalf("someone else's list: %+v", v.Reports)
	}
	s.who = me
	s.db.saved[0].Turn = operator.TheirsTurn
	_, v := s.get(t, "/support")
	if len(v.Reports) != 1 || v.Reports[0].Href != "/support/1" || v.Reports[0].Title != "It never merges." || !strings.HasPrefix(v.Reports[0].Pill.Text, "Your turn") {
		t.Fatalf("list %+v", v.Reports)
	}
	s.db.listErr = errors.New("down")
	if _, v = s.get(t, "/support"); !v.Unread || v.Form == nil {
		t.Fatalf("list down: %+v", v)
	}
}

func TestLink(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		support       string
		reports, inOK bool
		want          string
	}{
		{"", false, true, ""},
		{"", true, false, ""},
		{"", true, true, "/support?from=%2Fr%2Facme%2Fapp"},
		{"https://help.example.com/x", false, true, "https://help.example.com/x"},
		{"https://help.example.com/x", true, false, "https://help.example.com/x"},
		{"https://help.example.com/x", true, true, "/support?from=%2Fr%2Facme%2Fapp"},
		{"mailto:h@example.com", false, false, "/support?from=%2Fr%2Facme%2Fapp"},
	} {
		if got := Link(c.support, c.reports, c.inOK, "/r/acme/app"); got != c.want {
			t.Errorf("Link(%q, %v, %v) = %q, want %q", c.support, c.reports, c.inOK, got, c.want)
		}
	}
}

func TestCleanFromStaysOnThisServer(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{"//evil.example": "/", "https://x": "/", "/a?b=c": "/a", "/x\ny": "/", "/ok": "/ok"} {
		if got := CleanFrom(in); got != want {
			t.Errorf("CleanFrom(%q) = %q, want %q", in, got, want)
		}
	}
}

// An htmx press that sends opens the report with HX-Redirect.
func TestReportSentFromHTMX(t *testing.T) {
	t.Parallel()
	s := newSite(t)
	s.hx = true
	rec, _ := s.send(t, report("/settings", false))
	if rec.Code != http.StatusOK || rec.Header().Get("HX-Redirect") != "/support/1?sent=1" || len(s.db.saved) != 1 {
		t.Fatalf("code %d, HX-Redirect %q, saved %d", rec.Code, rec.Header().Get("HX-Redirect"), len(s.db.saved))
	}
}
