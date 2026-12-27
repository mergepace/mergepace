package web

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/safe"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/setupcheck"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/usage"
)

// fakeSetup is a Setup source with canned answers.
type fakeSetup struct {
	rows    []setupcheck.Row
	checked time.Time
	ok      bool
}

func (f *fakeSetup) Latest(string) ([]setupcheck.Row, time.Time, bool) {
	return f.rows, f.checked, f.ok
}

var setupChecked = time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)

func row(key string, st setupcheck.State, title string) setupcheck.Row {
	return setupcheck.Row{Key: key, State: st, Title: title, Detail: title + " detail"}
}

func setupBody(t *testing.T, f *fakeSetup, perm string) string {
	t.Helper()
	site, app := connectorApp(t, perm)
	app.Setup = f
	browser, _ := signIn(t, site, "good")
	code, body := get(t, browser, site.URL+"/settings?repo=acme/app&open=setup")
	if code != http.StatusOK {
		t.Fatalf("got %d\n%s", code, body)
	}
	return body
}

func inOrder(t *testing.T, body string, parts ...string) {
	t.Helper()
	at := 0
	for _, p := range parts {
		i := strings.Index(body[at:], p)
		if i < 0 {
			t.Fatalf("%q missing or out of order\n%s", p, body)
		}
		at += i + len(p)
	}
}

// resetJobFailures gives the test its own empty safe.Default and puts the
// old one back afterwards.
func resetJobFailures(t *testing.T) {
	t.Helper()
	prev := safe.Default
	safe.Default = &safe.Guard{Sleep: func(context.Context, time.Duration) {}}
	t.Cleanup(func() { safe.Default = prev })
}

// tabBodies loads the Overview and the other repository tabs with a signed-in
// admin, keyed by tab path ("" is the Overview).
func tabBodies(t *testing.T, f *fakeSetup) map[string]string {
	t.Helper()
	site, app := connectorApp(t, "admin")
	if f != nil {
		app.Setup = f
	}
	browser, _ := signIn(t, site, "good")
	out := map[string]string{}
	for _, tab := range []string{"", "/merging", "/agents", "/setup"} {
		path := tab
		if tab == "" {
			path = "/today"
		}
		code, body := get(t, browser, site.URL+tabAt(path))
		if code != http.StatusOK {
			t.Fatalf("%q: got %d\n%s", tab, code, body)
		}
		out[tab] = body
	}
	return out
}

// refreshingSetup is fakeSetup that can be checked again (SetupRefresher).
type refreshingSetup struct {
	fakeSetup
	mu        sync.Mutex
	refreshes int
	err       error // Refresh's answer; with it, the check isn't kept
}

func (f *refreshingSetup) Latest(repo string) ([]setupcheck.Row, time.Time, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.fakeSetup.Latest(repo)
}

func (f *refreshingSetup) Refresh(context.Context, string) ([]setupcheck.Row, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.refreshes++
	if errors.Is(f.err, setupcheck.ErrNotListed) {
		f.ok, f.rows = false, nil // the Runner forgets the repository
	}
	if f.err != nil {
		return nil, f.err
	}
	f.checked = f.checked.Add(time.Minute)
	return f.rows, nil
}

func (f *refreshingSetup) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.refreshes
}

// setupHost is the merge tests' GitHub (prHost) plus creating labels and
// changing ruleset 5, with the writes recorded.
type setupHost struct {
	*prHost
	mu       sync.Mutex
	writes   []string // "METHOD path body"
	label    int      // answer label creation with this status (0: created)
	rulesErr int      // answer changes to ruleset 5 with this status (0: done)
	// labelBody, when set, is the body of label creation's error answer.
	labelBody string
	// appIssues and installIssues, when set, are the "issues" permission
	// the App asks for (GET /app) and the installation has (its lookup).
	appIssues, installIssues string
}

