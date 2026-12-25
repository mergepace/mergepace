package web

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/web/help"
	"github.com/mergepace/mergepace/internal/web/help/helptest"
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
	*helptest.Reports
}

// reportsSite is a server with sign-in, help.ReportsEnv set to setting, a
// database that keeps reports in memory, and octo (account 1) signed in on
// browser.
func reportsSite(t *testing.T, setting string) (site *httptest.Server, browser *http.Client, db *helpReports) {
	t.Helper()
	t.Setenv(help.ReportsEnv, setting)
	t.Setenv(help.SupportEnv, "")
	db = &helpReports{fakeLaunchers: &fakeLaunchers{saved: map[string]launcher.Launcher{}}, Reports: &helptest.Reports{}}
	site, _, _ = signinAppWith(t, fakeOAuth(t), func(app *Server, _ *auth.Sessions) { app.Launch.Store = db })
	browser, _ = signIn(t, site, "good")
	return site, browser, db
}

// With reports on, every link opens the form for someone signed in, and a
// sent report opens where the answer comes; a person's words are text only.
func TestReportsFormSignedIn(t *testing.T) {
	site, browser, db := reportsSite(t, "on")
	if _, body := getStatus(t, browser, site.URL+"/docs/hosting?token=secret"); !strings.Contains(body, `href="/support?from=%2Fdocs%2Fhosting"`) {
		t.Fatalf("no link to the form in %.500s", body)
	}
	code, body := getStatus(t, browser, site.URL+"/support?from=/docs/hosting")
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
	if got := db.Kept()[0]; got.PersonID != 1 || got.Login != "octo" || got.Route != "/docs/{page...}" || len(got.Names) != 0 || got.Owner != "" {
		t.Fatalf("saved %+v", got.ReportFacts)
	}
	code, body = getStatus(t, browser, site.URL+"/support/1?sent=1")
	if code != http.StatusOK || !strings.Contains(body, "Sent. Whoever runs this Mergepace answers on this page") ||
		!strings.Contains(body, "&lt;b&gt;bold&lt;/b&gt;") || strings.Contains(body, "<b>bold") {
		t.Fatalf("report page: code %d, %.1500s", code, body)
	}
	// Signed out: how to sign in, as there is no address to write to.
	code, body = getStatus(t, noFollowT(t), site.URL+"/support")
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
	if _, body := getStatus(t, browser, site.URL+"/docs/hosting"); strings.Contains(body, "Report a problem") {
		t.Fatalf("link shown with reports off and no address: %.500s", body)
	}
	if code, _ := getStatus(t, browser, site.URL+"/support"); code != http.StatusNotFound {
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
	if resp.StatusCode != http.StatusNotFound || len(db.Kept()) != 0 {
		t.Fatalf("send: code %d, saved %d", resp.StatusCode, len(db.Kept()))
	}
}

// The report page's answers swap alone: the answer box sits outside what
// the page asks for again, a new answer shows in that part, and a closed
// report says beforehand that writing opens it again.
func TestReportAnswerPageWiring(t *testing.T) {
	site, browser, db := reportsSite(t, "on")
	post := func(path string, form url.Values) *http.Response {
		req, _ := http.NewRequest(http.MethodPost, site.URL+path, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", site.URL)
		resp, err := browser.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp
	}
	post("/support", url.Values{"from": {"/docs"}, "happened": {"It broke."}, "expected": {"It works."}})
	_, body := getStatus(t, browser, site.URL+"/support/1")
	live := strings.Index(body, `id="report-live"`)
	box := strings.Index(body, `id="report-message"`)
	if live < 0 || box < 0 || !strings.Contains(body, `hx-get="/support/1/live"`) || !strings.Contains(body, "It's solved") || box < live {
		t.Fatalf("answer page: %.2500s", body)
	}
	if resp := post("/support/1", url.Values{"message": {"More details."}}); resp.Header.Get("Location") != "/support/1?answered=1" {
		t.Fatalf("answer: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	db.TeamAnswers(1, "We found it.", time.Now())
	code, part := getStatus(t, browser, site.URL+"/support/1/live")
	if code != http.StatusOK || !strings.Contains(part, "We found it.") || strings.Contains(part, "<textarea") {
		t.Fatalf("live part: code %d, %.1500s", code, part)
	}
	post("/support/1/solved", nil)
	_, body = getStatus(t, browser, site.URL+"/support/1?solved=1")
	if !strings.Contains(body, "Sending an answer opens it again.") || strings.Contains(body, ">It's solved</button>") {
		t.Fatalf("closed page: %.2500s", body)
	}
	if code, _ := getStatus(t, noFollowT(t), site.URL+"/support/1/live"); code == http.StatusOK {
		t.Errorf("live part open to someone signed out")
	}
}
