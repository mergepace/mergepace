package web

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/operator"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web/help"
)

func supportServer(t *testing.T, env string) (*Server, error) {
	t.Helper()
	t.Setenv(help.SupportEnv, env)
	return New(&github.Client{}, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func TestSupportURLBadValueStopsStart(t *testing.T) {
	for _, v := range []string{"http://x.example", "ftp://x", "support@x.example", "https://", "mailto:"} {
		_, err := supportServer(t, v)
		if err == nil || !strings.Contains(err.Error(), "MERGEPACE_SUPPORT_URL must start with https:// or mailto:") {
			t.Errorf("%q: err = %v", v, err)
		}
	}
}

func TestReportLinkHiddenWithoutAddress(t *testing.T) {
	s, err := supportServer(t, "")
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/docs", nil))
	if strings.Contains(rec.Body.String(), "Report a problem") {
		t.Error("link shown without MERGEPACE_SUPPORT_URL")
	}
}

func TestReportLinkHTTPSAsItIs(t *testing.T) {
	s, err := supportServer(t, "https://help.example.com/report?x=1")
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/docs", nil))
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, `href="https://help.example.com/report?x=1"`) || !strings.Contains(body, "Report a problem") {
		t.Errorf("code %d, link missing in %.300s", rec.Code, body)
	}
}

func TestReportLinkMailtoOpensSupportPage(t *testing.T) {
	s, err := supportServer(t, "mailto:help@example.com")
	if err != nil {
		t.Fatal(err)
	}
	s.Commit = "abc1234def"
	if got := s.reportURL(httptest.NewRequest("GET", "/docs/hosting", nil)); got != "/support?from=%2Fdocs%2Fhosting" {
		t.Fatalf("reportURL = %q", got)
	}
	// The header links to the page, never to mailto: directly, and the query string is left out.
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/docs?token=secret", nil))
	if body := rec.Body.String(); !strings.Contains(body, `href="/support?from=%2Fdocs"`) || strings.Contains(body, "mailto:") || strings.Contains(body, "token=secret") {
		t.Errorf("header link wrong or leaks the query: %.400s", body)
	}
	// The page shows the address to copy and the email link.
	rec = httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/support?from=/docs/hosting%3Ftoken=secret", nil))
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, ">help@example.com</textarea>") || !strings.Contains(body, "Copy") || !strings.Contains(body, "Open in your email app") || strings.Contains(body, "secret") {
		t.Fatalf("code %d, page = %.600s", rec.Code, body)
	}
	i := strings.Index(body, `href="mailto:`)
	if i < 0 {
		t.Fatalf("no mailto link in %.600s", body)
	}
	raw := body[i+len(`href="`):]
	raw = raw[:strings.Index(raw, `"`)]
	u, err := url.Parse(strings.ReplaceAll(raw, "&amp;", "&"))
	if err != nil || u.Scheme != "mailto" || u.Opaque != "help@example.com" {
		t.Fatalf("bad mailto %q: %v", raw, err)
	}
	q := u.Query()
	if q.Get("subject") != "Mergepace: problem on /docs/hosting" {
		t.Errorf("subject = %q", q.Get("subject"))
	}
	if b := q.Get("body"); !strings.Contains(b, "/docs/hosting") || !strings.Contains(b, "abc1234def") {
		t.Errorf("body = %q", b)
	}
}

func TestSupportPageNeedsMailtoAddress(t *testing.T) {
	for _, env := range []string{"", "https://help.example.com/report"} {
		s, err := supportServer(t, env)
		if err != nil {
			t.Fatal(err)
		}
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/support", nil))
		if rec.Code != http.StatusNotFound {
			t.Errorf("%q: code %d, want 404", env, rec.Code)
		}
	}
}

// The support page links Troubleshooting first and, on the hosted service,
// names the Mergepace team, not "whoever runs this Mergepace".
func TestSupportPageHostedWords(t *testing.T) {
	for _, hosted := range []bool{false, true} {
		s, err := supportServer(t, "mailto:help@example.com")
		if err != nil {
			t.Fatal(err)
		}
		s.Hosted = hosted
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/support", nil))
		body := rec.Body.String()
		if !strings.Contains(body, `href="/docs/troubleshooting"`) {
			t.Errorf("hosted=%v: no Troubleshooting link in %.600s", hosted, body)
		}
		if got := strings.Contains(body, "whoever runs this Mergepace"); got == hosted {
			t.Errorf("hosted=%v: says whoever runs this Mergepace = %v", hosted, got)
		}
		if got := strings.Contains(body, "the Mergepace team"); got != hosted {
			t.Errorf("hosted=%v: says the Mergepace team = %v", hosted, got)
		}
	}
}

// helpReports is the reports in memory, for the web's wiring.
type helpReports struct {
	*fakeLaunchers
	mu    sync.Mutex
	saved []store.SavedReport
}

func (f *helpReports) SaveReport(_ context.Context, r operator.ReportFacts, happened, expected string, now time.Time) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := operator.CheckReport(happened, expected); err != nil {
		return 0, err
	}
	f.saved = append(f.saved, store.SavedReport{ReportFacts: r, Case: int64(len(f.saved) + 1), Happened: happened, Expected: expected, Sent: now})
	return int64(len(f.saved)), nil
}