func (h *setupHost) serve(w http.ResponseWriter, r *http.Request) {
	write := func() {
		b, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(b)) // GitHub keeps what it's sent
		h.mu.Lock()
		h.writes = append(h.writes, r.Method+" "+r.URL.Path+" "+string(b))
		h.mu.Unlock()
	}
	h.mu.Lock()
	appIssues, installIssues := h.appIssues, h.installIssues
	h.mu.Unlock()
	switch {
	case r.URL.Path == "/app" && appIssues != "":
		fmt.Fprintf(w, `{"slug":"mergepace","permissions":{"issues":%q,"checks":"write"}}`, appIssues)
	case r.URL.Path == "/repos/acme/app/installation" && installIssues != "":
		fmt.Fprintf(w, `{"id":7,"html_url":"https://github.com/organizations/acme/settings/installations/7","permissions":{"issues":%q}}`, installIssues)
	case r.URL.Path == "/repos/acme/app/labels" && r.Method == http.MethodPost:
		write()
		if h.label != 0 {
			body := `{"message":"Resource not accessible by integration"}`
			if h.labelBody != "" {
				body = h.labelBody
			}
			http.Error(w, body, h.label)
			return
		}
		w.WriteHeader(http.StatusCreated)
		io.WriteString(w, `{"name":"agent-ready"}`)
	case r.URL.Path == "/repos/acme/app/rulesets/5" && r.Method != http.MethodGet:
		write()
		if h.rulesErr != 0 {
			http.Error(w, `{"message":"Resource not accessible by integration"}`, h.rulesErr)
			return
		}
		h.prHost.serve(w, r)
	case r.URL.Path == "/repos/acme/app/rulesets" && r.Method == http.MethodPost:
		write()
		h.prHost.serve(w, r)
	default:
		h.prHost.serve(w, r)
	}
}

func (h *setupHost) written() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.writes)
}

func requireRow(state string) setupcheck.Row {
	r := row(setupcheck.KeyRequired, setupcheck.Problem, "Require Mergepace's check")
	r.Problem = state
	if state != string(setupcheck.RequireReady) {
		r.NoteTitle, r.NoteDetail = "Note for "+state, "Note detail."
	} else {
		r.NoteDetail = "You can undo it here."
	}
	return r
}

// labelRow is the task label row with the label missing, as saved before
// rows named the label checked (#2367): its detail tells the case.
func labelRow() setupcheck.Row {
	r := row(setupcheck.KeyTaskLabel, setupcheck.Problem, "Give agents something to do")
	r.Problem, r.Detail = setupcheck.ProblemNoTaskLabel, "Agents take open issues labelled agent-ready, and none have it yet. Mergepace can create the label; then add it to the issues agents may work on."
	return r
}

// setupSite is a signed-in admin (octo) on a server with the GitHub App,
// sign-in, f as its Setup source and h as GitHub.
func setupSite(t *testing.T, f *refreshingSetup) (*httptest.Server, *Server, *setupHost, *http.Client) {
	t.Helper()
	srv, app, ph, browser := signedInMergeSite(t)
	h := &setupHost{prHost: ph}
	gh := githubtest.NewServer(t, http.HandlerFunc(h.serve))
	t.Cleanup(gh.Close)
	app.GitHub = &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
	app.Setup = f
	mountApp(t, srv, app)
	return srv, app, h, browser
}

func press(t *testing.T, c *http.Client, srv, action string) (int, string, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, srv+"/r/acme/app/setup/"+action, nil)
	req.Header.Set("Origin", srv)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header.Get("Location"), string(b)
}

func pressOK(t *testing.T, c *http.Client, srv, action string) {
	t.Helper()
	if code, loc, body := press(t, c, srv, action); code != http.StatusSeeOther || loc != "/settings?repo=acme/app&open=setup" {
		t.Fatalf("%s: %d %q\n%s", action, code, loc, body)
	}
}

// notingSetup is refreshingSetup keeping what was noted, as another
// server copy's note reads back (SetupNotes).
type notingSetup struct {
	*refreshingSetup
	noted setupcheck.Noted
}

func (f *notingSetup) Note(_ context.Context, _ string, n setupcheck.Noted) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.noted = f.noted.Merge(n)
}

func (f *notingSetup) Noted(string) setupcheck.Noted {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.noted
}

