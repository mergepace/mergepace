package web

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/route"
)

// webTest is a running web app and the fake GitHub behind it.
type webTest struct {
	App *Server
	Srv *httptest.Server // the app's pages and API
	GH  *httptest.Server // the fake GitHub the app's client reads
}

// webTestOpt changes how newWebTest builds the app.
type webTestOpt func(*webTestBuild)

type webTestBuild struct {
	gh    *httptest.Server
	cfg   config.Config
	tune  []func(*Server)
	start []func(*Server)
}

// withGitHub makes gh the fake GitHub the app reads (default: fakeGitHub).
func withGitHub(gh *httptest.Server) webTestOpt {
	return func(b *webTestBuild) { b.gh = gh }
}

// withConfig changes the app's config before it is built.
func withConfig(f func(*config.Config)) webTestOpt {
	return func(b *webTestBuild) { f(&b.cfg) }
}

// withServer changes the app after it is built and before it serves.
func withServer(f func(*Server)) webTestOpt {
	return func(b *webTestBuild) { b.tune = append(b.tune, f) }
}

// withAPIToken sets the server-wide access key.
func withAPIToken(token string) webTestOpt {
	return withServer(func(s *Server) { s.APIToken = token })
}

// withTokens gives the app a router with an empty claim store and a signer
// for agent access keys.
func withTokens() webTestOpt {
	return withServer(func(s *Server) {
		store, _ := lease.Open("")
		s.Router = &route.Router{Src: s.GitHub, Leases: store, Config: s.Config, Now: time.Now}
		s.Tokens, _ = agenttoken.NewSigner(testKey)
	})
}

// withAppHost makes the GitHub App's calls go to host (its address is
// host's own).
func withAppHost(t *testing.T, host *httptest.Server) webTestOpt {
	return withServer(func(s *Server) { s.App = ghapp.New(1, testAppKey(t), host.URL) })
}

// withAppAt makes the GitHub App's API address base (as a server sets it,
// e.g. https://api.github.com), served by the fake GitHub App host for slug.
func withAppAt(t *testing.T, slug, base string) webTestOpt {
	host := githubtest.AppHost(t, slug)
	return withServer(func(s *Server) { s.App = appAt(t, base, host, testAppKey(t)) })
}

// withQuietReports stops the 7-day reports a young server starts (#2047) and
// waits for page jobs before the test ends (#3823).
func withQuietReports() webTestOpt {
	return withServer(func(s *Server) { s.runReport = func(*job) {} })
}