func (f *helpReports) ReportsOf(_ context.Context, person, _ int64, _ int) ([]store.SavedReport, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []store.SavedReport
	for _, r := range f.saved {
		if r.PersonID == person {
			out = append(out, r)
		}
	}
	return out, nil
}

func (f *helpReports) ReportFor(_ context.Context, person, id int64) (store.SavedReport, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if id < 1 || id > int64(len(f.saved)) || f.saved[id-1].PersonID != person {
		return store.SavedReport{}, false, nil
	}
	return f.saved[id-1], true, nil
}

// reportsSite is a server with sign-in, help.ReportsEnv set to setting, a
// database that keeps reports in memory, and octo (account 1) signed in on
// browser.
func reportsSite(t *testing.T, setting string) (site *httptest.Server, browser *http.Client, db *helpReports) {
	t.Helper()
	t.Setenv(help.ReportsEnv, setting)
	t.Setenv(help.SupportEnv, "")
	db = &helpReports{fakeLaunchers: &fakeLaunchers{saved: map[string]launcher.Launcher{}}}
	site, _, _ = signinAppWith(t, fakeOAuth(t), func(app *Server, _ *auth.Sessions) { app.Launch.Store = db })
	browser, _ = signIn(t, site, "good")
	return site, browser, db
}

func readPage(t *testing.T, c *http.Client, u string) (int, string) {
	t.Helper()
	resp, err := c.Get(u)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// With reports on, every link opens the form for someone signed in, and a
// sent report opens where the answer comes; a person's words are text only.
func TestReportsFormSignedIn(t *testing.T) {
	site, browser, db := reportsSite(t, "on")
	if _, body := readPage(t, browser, site.URL+"/docs/hosting?token=secret"); !strings.Contains(body, `href="/support?from=%2Fdocs%2Fhosting"`) {
		t.Fatalf("no link to the form in %.500s", body)
	}
	code, body := readPage(t, browser, site.URL+"/support?from=/docs/hosting")
	for _, want := range []string{"What happened?", "What did you expect?", "Don't send passwords or keys", securityContact, "/docs/{page...}", "You haven't sent any reports."} {
		if code != http.StatusOK || !strings.Contains(body, want) {
			t.Fatalf("code %d: %q missing in %.1500s", code, want, body)
		}
	}
	form := url.Values{"from": {"/docs/hosting"}, "happened": {"<b>bold</b>\nline two"}, "expected": {"It works."}}
	req, _ := http.NewRequest(http.MethodPost, site.URL+"/support", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", site.URL)
	resp, err := browser.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/support/1?sent=1" {
		t.Fatalf("send: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	if got := db.saved[0]; got.PersonID != 1 || got.Login != "octo" || got.Route != "/docs/{page...}" || len(got.Names) != 0 || got.Owner != "" {
		t.Fatalf("saved %+v", got.ReportFacts)
	}
	code, body = readPage(t, browser, site.URL+"/support/1?sent=1")
	if code != http.StatusOK || !strings.Contains(body, "Sent. Whoever runs this Mergepace answers on this page") ||
		!strings.Contains(body, "&lt;b&gt;bold&lt;/b&gt;") || strings.Contains(body, "<b>bold") {
		t.Fatalf("report page: code %d, %.1500s", code, body)
	}
	// Signed out: how to sign in, as there is no address to write to.
	code, body = readPage(t, noFollowT(t), site.URL+"/support")
	if code != http.StatusOK || !strings.Contains(body, "Sign in to send a report") || strings.Contains(body, "What happened?") {
		t.Fatalf("signed out: code %d, %.800s", code, body)
	}
}

// Without a database the setting changes nothing.
func TestReportsOnNeedDatabase(t *testing.T) {
	t.Setenv(help.ReportsEnv, "on")
	s, err := supportServer(t, "")
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/support", nil))
	if rec.Code != http.StatusNotFound || reportsOn(s) {
		t.Fatalf("code %d, on %v", rec.Code, reportsOn(s))
	}
}

// Without the setting, someone signed in sees /support and its links as
// before: none without an address, the form never.
func TestReportsOffSignedInAsBefore(t *testing.T) {
	site, browser, db := reportsSite(t, "")
	if _, body := readPage(t, browser, site.URL+"/docs/hosting"); strings.Contains(body, "Report a problem") {
		t.Fatalf("link shown with reports off and no address: %.500s", body)
	}
	if code, _ := readPage(t, browser, site.URL+"/support"); code != http.StatusNotFound {
		t.Fatalf("/support: code %d, want 404", code)
	}
	form := url.Values{"from": {"/docs"}, "happened": {"x"}, "expected": {"y"}}
	req, _ := http.NewRequest(http.MethodPost, site.URL+"/support", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", site.URL)
	resp, err := browser.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound || len(db.saved) != 0 {
		t.Fatalf("send: code %d, saved %d", resp.StatusCode, len(db.saved))
	}
}