// #1536 item 5: the Setup view passes the head its CI offer's check last
// looked at (lastHead) to checkCIOfferSoon, so opening the page at that
// head starts no check, and with none looked at yet it does.
func TestSetupPageChecksOfferOncePerHead(t *testing.T) {
	t.Parallel()

	f := &refreshingSetup{fakeSetup: fakeSetup{ok: true, checked: setupChecked, rows: []setupcheck.Row{
		row(setupcheck.KeyInstalled, setupcheck.Done, "Mergepace is installed"),
	}}}
	srv, app, h, c := setupSite(t, f)
	h.mu.Lock()
	h.perm, h.octo = "admin", "admin"
	h.mu.Unlock()
	forgetPerms(app)
	file := "the file Mergepace made\n"
	app.RepoFiles = &mapFiles{head: "h1", files: map[string]string{".mergepace.yml": "launch:\n  start_event: true\n", workflowPath: file}}
	db := &offerLaunchers{fakeLaunchers: &fakeLaunchers{saved: map[string]launcher.Launcher{}}, offers: map[string]store.CIOffer{}}
	sealer, err := secret.NewSealer(testKey)
	if err != nil {
		t.Fatal(err)
	}
	kinds := new(launcher.Registry)
	kinds.Register(&hostKind{Fake: launcher.Fake{KindName: launcher.KindStartEvent}, files: map[string]bool{"mergepace-launcher.yml": true}})
	app.Launch.Store, app.Launch.Sealer, app.Launch.Kinds = db, sealer, kinds
	db.put(store.CIOffer{Repo: "acme/app", Login: "octo", AccountID: 1, Workflow: "mergepace-launcher.yml", FileSHA: fileSHA([]byte(file)),
		Roles: []string{"builder"}, Tiers: []string{"standard"}, Created: app.Now().UTC().Truncate(time.Microsecond), Failed: ciWhyUnchecked})

	// The last look was at "h1": the page starts no check there.
	app.ciChecks.noteHead("acme/app", "h1")
	if status, _ := get(t, c, srv.URL+"/settings?repo=acme/app&open=setup"); status != http.StatusOK {
		t.Fatalf("setup page: %d", status)
	}
	app.ciChecks.wait(context.Background(), "acme/app", 5*time.Second)
	if db.count() != 0 {
		t.Fatalf("%d launchers added at a head already looked at", db.count())
	}

	// No look yet (a restart): the page starts the check.
	app.ciChecks.mu.Lock()
	app.ciChecks.head = nil
	app.ciChecks.mu.Unlock()
	if status, _ := get(t, c, srv.URL+"/settings?repo=acme/app&open=setup"); status != http.StatusOK {
		t.Fatalf("setup page: %d", status)
	}
	waitUntil(t, "the check to add a launcher", func() bool { return db.count() != 0 })
	if db.count() != 1 {
		o, ok := db.offer()
		t.Fatalf("%d launchers after a look with no head, want 1; offer %+v %v; last head %q", db.count(), o, ok, app.ciChecks.lastHead("acme/app"))
	}
}

// usageSetupDB is the stored reports the Setup page's usage row reads.
type usageSetupDB struct {
	reports []store.UsageReport
	fail    bool
	// ran and unknown are the runs of today's daily rollup, as UsageDays
	// answers them: the coverage the row reads.
	ran, unknown int
}

func (d *usageSetupDB) UsageDays(_ context.Context, repos []string, from, to time.Time) ([]store.UsageDay, error) {
	if d.fail {
		return nil, errors.New("down")
	}
	if d.ran+d.unknown == 0 {
		return nil, nil
	}
	used := 1000.0
	return []store.UsageDay{{Repo: "acme/app", Day: to, Usage: &used, RunsReported: d.ran, RunsNotKnown: d.unknown}}, nil
}

func (d *usageSetupDB) AddUsageReport(context.Context, usage.Report, store.UsageMeta) (int64, bool, error) {
	return 0, false, nil
}

func (d *usageSetupDB) UsageReports(_ context.Context, repo string, from, to time.Time) ([]store.UsageReport, error) {
	if d.fail {
		return nil, errors.New("down")
	}
	var out []store.UsageReport
	for _, r := range d.reports {
		if !r.ReceivedAt.Before(from) && r.ReceivedAt.Before(to) {
			out = append(out, r)
		}
	}
	return out, nil
}