// newWebTest builds the web app against a fake GitHub, serves it, and
// closes everything when t finishes. It is the one builder for web tests:
// a test that needs something else adds an option here instead of building
// its own server.
func newWebTest(t *testing.T, opts ...webTestOpt) *webTest {
	t.Helper()
	b := &webTestBuild{cfg: config.Default()}
	for _, o := range opts {
		o(b)
	}
	if b.gh == nil {
		b.gh = fakeGitHub(t)
		t.Cleanup(b.gh.Close)
	}
	app, err := New(&github.Client{BaseURL: b.gh.URL, HTTP: githubtest.HTTP(b.gh)}, b.cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range b.tune {
		f(app)
	}
	letGo(t, app.waitBackground) // registered first, so it runs after srv closes (#3823)
	srv := serveApp(t, app)
	return &webTest{App: app, Srv: srv, GH: b.gh}
}

// servedApps maps a test site's host:port to the *Server behind it, so get can
// settle that server's background work.
var servedApps sync.Map

// serveApp serves app's pages and API for the test and closes them when t
// finishes. It is the one place a test turns a *Server into a site: it keeps
// the *Server, so get can settle its background work before a /live read.
func serveApp(t *testing.T, app *Server) *httptest.Server {
	t.Helper()
	return mountApp(t, newSite(), app)
}

// siteHandler serves the app mounted on a test site last. The switch is
// atomic, so a request that arrives while an app is mounted (another test's
// late one, on a reused port) is never a data race (#377).
type siteHandler struct{ app atomic.Pointer[http.Handler] }

func (h *siteHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	app := h.app.Load()
	if app == nil {
		http.Error(w, "no app is mounted on this test site yet", http.StatusServiceUnavailable)
		return
	}
	(*app).ServeHTTP(w, r)
}

// newSite is a started site with no app yet, for a test that needs its
// address to build the app: mountApp then serves the app on it.
func newSite() *httptest.Server { return httptest.NewServer(&siteHandler{}) }

// mountApp is serveApp for a site a test started itself (to know its address
// before the app is built, or to serve over TLS): it serves app on srv, in
// place of any app mounted before. A started site must come from newSite.
func mountApp(t *testing.T, srv *httptest.Server, app *Server) *httptest.Server {
	t.Helper()
	site, ok := srv.Config.Handler.(*siteHandler)
	if !ok {
		if srv.URL != "" { // set by Start
			t.Fatal("mountApp: start the site with newSite, so an app can be mounted while it serves")
		}
		site = &siteHandler{}
		srv.Config.Handler = site
	}
	h := app.Handler()
	site.app.Store(&h)
	addr := srv.Listener.Addr().String() // known before an unstarted site starts
	servedApps.Store(addr, app)
	letGo(t, func() {
		srv.Close()
		servedApps.Delete(addr)
		site.app.CompareAndSwap(&h, nil)
		app.pagesMu.Lock()
		clear(app.pages) // parsed again if a job still draws one
		app.pagesMu.Unlock()
	})
	return srv
}

// letGo is t.Cleanup for an f that holds a *Server: once f has run, nothing
// t keeps holds what f held. The testing package keeps every parallel test,
// with its cleanups that already ran, until the whole pass over the package
// ends. mountApp also empties what is large in a server (its routes and
// parsed pages), for a test that holds the server in a cleanup of its own.
// Without the two, a pass held thousands of servers, and ten passes with
// -race ran out of memory (#1534).
func letGo(t *testing.T, f func()) {
	t.Cleanup(func() {
		run := f
		f = nil
		run()
	})
}

// Hand-written GitHub routes in web tests (a handler that switches on a
// "/repos/…" or "/app/…" path) are what githubtest.Routes and AppHost
// replace. The files below still have theirs; each moves off the list when
// it is next touched. A file that is not on the list and writes one fails
// the test below: use githubtest, or wrap a githubtest.Routes handler.
var handWrittenGitHubRoutes = []string{
	"accessfacts_test.go",
	"account_test.go",
	"admin_test.go",
	"agentdetect_test.go",
	"api_test.go",
	"approve_tokens_test.go",
	"check_not_decided_test.go",
	"check_post_again_test.go",
	"check_queue_test.go",
	"check_recheck_saved_test.go",
	"check_test.go",
	"dispatch_claims_test.go",
	"dispatch_conflicts_test.go",
	"dispatch_test.go",
	"firstrun_test.go",
	"fresh_test.go",
	"hoststate_test.go",
	"issuetemplates_test.go",
	"launchers_add_test.go",
	"launchers_roles_test.go",
	"layout_test.go",
	"levelauth_test.go",
	"levelpages_test.go",
	"levels_test.go",
	"mcp_refusal_test.go",
	"mcp_test.go",
	"merge_host_test.go",
	"merge_test.go",
	"mode_test.go",
	"needsperson_helpers_test.go",
	"org_delete_run_test.go",
	"org_delete_test.go",
	"overview_test.go",
	"principlecheck_test.go",
	"projects_test.go",
	"removed_test.go",
	"repo_orgrepos_test.go",
	"repo_running_test.go",
	"repo_stuck_test.go",
	"repolive_test.go",
	"report_agents_test.go",
	"report_changes_test.go",
	"report_test.go",
	"report_usage_test.go",
	"server_test.go",
	"settings_docs_test.go",
	"settings_labels_test.go",
	"settings_rulespage_test.go",
	"settings_test.go",
	"setup_events_test.go",
	"setup_knownpulls_test.go",
	"setup_test.go",
	"signin_test.go",
	"stats_test.go",
	"statusissue_test.go",
	"stop_using_test.go",
	"stopusing_helpers_test.go",
	"stuckunread_test.go",
	"tokens_test.go",
	"webhook_checks_test.go",
	"webhook_issues_test.go",
	"webhook_jobs_test.go",
	"webhook_main_test.go",
	"webhook_removal_test.go",
	"webhook_seen_test.go",
	"webhook_test.go",
}

var gitHubRoute = regexp.MustCompile(`(?:URL\.Path|\bp)\s*(?:==|!=)\s*"/(?:repos|app|installation|user|orgs)[/"]|HasPrefix\((?:r\.URL\.Path|p),\s*"/(?:repos|app|installation|user|orgs)[/"]|case\s+"/(?:repos|app|installation)[/"]`)

func TestNoNewHandWrittenGitHubRoutes(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob("*_test.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if f == "webtest_test.go" || slices.Contains(handWrittenGitHubRoutes, f) {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(b), "\n") {
			if gitHubRoute.MatchString(line) {
				t.Errorf("%s:%d writes a GitHub route by hand. Use githubtest.Routes or githubtest.AppHost (or wrap them), so every fake GitHub is one.", f, i+1)
			}
		}
	}
}

// ownAppServer is a test serving a *Server's Handler on a site of its own,
// which serveApp and mountApp do (#129).
var ownAppServer = regexp.MustCompile(`httptest\.New(?:TLS|Unstarted)?Server\(\s*\w+\.Handler\(\)\s*\)|Config\.Handler\s*=\s*\w+\.Handler\(\)`)

func TestAppSitesUseServeApp(t *testing.T) {
	t.Parallel()
	if !ownAppServer.MatchString("srv := httptest.NewServer(app.Handler())") || !ownAppServer.MatchString("site.Config.Handler = app.Handler()") {
		t.Fatal("ownAppServer misses a test building its own site")
	}
	files, err := filepath.Glob("*_test.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if f == "webtest_test.go" {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(b), "\n") {
			if ownAppServer.MatchString(line) {
				t.Errorf("%s:%d serves an app on a site of its own. Use serveApp (or mountApp for a site you started), so get can settle its background work.", f, i+1)
			}
		}
	}
}

// A site may get requests while its app is mounted or replaced: another
// test's late request can reach it on a reused port. Under -race this
// failed every test running beside it (#377).
func TestMountAppWhileServing(t *testing.T) {
	t.Parallel()
	site := newWebTest(t)
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
				if resp, err := site.Srv.Client().Get(site.Srv.URL + "/healthz"); err == nil {
					resp.Body.Close()
				}
			}
		}
	}()
	for range 20 {
		mountApp(t, site.Srv, site.App)
	}
	close(stop)
	<-done
}