// usageSetupBody is the Setup page (at path) for a person with permission
// perm, with n runs Mergepace started that called in, the first reported of
// them reported (the first snapped of those with a snapshot), and the
// checker's own usage row unknown, as without its input.
func usageSetupBody(t *testing.T, perm, path string, n, reported, snapped int, extra ...store.UsageReport) string {
	t.Helper()
	_, body := usageSetupPage(t, perm, path, nil, n, reported, snapped, extra...)
	return body
}

// usageSetupPage is usageSetupBody with files as the repository's own
// files (nil: none read), and the site's address.
func usageSetupPage(t *testing.T, perm, path string, files route.RepoFiles, n, reported, snapped int, extra ...store.UsageReport) (string, string) {
	t.Helper()
	return usageSetupPageWith(t, perm, path, files, nil, "", n, reported, snapped, extra...)
}

// usageSetupPageWith is usageSetupPage with the repository's launchers, and
// the launcher every started run came from.
func usageSetupPageWith(t *testing.T, perm, path string, files route.RepoFiles, ls []launcher.Launcher, startedBy string, n, reported, snapped int, extra ...store.UsageReport) (string, string) {
	t.Helper()
	site, app, browser := usageSetupApp(t, perm, ls, startedBy, n, reported, snapped, extra...)
	app.RepoFiles = files
	code, body := get(t, browser, site.URL+"/settings?repo=acme/app&open=setup"+path)
	if code != http.StatusOK {
		t.Fatalf("got %d\n%s", code, body)
	}
	return site.URL, body
}

// usageSetupApp is the site usageSetupPageWith reads, the app and a
// browser signed in with permission perm.
func usageSetupApp(t *testing.T, perm string, ls []launcher.Launcher, startedBy string, n, reported, snapped int, extra ...store.UsageReport) (*httptest.Server, *Server, *http.Client) {
	t.Helper()
	now := time.Now()
	var starts []launcher.Start
	db := &usageSetupDB{reports: extra, ran: reported, unknown: n - reported}
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("s-%04d", i)
		starts = append(starts, launcher.Start{ID: id, Repo: "acme/app", At: now.Add(-time.Duration(5+i) * time.Hour),
			CalledIn: now.Add(-time.Duration(5+i) * time.Hour), Result: launcher.ResultSent, LauncherID: startedBy})
		if i < reported {
			kind := "final"
			if i < snapped {
				kind = "snapshot"
			}
			r := store.UsageReport{ReceivedAt: now.Add(-time.Duration(4+i) * time.Hour)}
			r.Repo, r.StartID, r.Kind = "acme/app", id, kind
			db.reports = append(db.reports, r)
		}
	}
	site, app := connectorApp(t, perm)
	app.Setup = &fakeSetup{ok: true, checked: setupChecked, rows: []setupcheck.Row{
		row(setupcheck.KeyInstalled, setupcheck.Done, "Mergepace is installed"),
		{Key: setupcheck.KeyUsageReport, State: setupcheck.Unknown, Title: "Agents report their usage", Detail: "Mergepace couldn't check this just now."},
	}}
	app.Usage = db
	sdb := newStartsDB(starts...)
	for _, l := range ls {
		sdb.saved[l.ID] = l
	}
	app.Launch.Store = sdb
	browser, _ := signIn(t, site, "good")
	return site, app, browser
}

func ptr[T any](v T) *T { return &v }

// usageSnippets are the texts the page's copy boxes hold, by id.
func usageSnippets(t *testing.T, body string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, m := range regexp.MustCompile(`(?s)<textarea readonly rows="3" id="(copy-usage-[a-z-]+)"[^>]*>(.*?)</textarea>`).FindAllStringSubmatch(body, -1) {
		out[m[1]] = html.UnescapeString(m[2])
	}
	return out
}

// failingFiles is a code host that can't be read.
type failingFiles struct{}

func (failingFiles) DefaultHead(context.Context, string, string) (string, string, error) {
	return "", "", errors.New("down")
}

func (failingFiles) ReadFile(context.Context, string, string, string, string) ([]byte, bool, error) {
	return nil, false, errors.New("down")
}

// runsAsSite is a signed-in admin's Setup page (octo, account 1) for
// acme/app with three launchers: l-1, a reviewer routine that runs as no
// one, so its reviewer start s-00000000a1 gets no approval key, and whose
// approval was refused through the connector; l-2, a reviewer launcher
// that runs as mallory and gives no key; l-3, a builder that runs as no
// one. set changes octo's access on GitHub ("admin", "write", "outage").
func runsAsSite(t *testing.T) (site *httptest.Server, app *Server, db *startsDB, browser *http.Client, set func(string)) {
	t.Helper()
	site, app = connectorApp(t, "admin")
	set, _ = permSwitch(t, app, "admin")
	app.Setup = &fakeSetup{ok: true, checked: setupChecked, rows: []setupcheck.Row{row(setupcheck.KeyInstalled, setupcheck.Done, "Mergepace is installed")}}
	db = withReviewerKey(t, app, "", 0)
	db.saved["l-1"] = launcher.Launcher{ID: "l-1", Repo: "acme/app", Host: "github.com", RepoID: "4242", Kind: "claude_code_task",
		Role: launcher.RoleReviewer, Tier: "standard"}
	db.saved["l-2"] = launcher.Launcher{ID: "l-2", Repo: "acme/app", Kind: "claude_code_task", Role: launcher.RoleReviewer, Tier: "strong",
		RunsAs: "mallory", RunsAsID: 9, CreatedBy: "mallory", CreatedByID: 9}
	db.saved["l-3"] = launcher.Launcher{ID: "l-3", Repo: "acme/app", Host: "github.com", RepoID: "4242", Kind: "claude_code_task",
		Role: launcher.RoleBuilder}
	app.Events.Add(events.Event{At: time.Now().Add(-time.Minute), Repo: "acme/app", Kind: events.ApproveRefused, PR: 42,
		Agent: "octo/reviewer-s-00000000a1", MakerID: 1})
	browser, _ = signIn(t, site, "good")
	return site, app, db, browser, set
}

// pressForm presses a Setup button with form fields, as the page's form
// sends them.
func pressForm(t *testing.T, c *http.Client, srv, action string, v url.Values, bearer string) (int, string, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, srv+"/r/acme/app/setup/"+action, strings.NewReader(v.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", srv)
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header.Get("Location"), string(b)
}

// takeTasksSite is an admin's Setup page for a repository in Watch only,
// with one step still being read and one done.
func takeTasksSite(t *testing.T) (*httptest.Server, *Server, *setupHost, *http.Client, *refreshingSetup) {
	t.Helper()
	f := &refreshingSetup{fakeSetup: fakeSetup{ok: true, checked: setupChecked, rows: []setupcheck.Row{
		row(setupcheck.KeyInstalled, setupcheck.Done, "Mergepace is installed"),
	}}}
	srv, app, h, c := setupSite(t, f)
	setModeForTest(t, app, "acme/app", settings.ModeWatch)
	return srv, app, h, c, f
}

// pressHX presses a Setup button as htmx does: from the list "in" (the
// row's hx-vals), asking for a part of the page.
func pressHX(t *testing.T, c *http.Client, srv, action, in string) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, srv+"/r/acme/app/setup/"+action, strings.NewReader(url.Values{"in": {in}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", srv)
	req.Header.Set("HX-Request", "true")
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

// pressUsage presses "Add the usage report" on site as browser.
func pressUsage(t *testing.T, browser *http.Client, site string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, site+"/r/acme/app/setup/"+setupUsageReport, nil)
	req.Header.Set("Origin", site)
	resp, err := browser.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// fakePendingLinks is a levels database that has only the server file's
// pending links.
type fakePendingLinks struct {
	LevelsStore
	list []store.PendingLink
	more bool
}

func (f *fakePendingLinks) PendingLinks(_ context.Context, max int) ([]store.PendingLink, bool, error) {
	if len(f.list) > max {
		return f.list[:max], true, nil
	}
	return f.list, f.more, nil
}

// openMore is the query that draws Rules' More in the page: the Rules page
// loads it only when it is opened (#6056).
func openMore(page string) string {
	if strings.HasSuffix(page, "/rules") {
		return "?open=more"
	}
	return ""
}
