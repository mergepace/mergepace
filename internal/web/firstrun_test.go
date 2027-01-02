package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"

	"github.com/mergepace/mergepace/internal/agents"
	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/setupcheck"
	"github.com/mergepace/mergepace/internal/web/ui"
)

// firstHost plays GitHub for a fresh account: nothing installed until
// installed is set, then acme/app; it records the labels created.
type firstHost struct {
	installed atomic.Bool
	perm      atomic.Value // the person's permission on acme/app
	labels    atomic.Int32 // labels created
	installs  atomic.Int32 // reads of the person's installations
	second    atomic.Bool  // acme/two is installed too
	many      atomic.Bool  // installation 7 holds 250 more repositories (acme/rNNN)
	noIssues  atomic.Bool  // installation 7 hasn't accepted Issues: write
	apps      atomic.Int32 // reads of the App's own permissions
	lookups   atomic.Int32 // reads of acme/app's installation
	rules     atomic.Bool  // acme/app's branch rules can be read (none require Mergepace's check)
	solo      atomic.Bool  // the person is the only one with write access to acme/app
	// requests answers /app/installation-requests (nil: 404).
	requests atomic.Pointer[http.HandlerFunc]
}

func (h *firstHost) serve(w http.ResponseWriter, r *http.Request) {
	switch p := r.URL.Path; {
	case p == "/login/oauth/access_token":
		r.ParseForm()
		if r.Form.Get("code") != "good" {
			io.WriteString(w, `{"error":"bad_verification_code"}`)
			return
		}
		io.WriteString(w, `{"access_token":"ghu_user","expires_in":28800}`)
	case p == "/user":
		io.WriteString(w, `{"login":"octo","id":1}`)
	case p == "/user/installations":
		h.installs.Add(1)
		if !h.installed.Load() {
			io.WriteString(w, `{"installations":[]}`)
			return
		}
		io.WriteString(w, `{"installations":[{"id":7}]}`)
	case p == "/user/installations/7/repositories":
		if h.many.Load() {
			// acme/app, then acme/r000…acme/r249, 100 a page.
			names := []string{"acme/app"}
			for i := range 250 {
				names = append(names, fmt.Sprintf("acme/r%03d", i))
			}
			page, _ := strconv.Atoi(r.URL.Query().Get("page"))
			page = max(page, 1)
			lo, hi := min((page-1)*100, len(names)), min(page*100, len(names))
			var b strings.Builder
			for i, n := range names[lo:hi] {
				if i > 0 {
					b.WriteString(",")
				}
				fmt.Fprintf(&b, `{"full_name":%q}`, n)
			}
			io.WriteString(w, `{"repositories":[`+b.String()+`]}`)
			return
		}
		if h.second.Load() {
			io.WriteString(w, `{"repositories":[{"full_name":"acme/app"},{"full_name":"acme/two"}]}`)
			return
		}
		io.WriteString(w, `{"repositories":[{"full_name":"acme/app"}]}`)
	case p == "/app/installation-requests":
		if f := h.requests.Load(); f != nil {
			(*f)(w, r)
			return
		}
		http.NotFound(w, r)
	case p == "/app":
		h.apps.Add(1)
		io.WriteString(w, `{"slug":"mergepace","permissions":{"issues":"write","contents":"read"}}`)
	case p == "/repos/acme/app/installation":
		h.lookups.Add(1)
		if !h.installed.Load() {
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
			return
		}
		if h.noIssues.Load() {
			io.WriteString(w, `{"id":7,"permissions":{"issues":"read","contents":"read"}}`)
			return
		}
		io.WriteString(w, `{"id":7,"permissions":{"issues":"write","contents":"read"}}`)
	case p == "/repos/other/secret/installation":
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
	case p == "/app/installations/7/access_tokens":
		io.WriteString(w, `{"token":"ghs_x","expires_at":"2099-01-01T00:00:00Z"}`)
	case p == "/repos/acme/app/collaborators" && h.solo.Load():
		io.WriteString(w, `[{"login":"octo","type":"User"}]`)
	case p == "/repos/acme/app/collaborators/octo/permission":
		io.WriteString(w, `{"permission":"`+h.perm.Load().(string)+`","user":{"id":1}}`)
	case p == "/repos/acme/app" && r.Method == http.MethodGet:
		io.WriteString(w, `{"default_branch":"main","id":42}`)
	case p == "/repos/acme/app/rules/branches/main" && h.rules.Load():
		io.WriteString(w, `[]`)
	// What a strict CI read (CommitCIFor) reads besides the check runs
	// (#1755): no statuses, no check suite running, main not protected.
	case strings.HasPrefix(p, "/repos/acme/app/commits/") && strings.HasSuffix(p, "/statuses"):
		io.WriteString(w, `[]`)
	case strings.HasPrefix(p, "/repos/acme/app/commits/") && strings.HasSuffix(p, "/check-suites"):
		io.WriteString(w, `{"total_count":0,"check_suites":[]}`)
	case p == "/repos/acme/app/branches/main":
		io.WriteString(w, `{"name":"main","protected":false}`)
	case p == "/repos/acme/app/issues" || p == "/repos/acme/app/pulls":
		io.WriteString(w, `[]`) // a new repository: no task yet
	case p == "/repos/acme/app/labels" && r.Method == http.MethodPost:
		h.labels.Add(1)
		w.WriteHeader(http.StatusCreated)
		io.WriteString(w, `{"name":"agent-ready"}`)
	default:
		http.NotFound(w, r)
	}
}

// firstFiles is the repository's own .mergepace.yml, changeable; its head
// follows the file, as a push would move it.
type firstFiles struct {
	mu    sync.Mutex
	file  string
	found bool
	heads int // DefaultHead calls
	// changed runs after set: firstApp moves the server's clock past
	// firstRunHeadFresh, as if the page's next check came after it.
	changed func()
}

func (f *firstFiles) set(file string, found bool) {
	f.mu.Lock()
	f.file, f.found = file, found
	changed := f.changed
	f.mu.Unlock()
	if changed != nil {
		changed()
	}
}

func (f *firstFiles) headReads() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.heads
}

func (f *firstFiles) DefaultHead(context.Context, string, string) (string, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.heads++
	h := sha256.Sum256([]byte(f.file + strings.Repeat("!", map[bool]int{true: 1}[f.found])))
	return "main", hex.EncodeToString(h[:8]), nil
}

func (f *firstFiles) ReadFile(context.Context, string, string, string, string) ([]byte, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return []byte(f.file), f.found, nil
}

// firstClock is the server's clock in firstApp: the real time, moved on
// by a test.
type firstClock struct{ ahead atomic.Int64 }

func (c *firstClock) now() time.Time      { return time.Now().Add(time.Duration(c.ahead.Load())) }
func (c *firstClock) add(d time.Duration) { c.ahead.Add(int64(d)) }

// firstSetup is a Setup source whose task label row a test changes.
type firstSetup struct {
	mu    sync.Mutex
	label setupcheck.Row
	// extra are the other rows a test adds (the tests row).
	extra []setupcheck.Row
}

func (f *firstSetup) setExtra(rows ...setupcheck.Row) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.extra = rows
}

func (f *firstSetup) set(r setupcheck.Row) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.label = r
}

func (f *firstSetup) Latest(string) ([]setupcheck.Row, time.Time, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]setupcheck.Row{f.label}, f.extra...), time.Now(), true
}

// labelMissingRow and labelThereRow are the task label row, as the Setup
// checks write it.
var (
	labelMissingRow = setupcheck.Row{Key: setupcheck.KeyTaskLabel, State: setupcheck.Problem, Problem: setupcheck.ProblemNoTaskLabel, Label: "agent-ready",
		Detail: "Agents take open issues labelled agent-ready, and none have it yet. Mergepace can create the label; then add it to the issues agents may work on."}
	labelThereRow = setupcheck.Row{Key: setupcheck.KeyTaskLabel, State: setupcheck.Done, Label: "agent-ready", Detail: "agent-ready"}
)

// firstApp is a server with sign-in and the GitHub App, on firstHost.
func firstApp(t *testing.T) (*httptest.Server, *Server, *firstHost, *firstFiles, *firstSetup) {
	t.Helper()
	return firstAppWith(t, nil)
}

// firstAppWith is firstApp with prep run on the server before it starts.
func firstAppWith(t *testing.T, prep func(*Server)) (*httptest.Server, *Server, *firstHost, *firstFiles, *firstSetup) {
	t.Helper()
	h := &firstHost{}
	h.perm.Store("admin")
	gh := httptest.NewTLSServer(http.HandlerFunc(h.serve))
	t.Cleanup(gh.Close)
	key := testAppKey(t)
	app := appAt(t, "https://api.github.com", gh, key)
	client := &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh), RepoToken: app.RepoToken}
	s, err := New(client, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	store, _ := lease.Open("")
	s.Settings = &settings.Store{Base: config.Default()}
	s.Router = &route.Router{Src: client, Leases: store, Config: config.Default(), ConfigFor: byName(s.Settings), Now: time.Now}
	s.App = app
	s.Tokens, _ = agenttoken.NewSigner(testKey)
	clock := &firstClock{}
	s.Now = clock.now
	files := &firstFiles{changed: func() { clock.add(firstRunHeadFresh) }}
	s.RepoFiles = files
	setup := &firstSetup{label: labelMissingRow}
	s.Setup = setup
	site := httptest.NewUnstartedServer(nil)
	s.Auth, err = auth.New(auth.Config{ClientID: "cid", ClientSecret: "sec", PublicURL: "http://" + site.Listener.Addr().String(),
		GitHubURL: gh.URL, APIURL: gh.URL, HTTP: gh.Client()})
	if err != nil {
		t.Fatal(err)
	}
	if prep != nil {
		prep(s)
	}
	mountApp(t, site, s)
	site.Start()
	t.Cleanup(site.Close)
	return site, s, h, files, setup
}

// pageOK gets u and fails unless it answers 200. The install's return
// address (/installed) answers with the lasting address of the screen
// (installedHref): pageOK goes there, as a browser does.
func pageOK(t *testing.T, c *http.Client, u string) string {
	t.Helper()
	var code int
	var body string
	if strings.Contains(u, "/installed?setup_action=install") {
		resp, err := c.Get(u)
		if err != nil {
			t.Fatal(err)
		}
		loc := resp.Header.Get("Location")
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		switch {
		case resp.StatusCode == http.StatusOK: // the question of which workspace: asked in place
			code, body = resp.StatusCode, string(raw)
		case resp.StatusCode == http.StatusSeeOther && strings.HasPrefix(loc, "/start?"):
			code, body = get(t, c, strings.SplitN(u, "/installed?", 2)[0]+loc)
		default:
			t.Fatalf("%s: %d to %q, want the lasting address /start?…", u, resp.StatusCode, loc)
		}
	} else {
		code, body = get(t, c, u)
	}
	if code != http.StatusOK {
		t.Fatalf("%s: %d\n%s", u, code, body)
	}
	return body
}

// onboarding is the onboarding_step events recorded, by step.
func onboarding(s *Server) map[string]bool {
	out := map[string]bool{}
	list, _ := s.Events.Pending()
	for _, e := range list {
		if e.Kind == events.OnboardingStep {
			out[e.Detail] = true
		}
	}
	return out
}

// Nothing is written while the file doesn't turn it on, or turns it off,
// or can't be read; a person without admin access is told to ask one.
func TestFirstRunLabelOnlyWhenTheFileSaysSo(t *testing.T) {
	t.Parallel()

	_, s, h, files, _ := firstApp(t)
	h.installed.Store(true)
	for _, file := range []string{"", "tasks:\n  create_label: false\n", "tasks:\n  create_label: maybe\n", "alerts:\n  issue: true\n"} {
		files.set(file, file != "")
		if s.labelFromFile(context.Background(), "acme/app") {
			t.Fatalf("%q: the label counts as made", file)
		}
	}
	if h.labels.Load() != 0 {
		t.Fatalf("%d labels made without tasks.create_label: true", h.labels.Load())
	}
}

// A push that changes .mergepace.yml makes the label; other pushes read
// nothing.
func TestFirstRunLabelAfterPush(t *testing.T) {
	t.Parallel()

	_, s, h, files, _ := firstApp(t)
	h.installed.Store(true)
	files.set(config.CreateLabelLines, true)
	s.labelAfterPush("acme/app", []webhookCommit{{Modified: []string{"README.md"}}})
	settleBackground(t, s)
	if h.labels.Load() != 0 {
		t.Fatal("a push that didn't touch .mergepace.yml made the label")
	}
	s.labelAfterPush("acme/app", []webhookCommit{{Added: []string{config.FileName}}})
	waitUntil(t, "the label after the push", func() bool { return h.labels.Load() != 0 })
	if h.labels.Load() != 1 {
		t.Fatalf("%d labels made after the push", h.labels.Load())
	}
}

// Waiting for the organization's owner: the page checks again, forgetting
// the list each time, and turns into the installed state.
func TestInstalledRequestTurnsIntoInstalled(t *testing.T) {
	t.Parallel()

	site, _, h, _, _ := firstApp(t)
	browser, _ := signIn(t, site, "good")
	body := pageOK(t, browser, site.URL+"/installed?setup_action=request&installation_id=7")
	if !strings.Contains(body, "Waiting for an organization&#39;s owner to accept Mergepace.") ||
		!strings.Contains(body, `hx-get="/start/part?waiting=1&amp;had="`) || !strings.Contains(body, `hx-trigger="every 30s"`) {
		t.Fatalf("waiting\n%s", body)
	}
	if body := pageOK(t, browser, site.URL+"/start/part?waiting=1&had="); !strings.Contains(body, "Waiting for an organization") {
		t.Fatalf("still waiting\n%s", body)
	}
	h.installed.Store(true)
	// The check sends the page on to the lasting address, not a part of it.
	resp, err := browser.Get(site.URL + "/start/part?waiting=1&had=")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if to := resp.Header.Get("HX-Redirect"); resp.StatusCode != http.StatusNoContent || to != "/start?repo=acme%2Fapp&step=agent&installed=1" {
		t.Fatalf("accepted: %d, HX-Redirect %q", resp.StatusCode, to)
	}
	body = pageOK(t, browser, site.URL+"/start?repo=acme%2Fapp&step=agent&installed=1")
	if !strings.Contains(body, "Mergepace is installed on acme/app.") || strings.Contains(body, "waiting=1") {
		t.Fatalf("accepted\n%s", body)
	}
}

// /installed trusts no installation_id: with nothing the person can see,
// or no setup_action, it goes home. It forgets only this person's list.
func TestInstalledShowsOnlyWhatThePersonSees(t *testing.T) {
	t.Parallel()

	site, _, h, _, _ := firstApp(t)
	a, _ := signIn(t, site, "good")
	b, _ := signIn(t, site, "good")
	pageOK(t, a, site.URL+"/")
	pageOK(t, b, site.URL+"/")
	for _, u := range []string{"/installed?setup_action=install&installation_id=99", "/installed?installation_id=7", "/installed?setup_action=update"} {
		code, _ := get(t, a, site.URL+u)
		resp, err := a.Get(site.URL + u)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if code != http.StatusSeeOther || resp.Header.Get("Location") != "/" {
			t.Fatalf("%s: %d %q", u, code, resp.Header.Get("Location"))
		}
	}
	h.installed.Store(true)
	pageOK(t, a, site.URL+"/installed?setup_action=install&installation_id=7")
	if body := pageOK(t, b, site.URL+"/"); !strings.Contains(body, firstPickTitle) {
		t.Fatalf("another session's list was forgotten too\n%s", body)
	}
	// #2768: /start sends people to the Setup tab.
	for _, tc := range []struct{ path, to string }{{"/start?repo=acme/app", "/r/acme/app/setup?open=setup"}, {"/start", "/r/acme/app/setup?open=setup"}} {
		leadsTo(t, a, site.URL, tc.path, tc.to)
	}
	// A repository the person can't see is never shown.
	if code, _ := get(t, a, site.URL+"/start?repo=other/secret"); code != http.StatusSeeOther {
		t.Fatalf("/start for a repository the person can't see: %d", code)
	}
	if code, _ := get(t, a, site.URL+"/start/task?repo=other/secret"); code != http.StatusNotFound {
		t.Fatalf("/start/task for a repository the person can't see: %d", code)
	}
}

// With two or more repositories, /start (no ?repo=) opens the home page,
// and ?repo= still goes to that repository's Setup.
func TestStartWithManyRepositoriesOpensHome(t *testing.T) {
	t.Parallel()

	site, _, h, _, _ := firstApp(t)
	h.installed.Store(true)
	h.second.Store(true)
	c, _ := signIn(t, site, "good")
	for _, tc := range []struct{ path, to string }{{"/start", "/"}, {"/start?repo=acme/two", "/r/acme/two/setup?open=setup"}} {
		leadsTo(t, c, site.URL, tc.path, tc.to)
	}
}

// "Write a first task" opens the new-issue page with the label and a
// Paths: line; a folder that isn't the repository's is refused.
func TestFirstRunWriteTask(t *testing.T) {
	t.Parallel()

	site, _, h, _, _ := firstApp(t)
	h.installed.Store(true)
	browser, _ := signIn(t, site, "good")
	resp, err := browser.Get(site.URL + "/start/task?repo=acme/app&folder=")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	loc, _ := url.Parse(resp.Header.Get("Location"))
	if resp.StatusCode != http.StatusSeeOther || loc.Path != "/acme/app/issues/new" ||
		loc.Query().Get("labels") != "agent-ready" || strings.Contains(loc.Query().Get("body"), "Paths:") {
		t.Fatalf("%d %s", resp.StatusCode, loc)
	}
	if code, _ := get(t, browser, site.URL+"/start/task?repo=acme/app&folder=../x"); code != http.StatusBadRequest {
		t.Fatalf("a folder not in the repository: %d", code)
	}
}

// Overview, Agents and Setup point to the next step until the first run
// is done.
func TestFirstRunEmptyStatesPointToTheNextStep(t *testing.T) {
	t.Parallel()

	site, s, h, _, setup := firstAppWith(t, func(s *Server) { s.SeenAgents = &agents.Book{Store: &agents.Memory{}} })
	h.installed.Store(true)
	browser, _ := signIn(t, site, "good")
	has(t, pageOK(t, browser, site.URL+"/r/acme/app/today"), `Get started, step 2 of 4: <a href="/start?repo=acme%2Fapp&amp;step=agent">First agent</a>`)
	// Agents has that step as its one button; Setup has the screen with its
	// button (TestFirstRunSetupShowsTheScreen).
	has(t, pageOK(t, browser, site.URL+"/r/acme/app/agents"), "No agent is connected")
	// Once an agent is here that button is gone, and Agents names the step left
	// as Today does.
	agentSeen(t, s, "octo/b1")
	for _, p := range []string{"/r/acme/app/today", "/r/acme/app/agents"} {
		has(t, pageOK(t, browser, site.URL+p), `Get started, step `)
	}
	lacks(t, pageOK(t, browser, site.URL+"/r/acme/app/agents"), "No agent is connected")
	setup.set(labelThereRow)
	s.Events.Add(events.Event{Repo: "acme/app", Kind: events.ClaimGranted, Agent: "octo/b1", Task: "#3"})
	for _, p := range []string{"/r/acme/app/today", "/r/acme/app/agents", "/r/acme/app/setup?open=setup"} {
		if body := pageOK(t, browser, site.URL+p); strings.Contains(body, "Get started, step") {
			t.Fatalf("%s once done\n%s", p, body)
		}
	}
}

// The waiting check refuses a wrong link, and with no repository at all it
// keeps waiting rather than failing.
func TestInstalledWaitingCheckLinks(t *testing.T) {
	t.Parallel()

	site, _, _, _, _ := firstApp(t)
	browser, _ := signIn(t, site, "good")
	for _, q := range []string{"have=-1", "had=zz", "had=0123456789", "", "have=x"} {
		if code, body := get(t, browser, site.URL+"/start/part?waiting=1&"+q); code != http.StatusBadRequest {
			t.Fatalf("%q: %d\n%s", q, code, body)
		}
	}
	for _, q := range []string{"have=0", "had=", "had=0badf00d"} {
		if body := pageOK(t, browser, site.URL+"/start/part?waiting=1&"+q); !strings.Contains(body, "Waiting for an organization") {
			t.Fatalf("%q\n%s", q, body)
		}
	}
}

// /installed names the repository just installed, not an older one whose
// first run isn't done; an installation that adds nothing the person can
// see goes home. The waiting check compares names, not counts.
func TestInstalledNamesTheNewRepository(t *testing.T) {
	t.Parallel()

	site, _, h, _, _ := firstApp(t)
	h.installed.Store(true)
	browser, _ := signIn(t, site, "good")
	pageOK(t, browser, site.URL+"/") // the person sees acme/app, its first run not done

	// Someone else's installation: nothing new.
	resp, err := browser.Get(site.URL + "/installed?setup_action=install&installation_id=99")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/" {
		t.Fatalf("an installation adding nothing: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}

	// Waiting with acme/app known: still waiting while nothing is new.
	had := "had=" + repoMark("acme/app")
	if body := pageOK(t, browser, site.URL+"/start/part?waiting=1&"+had); !strings.Contains(body, "Waiting for an organization") {
		t.Fatalf("nothing new yet\n%s", body)
	}

	h.second.Store(true)
	body := pageOK(t, browser, site.URL+"/installed?setup_action=install&installation_id=7")
	if !strings.Contains(body, "Mergepace is installed on acme/two.") || strings.Contains(body, "installed on acme/app") {
		t.Fatalf("the new repository should be named\n%s", body)
	}
	resp, err = browser.Get(site.URL + "/start/part?waiting=1&" + had)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if to := resp.Header.Get("HX-Redirect"); to != "/start?repo=acme%2Ftwo&step=agent&installed=1" {
		t.Fatalf("the waiting check should lead to the new repository: %d %q", resp.StatusCode, to)
	}
	if body := pageOK(t, browser, site.URL+"/start?repo=acme%2Ftwo&step=agent&installed=1"); !strings.Contains(body, "Mergepace is installed on acme/two.") {
		t.Fatalf("the lasting address should name the new repository\n%s", body)
	}
}

// #3639: a kept list (even with its refresh held) never hides the repository
// that was just installed: the install page reads the list as GitHub gives it.
func TestInstalledIgnoresKeptRepoList(t *testing.T) {
	t.Parallel()

	site, app, h, _, _ := firstApp(t)
	h.installed.Store(true)
	browser, _ := signIn(t, site, "good")
	pageOK(t, browser, site.URL+"/")
	app.frameAfterFn = firedAfter
	app.mu.Lock()
	for _, e := range app.repoLists {
		e.repos, e.at, e.reading = []string{"acme/app"}, app.Now(), make(chan struct{})
	}
	app.mu.Unlock()

	h.second.Store(true)
	body := pageOK(t, browser, site.URL+"/installed?setup_action=install&installation_id=7")
	if !strings.Contains(body, "Mergepace is installed on acme/two.") {
		t.Fatalf("the new repository should be named although a list was kept\n%s", body)
	}
}

// goesHome gets u and fails unless it redirects to the home page.
func goesHome(t *testing.T, c *http.Client, u string) {
	t.Helper()
	resp, err := c.Get(u)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/" {
		t.Fatalf("%s: %d %q, want a redirect home", u, resp.StatusCode, resp.Header.Get("Location"))
	}
}

// A session that never read the person's list (GitHub's Setup URL sends
// them through sign-in, so a fresh one) has nothing to compare with: the
// new repository comes from the installation's own list, read with the
// person's token, and an installation they can't open goes home.
func TestInstalledFreshSession(t *testing.T) {
	t.Parallel()

	site, _, h, _, _ := firstApp(t)
	h.installed.Store(true)
	browser, _ := signIn(t, site, "good") // straight to /installed, / never opened
	goesHome(t, browser, site.URL+"/installed?setup_action=install&installation_id=99")
	fresh, _ := signIn(t, site, "good")
	body := pageOK(t, fresh, site.URL+"/installed?setup_action=install&installation_id=7")
	if !strings.Contains(body, "Mergepace is installed on acme/app.") {
		t.Fatalf("the installation's repository should be named\n%s", body)
	}
}

// A list over the cap isn't kept, so it isn't compared with: someone
// else's installation still goes home, not "installed on" an old one.
func TestInstalledListOverTheCap(t *testing.T) {
	t.Parallel()

	site, _, h, _, _ := firstApp(t)
	h.installed.Store(true)
	h.many.Store(true)
	browser, _ := signIn(t, site, "good")
	pageOK(t, browser, site.URL+"/") // 251 repositories listed
	goesHome(t, browser, site.URL+"/installed?setup_action=install&installation_id=99")
	pageOK(t, browser, site.URL+"/")
	// Many new repositories: step 1 asks which one first, from the first ones.
	if body := pageOK(t, browser, site.URL+"/installed?setup_action=install&installation_id=7"); !strings.Contains(body, "Which one first?") || !strings.Contains(body, `value="acme/app"`) {
		t.Fatalf("installation 7's first repository should be offered\n%s", body)
	}
}

// Without the GitHub App (a token instead) there is nothing to install:
// no first run anywhere, and its pages go home.
func TestFirstRunOffWithoutTheApp(t *testing.T) {
	t.Parallel()

	site, s, h, _, _ := firstApp(t)
	h.installed.Store(true)
	browser, _ := signIn(t, site, "good")
	s.App = nil
	for _, p := range []string{"/r/acme/app/today", "/r/acme/app/agents", "/r/acme/app/setup?open=setup", "/"} {
		if code, body := get(t, browser, site.URL+p); strings.Contains(body, "Get started") {
			t.Fatalf("%s (%d) shows the first run\n%s", p, code, body)
		}
	}
	goesHome(t, browser, site.URL+"/start?repo=acme/app")
	goesHome(t, browser, site.URL+"/installed?setup_action=install&installation_id=7")
}

// Step 2 is done once an agent took a task, however the work was found
// (another task source, or Setup's row not read).
func TestFirstRunWorkDoneOnceATaskWasTaken(t *testing.T) {
	t.Parallel()

	site, s, h, _, setup := firstApp(t)
	h.installed.Store(true)
	setup.set(setupcheck.Row{Key: setupcheck.KeyTaskLabel, State: setupcheck.Unknown})
	browser, _ := signIn(t, site, "good")
	s.Events.Add(events.Event{Repo: "acme/app", Kind: events.ClaimGranted, Agent: "octo/b1", Task: "#3"})
	for _, p := range []string{"/r/acme/app/today", "/r/acme/app/agents", "/r/acme/app/setup?open=setup"} {
		if body := pageOK(t, browser, site.URL+p); strings.Contains(body, "Get started, step") {
			t.Fatalf("%s: a task was taken, so the first run is done\n%s", p, body)
		}
	}
}

// While the first run shows, its step holds the page's one filled button
// and nothing is typed: the "Open a repository" field is hidden.
func TestFirstRunOneFilledButton(t *testing.T) {
	t.Parallel()

	site, _, h, _, _ := firstApp(t)
	browser, _ := signIn(t, site, "good")
	check := func(u string) {
		t.Helper()
		body := pageOK(t, browser, u)
		if !strings.Contains(body, `id="first-run"`) {
			t.Fatalf("%s: no first run\n%s", u, body)
		}
		if n := strings.Count(body, "button primary") + strings.Count(body, `class="primary"`); n != 1 || strings.Contains(body, `id="open-repo"`) {
			t.Fatalf("%s: %d filled buttons (want 1), or the typed field shows\n%s", u, n, body)
		}
	}
	check(site.URL + "/")
	h.installed.Store(true)
	check(site.URL + "/installed?setup_action=install&installation_id=7")
	check(site.URL + "/")
	check(site.URL + "/r/acme/app/setup?open=setup")
}

// Steps that were done stay done when the events behind them are gone (a
// restart): an access key that works still counts as an agent added, and
// a first run seen done stays done on this server copy.
func TestFirstRunStepsStayDone(t *testing.T) {
	t.Parallel()

	site, s, h, _, setup := firstApp(t)
	h.installed.Store(true)
	setup.set(labelThereRow)
	browser, _ := signIn(t, site, "good")
	s.Events.Add(events.Event{Repo: "acme/app", Kind: events.ClaimGranted, Agent: "octo/b1", Task: "#3"})
	if body := pageOK(t, browser, site.URL+"/r/acme/app/setup?open=setup"); firstRunOpen(body) {
		t.Fatalf("done\n%s", body)
	}
	s.Events = &events.Log{}
	setup.set(labelMissingRow)
	for _, p := range []string{"/r/acme/app/setup?open=setup", "/r/acme/app/today"} {
		body := pageOK(t, browser, site.URL+p)
		if strings.Contains(body, "Get started, step") || (p == "/r/acme/app/setup?open=setup" && firstRunOpen(body)) {
			t.Fatalf("%s: a first run seen done came back\n%s", p, body)
		}
	}
}

// After a restart the first claim may be gone from memory; the saved log
// (RepoClaimed) still counts it, and an error there counts as not known
// (the first run stays open).
func TestFirstRunTaskTakenFromTheSavedLog(t *testing.T) {
	t.Parallel()

	site, s, h, _, setup := firstApp(t)
	h.installed.Store(true)
	setup.set(labelThereRow)
	browser, _ := signIn(t, site, "good")
	s.Events.Add(events.Event{Repo: "acme/app", Kind: events.WorkerKeyMade, Agent: "octo", Detail: "builder"})
	s.RepoClaimed = func(context.Context, string) (bool, error) { return false, errors.New("database not available") }
	if body := pageOK(t, browser, site.URL+"/r/acme/app/setup?open=setup"); screenOf(body) != stepAgent {
		t.Fatalf("not known: the first run stays open\n%s", body)
	}
	var asked atomic.Value
	s.RepoClaimed = func(_ context.Context, repo string) (bool, error) { asked.Store(repo); return true, nil }
	body := pageOK(t, browser, site.URL+"/r/acme/app/setup?open=setup")
	if firstRunOpen(body) || asked.Load() != "acme/app" {
		t.Fatalf("a saved claim: asked %v\n%s", asked.Load(), body)
	}
}

// first_merge is recorded when an agent's pull request merges, once per
// repository, with the merge's time, even though the first run was done
// (a task taken) long before.
func TestFirstRunFirstMergeRecorded(t *testing.T) {
	t.Parallel()

	site, s, h, _, setup := firstApp(t)
	h.installed.Store(true)
	setup.set(labelThereRow)
	browser, _ := signIn(t, site, "good")
	s.Events.Add(events.Event{Repo: "acme/app", Kind: events.WorkerKeyMade, Agent: "octo", Detail: "builder"})
	s.Events.Add(events.Event{Repo: "acme/app", Kind: events.ClaimGranted, Agent: "octo/builder-1", Task: "#12"})
	if body := pageOK(t, browser, site.URL+"/r/acme/app/setup?open=setup"); firstRunOpen(body) {
		t.Fatalf("not done\n%s", body)
	}
	if onboarding(s)[events.OnboardingFirstMerge] {
		t.Fatal("first_merge before any merge")
	}
	merge := func(n int, by string) {
		pr := &webhookPR{Number: n, Merged: true}
		pr.User.Login = by
		pr.Head.Ref = "fix-" + strconv.Itoa(n)
		pr.Head.Repo, pr.Base.Repo = &github.Repo{FullName: "acme/app"}, &github.Repo{FullName: "acme/app"}
		s.recordEvents("pull_request", "closed", "acme/app", "main", pr, nil, nil)
	}
	merge(11, "octo") // a person's pull request: not an agent's first merge
	if onboarding(s)[events.OnboardingFirstMerge] {
		t.Fatal("first_merge for a person's pull request")
	}
	merge(13, "builder[bot]") // an agent's
	merge(14, "builder[bot]")
	pageOK(t, browser, site.URL+"/r/acme/app/setup?open=setup")
	list, _ := s.Events.Pending()
	var firsts []events.Event
	var mergedAt time.Time
	for _, e := range list {
		switch {
		case e.Kind == events.OnboardingStep && e.Detail == events.OnboardingFirstMerge:
			firsts = append(firsts, e)
		case e.Kind == events.PRMerged && e.PR == 13:
			mergedAt = e.At
		}
	}
	if len(firsts) != 1 || mergedAt.IsZero() || !firsts[0].At.Equal(mergedAt) {
		t.Fatalf("first_merge %v, want once at the merge's time %v", firsts, mergedAt)
	}
}

// A merge recorded while the repository's settings can't be read has no
// agent or person mark: it may be a person's, so it is no first merge.
func TestFirstRunFirstMergeNotWhileSettingsUnread(t *testing.T) {
	t.Parallel()

	app, h := idApp(t, func(st *settings.Settings) { st.AgentBranchPrefixes = []string{"bot/"} })
	merge := func(n int) {
		pr := &webhookPR{Number: n, Merged: true}
		pr.User.Login = "builder[bot]"
		pr.Head.Ref = "bot/x" + strconv.Itoa(n)
		pr.Head.Repo, pr.Base.Repo = &github.Repo{FullName: "acme/app"}, &github.Repo{FullName: "acme/app"}
		app.recordEvents("pull_request", "closed", "acme/app", "main", pr, nil, nil)
	}
	h.set("acme/app", "")
	merge(1)
	if onboarding(app)[events.OnboardingFirstMerge] {
		t.Fatal("first_merge for a merge recorded while the settings couldn't be read")
	}
	var f firstFacts
	f.readEvents(app.Events.Recent("acme/app", 20))
	if !f.merged.IsZero() {
		t.Fatal("an unmarked merge counted as the first merge")
	}
	h.set("acme/app", "42")
	merge(2)
	if !onboarding(app)[events.OnboardingFirstMerge] {
		t.Fatal("no first_merge for an agent's merge once the settings read")
	}
}

// A push that changes .mergepace.yml drops the head kept for the
// repository, so the label is made at once, not after firstRunHeadFresh,
// and the first run counts it as there before Setup's row catches up.
func TestFirstRunLabelAfterPushDropsTheKeptHead(t *testing.T) {
	_, s, h, files, _ := firstApp(t)
	h.installed.Store(true)
	files.changed = nil // the clock stands still: only the push drops the kept head
	ctx := context.Background()
	if f := s.firstRunFacts(ctx, "acme/app"); f.labelOK {
		t.Fatal("the label counts as there")
	}
	files.set(config.CreateLabelLines, true)
	s.labelAfterPush("acme/app", []webhookCommit{{Modified: []string{config.FileName}}})
	waitUntil(t, "the label after the push", func() bool { return h.labels.Load() != 0 })
	if h.labels.Load() != 1 {
		t.Fatalf("%d labels made after the push", h.labels.Load())
	}
	// The label's POST is counted before the server notes it as made, so
	// wait for the page's own state, not only the count.
	waitUntil(t, "step 2 to close after the push made the label", func() bool { return s.firstRunFacts(ctx, "acme/app").labelOK })
}

// firstNotes is firstSetup with notes kept by a Setup checker on a shared
// database (SetupNotes).
type firstNotes struct {
	*firstSetup
	r *setupcheck.Runner
}

func (f firstNotes) Note(ctx context.Context, repo string, n setupcheck.Noted) {
	f.r.Note(ctx, repo, n)
}
func (f firstNotes) Noted(repo string) setupcheck.Noted { return f.r.Noted(repo) }

// A first run seen done is noted where every server copy reads it
// (#1297), once, so it never shows again after a restart, once the events
// behind it are gone.
func TestFirstRunDoneKeptAfterRestart(t *testing.T) {
	t.Parallel()

	site, s, h, _, setup := firstApp(t)
	h.installed.Store(true)
	setup.set(labelThereRow)
	db := &notedSaved{}
	s.Setup = firstNotes{setup, &setupcheck.Runner{Saved: db}}
	browser, _ := signIn(t, site, "good")
	s.Events.Add(events.Event{Repo: "acme/app", Kind: events.WorkerKeyMade, Agent: "octo", Detail: "builder"})
	s.Events.Add(events.Event{Repo: "acme/app", Kind: events.ClaimGranted, Agent: "octo/b1", Task: "#3"})
	for range 2 {
		if body := pageOK(t, browser, site.URL+"/r/acme/app/setup?open=setup"); firstRunOpen(body) {
			t.Fatalf("done\n%s", body)
		}
	}
	if db.saves != 1 || db.noted("acme/app").FirstRunDone.IsZero() {
		t.Fatalf("first run done: %d saves, noted %+v", db.saves, db.noted("acme/app"))
	}
	// A restart: nothing in memory, no events, the label gone.
	s.firstLabels.mu.Lock()
	s.firstLabels.finished = nil
	s.firstLabels.mu.Unlock()
	s.Events = &events.Log{}
	setup.set(labelMissingRow)
	s.Setup = firstNotes{setup, &setupcheck.Runner{Saved: db}}
	for _, p := range []string{"/r/acme/app/setup?open=setup", "/r/acme/app/today"} {
		body := pageOK(t, browser, site.URL+p)
		if strings.Contains(body, "Get started, step") || (p == "/r/acme/app/setup?open=setup" && firstRunOpen(body)) {
			t.Fatalf("%s: a first run done came back after a restart\n%s", p, body)
		}
	}
}

// #2353: the new-file and new-issue links come from the code host's
// adapter, on the host's own address (an Enterprise server too).
func TestNewFileAndIssueLinksOnEnterprise(t *testing.T) {
	t.Parallel()

	web := "https://ghe.example.com"
	if got := newFileLink(web, "acme/app", "main", ".mergepace.yml", "a b"); got != web+"/acme/app/new/main?filename=.mergepace.yml&value=a+b" {
		t.Errorf("new file: %q", got)
	}
	if got := newIssueLink(web, "acme/app", "Paths: **", []string{"agent-ready"}); got != web+"/acme/app/issues/new?body=Paths%3A+%2A%2A&labels=agent-ready" {
		t.Errorf("new issue: %q", got)
	}
	// Nothing to link to without a branch: the repository's own page.
	if got := newFileLink(web, "acme/app", "", ".mergepace.yml", "a"); got != web+"/acme/app" {
		t.Errorf("no branch: %q", got)
	}
}

// #2367: the first run reads the task label row by its Problem name: a
// label there on no issue yet is there (the tour offers none to create),
// and one whose existence couldn't be read is not there, so
// the settings change creates it. Rows saved before the names are read as
// before.
func TestFirstRunTaskLabelByProblemName(t *testing.T) {
	t.Parallel()

	row := func(problem, label, detail string) setupcheck.Row {
		return setupcheck.Row{Key: setupcheck.KeyTaskLabel, State: setupcheck.Problem, Problem: problem, Label: label, Detail: detail}
	}
	for _, c := range []struct {
		name  string
		row   setupcheck.Row
		there bool
	}{
		{"there, no issues", row(setupcheck.ProblemNoLabelledIssues, "agent-ready", "Add it to the issues agents may work on."), true},
		{"missing", labelMissingRow, false},
		{"not known", row(setupcheck.ProblemTaskLabelNotKnown, "agent-ready", "Mergepace couldn't check whether the label exists."), false},
		{"unknown", setupcheck.Row{Key: setupcheck.KeyTaskLabel, State: setupcheck.Unknown, Label: "agent-ready"}, false},
		{"saved before: there, no issues", row(setupcheck.ProblemNoTaskLabel, "", "Add it to the issues agents may work on."), true},
		{"saved before: missing", row(setupcheck.ProblemNoTaskLabel, "", "Mergepace can create the label; then add it."), false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			_, s, h, files, setup := firstApp(t)
			h.installed.Store(true)
			setup.set(c.row)
			if got := s.firstRunFacts(context.Background(), "acme/app").labelOK; got != c.there {
				t.Fatalf("label there %v, want %v", got, c.there)
			}
			// The settings change lands: the label is created only when
			// it isn't known to be there.
			files.set(config.CreateLabelLines, true)
			s.labelFromFile(context.Background(), "acme/app")
			if made := h.labels.Load() == 1; made == c.there {
				t.Fatalf("label made %d times; there %v", h.labels.Load(), c.there)
			}
		})
	}
}

// firstRunOpen says a page shows a step of the first run still to do; once it
// is done, Setup shows it folded, or not at all while a Setup step is left.
func firstRunOpen(body string) bool { return firstOpenStep.MatchString(body) }

var firstOpenStep = regexp.MustCompile(`data-step="[a-z]`)

// #3536: the Setup tab's "Get started: every step is done" fold shows only
// when no Setup step is left, the same count the headline and the other
// pages give: a first run seen done doesn't hide a step still to do.
func TestSetupDoneFoldFollowsStepsLeft(t *testing.T) {
	t.Parallel()

	tests := row(setupcheck.KeyTests, setupcheck.Problem, "Run your tests on pull requests")
	tests.Problem = "no_tests"
	for _, c := range []struct {
		name string
		rows []setupcheck.Row
		fold bool
	}{
		{"nothing left", []setupcheck.Row{row(setupcheck.KeyInstalled, setupcheck.Done, "Mergepace is installed")}, true},
		{"a step left", []setupcheck.Row{row(setupcheck.KeyInstalled, setupcheck.Done, "Mergepace is installed"), tests}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			site, app := connectorApp(t, "admin")
			app.Setup = &fakeSetup{ok: true, checked: setupChecked, rows: c.rows}
			app.firstLabels.noteDone("acme/app")
			browser, _ := signIn(t, site, "good")
			code, body := get(t, browser, site.URL+"/r/acme/app/setup?open=setup")
			if code != http.StatusOK {
				t.Fatalf("got %d\n%s", code, body)
			}
			if got := strings.Contains(body, "Get started: every step is done"); got != c.fold {
				t.Fatalf("fold shown %v, want %v\n%s", got, c.fold, body)
			}
			if !c.fold && strings.Contains(body, "Every step is done") {
				t.Fatalf("says every step is done with one left:\n%s", body)
			}
		})
	}
}

// /start with no ?repo= opens the repository's Setup only when the person
// has exactly one; none or two or more (names that differ only in letter
// case count as two) open home; ?repo= opens the one it names.
func TestStartPicksByHowManyRepositories(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		repos []string
		path  string
		to    string
	}{
		{"none", nil, "/start", "/"},
		{"one", []string{"acme/app"}, "/start", "/r/acme/app/setup?open=setup"},
		{"two", []string{"acme/app", "acme/two"}, "/start", "/"},
		{"two differing only in case", []string{"Northwind/northwind", "northwind/northwind"}, "/start", "/"},
		{"repo names one", []string{"acme/app", "acme/two"}, "/start?repo=acme/two", "/r/acme/two/setup?open=setup"},
		{"repo names one of two in other case", []string{"Northwind/northwind", "northwind/northwind"}, "/start?repo=northwind/northwind", "/r/northwind/northwind/setup?open=setup"},
		{"repo names the other of two in other case", []string{"Northwind/northwind", "northwind/northwind"}, "/start?repo=Northwind/northwind", "/r/Northwind/northwind/setup?open=setup"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			site, s, h, _, _ := firstApp(t)
			h.installed.Store(true)
			c, _ := signIn(t, site, "good")
			s.mu.Lock()
			s.listReposFn = func(context.Context, *http.Request) ([]string, error) { return tc.repos, nil }
			s.mu.Unlock()
			resp, err := c.Get(site.URL + tc.path)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != tc.to {
				t.Fatalf("%s: %d to %q, want 303 to %q", tc.path, resp.StatusCode, resp.Header.Get("Location"), tc.to)
			}
		})
	}
}

// Words the first run's screens show, for the tests.
const (
	firstPickTitle = "Pick the repository your agents work in"
)

// screenOf is the first run's screen a page shows (its data-step), "" for
// none.
func screenOf(body string) string {
	m := regexp.MustCompile(`id="first-run" class="first-run" aria-labelledby="first-run-title" data-step="([a-z]*)"`).FindStringSubmatch(body)
	if m == nil {
		return "none"
	}
	return m[1]
}

// keepJar is a client with c's sign-in that doesn't follow redirects.
func keepJar(c *http.Client) *http.Client {
	return &http.Client{Jar: c.Jar, Transport: c.Transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// carefulVersion is the rules' version the "How careful" screen sends.
func carefulVersion(t *testing.T, body string) string {
	t.Helper()
	m := regexp.MustCompile(`name="v" value="([0-9a-f]*)"`).FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("no version on the screen\n%s", body)
	}
	return m[1]
}

// A fresh account goes through the four screens, the page following the
// facts, and reaches Today.
func TestFirstRunWalksAllFourScreens(t *testing.T) {
	t.Parallel()

	site, s, h, _, _ := firstApp(t)
	browser, _ := signIn(t, site, "good")

	// 1: nothing installed yet: install, beside the flow picture.
	body := pageOK(t, browser, site.URL+"/")
	if screenOf(body) != stepRepo || !strings.Contains(body, "<h1 id=\"first-run-title\">"+firstPickTitle+"</h1>") || !strings.Contains(body, "Step 1 of 4") ||
		!strings.Contains(body, `href="https://github.com/apps/mergepace/installations/new"`) || !strings.Contains(body, `class="mp-junction"`) ||
		!strings.Contains(body, `<li class="mp-step now">`) {
		t.Fatalf("screen 1\n%s", body)
	}

	// Installed: GitHub comes back to /installed; the second screen
	// shows the one line, and checks again by itself.
	h.installed.Store(true)
	body = pageOK(t, browser, site.URL+"/installed?setup_action=install&installation_id=7")
	if screenOf(body) != stepAgent || !strings.Contains(body, "Mergepace is installed on acme/app.") || !strings.Contains(body, "Step 2 of 4") ||
		!strings.Contains(body, "How do your agents work today?") {
		t.Fatalf("screen 2 asks first\n%s", body)
	}
	body = pageOK(t, browser, site.URL+"/start?repo=acme%2Fapp&step=agent&way=tasks")
	if screenOf(body) != stepAgent || !strings.Contains(body, "Step 2 of 4") ||
		!strings.Contains(body, `value="mergepace next --repo acme/app --agent builder-1"`) || !strings.Contains(body, "Waiting for your agent to connect…") ||
		!strings.Contains(body, `hx-get="/start/part?repo=acme%2Fapp&amp;open=agent&amp;way=tasks"`) || !strings.Contains(body, `hx-trigger="every 5s"`) {
		t.Fatalf("screen 2\n%s", body)
	}

	// The agent connects (it asks for work and gets none: no task yet).
	// The screen's own check sees it and goes on, without a reload.
	tok, _, _ := listed(t, s)(s.Tokens.Make("acme/app", "octo", time.Now()))
	if code, out := call(t, "POST", site.URL+"/api/v1/next", tok, `{"repo":"acme/app","agent":"octo/builder-1"}`); code != http.StatusOK ||
		!strings.Contains(out, "no_free_task") {
		t.Fatalf("next_task: %d %s", code, out)
	}
	part := pageOK(t, browser, site.URL+"/start/part?repo=acme%2Fapp&open=agent")
	if screenOf(part) != stepCareful || !strings.Contains(part, "octo/builder-1 is connected.") || strings.Contains(part, "hx-trigger") ||
		!strings.Contains(part, `value="answer:only_docs" checked`) || !strings.Contains(part, `<input type="hidden" name="page" value="first">`) {
		t.Fatalf("screen 3 after the check\n%s", part)
	}

	// Careful is already in force: picking it saves nothing and opens
	// the tour.
	resp, _ := sendMerge(t, keepJar(browser), site.URL, url.Values{"action": {"answer:only_docs"}, "v": {carefulVersion(t, part)}, "page": {firstRunPage}})
	loc := resp.Header.Get("Location")
	if resp.StatusCode != http.StatusSeeOther || !strings.HasPrefix(loc, "/start?repo=acme%2Fapp&step=tour") {
		t.Fatalf("pick: %d to %q", resp.StatusCode, loc)
	}
	if st, _ := s.Settings.Get("acme/app"); st.Merge != nil {
		t.Fatal("picking the rules in force saved rules")
	}
	body = pageOK(t, browser, site.URL+loc)
	if screenOf(body) != stepTour || !strings.Contains(body, "Step 4 of 4") || strings.Contains(body, `class="mp-card `) ||
		strings.Contains(body, `id="first-on"`) || !strings.Contains(body, "It&#39;s on") || !strings.Contains(body, ">Go to Today</a>") ||
		!strings.Contains(body, "Create the label") || !strings.Contains(body, "Write a first task") {
		t.Fatalf("screen 4\n%s", body)
	}

	// A first task taken: done, so the home page no longer shows it.
	s.Events.Add(events.Event{Repo: "acme/app", Kind: events.ClaimGranted, Agent: "octo/builder-1", Task: "#12"})
	if code, hb := get(t, keepJar(browser), site.URL+"/"); code == http.StatusOK && strings.Contains(hb, `id="first-run"`) {
		t.Fatalf("the first run should hide once done: %d\n%s", code, hb)
	}
	got := onboarding(s)
	for _, step := range []string{events.OnboardingCode, events.OnboardingConnected, events.OnboardingTaskTaken} {
		if !got[step] {
			t.Errorf("no onboarding_step %q recorded: %v", step, got)
		}
	}
}

// Where Mergepace only watches, the last screen says that agents get no task
// yet and where to turn it on (#1646).
func TestFirstRunTourSaysItOnlyWatches(t *testing.T) {
	t.Parallel()
	site, app, h, _, setup := firstApp(t)
	h.installed.Store(true)
	setup.set(labelThereRow)
	setModeForTest(t, app, "acme/app", settings.ModeWatch)
	browser, _ := signIn(t, site, "good")
	body := pageOK(t, browser, site.URL+"/start?repo=acme/app&step=tour")
	if !strings.Contains(body, firstOnLine) || !strings.Contains(body, `id="first-on"`) || strings.Contains(body, "Open Today") {
		t.Fatalf("the last screen of a repository that is only watched\n%s", body)
	}
}

// Which screen opens, from the facts and the screen asked for; the
// progress bar marks the ones before it done.
func TestFirstRunScreens(t *testing.T) {
	t.Parallel()

	s := &Server{Log: slog.New(slog.DiscardHandler), Now: time.Now}
	repo := firstFacts{repo: "acme/app"}
	for _, c := range []struct {
		name  string
		f     firstFacts
		asked string
		open  string
		done  bool
		poll  bool
	}{
		{"nothing", firstFacts{}, "", stepRepo, false, false},
		{"nothing, asked for careful", firstFacts{}, stepCareful, stepRepo, false, false},
		{"installed", repo, "", stepAgent, false, true},
		{"installed, a key made but nothing asked", firstFacts{repo: "acme/app", added: true}, "", stepAgent, false, true},
		{"connected", firstFacts{repo: "acme/app", agent: "b1"}, "", stepCareful, false, false},
		{"asked for the tour", repo, stepTour, stepTour, false, false},
		{"asked for the repository", firstFacts{repo: "acme/app", agent: "b1"}, stepRepo, stepRepo, false, false},
		{"asked for pull requests that are there already", repo, stepLand, stepLand, false, false},
		{"landing by label is on", firstFacts{repo: "acme/app", land: "land"}, "", "", true, false},
		{"asked for something else", repo, "launch", stepAgent, false, true},
		{"task taken", firstFacts{repo: "acme/app", agent: "b1", took: "#3"}, "", "", true, false},
		{"task taken, asked for the tour", firstFacts{repo: "acme/app", took: "#3"}, stepTour, stepTour, true, false},
		{"watch only would have given", firstFacts{repo: "acme/app", gave: "given #3 to a builder"}, "", "", true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			fr := s.firstRunSteps(c.f, c.asked)
			if fr.Open != c.open || fr.Done != c.done || (fr.Poll > 0) != c.poll {
				t.Fatalf("open %q done %v poll %d, want %q %v %v", fr.Open, fr.Done, fr.Poll, c.open, c.done, c.poll)
			}
			now := 0
			for i, st := range fr.Track.Steps {
				want := ui.StateNext
				switch {
				case fr.Steps[i].Now:
					want = ui.StateNow
					now++
				case fr.Steps[i].Done:
					want = ui.StateDone
				}
				if st.State != want || st.Label != firstSteps[i].label {
					t.Errorf("step %d: %+v, want state %q", i+1, st, want)
				}
			}
			if now > 1 || (now == 0) != (c.open == "") {
				t.Fatalf("%d steps shown now", now)
			}
		})
	}
}

// "How careful" is the Rules page's one choice: the same three cards in the
// same words, each the same pick (the preset it names), the one in force
// picked. Someone who can't change the rules sees them and goes on.
func TestFirstRunCarefulIsTheRulesChoice(t *testing.T) {
	t.Parallel()

	site, _, h, _, _ := firstApp(t)
	h.installed.Store(true)
	browser, _ := signIn(t, site, "good")
	u := site.URL + "/start?repo=acme/app&step=careful"
	body := pageOK(t, browser, u)
	inOrder(t, body, "How careful should it be?", "You can change this any time in Merging.",
		`value="answer:only_docs" checked`, "Careful", "A reviewer agent reads every change, except small document changes.",
		`value="answer:small_changes"`, "Balanced", "Small changes merge once tests pass. A reviewer agent reads bigger ones.",
		`value="answer:tests_pass"`, "Fast", "Changes merge once tests pass. Risky files need a person.",
		`<button type="submit" class="primary">Use this</button>`)
	if !strings.Contains(body, `action="/r/acme/app/settings/merge"`) || strings.Contains(body, " disabled") {
		t.Fatalf("an admin's screen\n%s", body)
	}

	site2, _, h2, _, _ := firstApp(t)
	h2.installed.Store(true)
	h2.perm.Store("write")
	b2, _ := signIn(t, site2, "good")
	body = pageOK(t, b2, site2.URL+"/start?repo=acme/app&step=careful")
	if strings.Count(body, " disabled>") != 3 || !strings.Contains(body, "Only the repository&#39;s admins can change this.") ||
		!strings.Contains(body, `<a class="button primary" href="/start?repo=acme%2Fapp&amp;step=tour">Next</a>`) || strings.Contains(body, ">Use this<") {
		t.Fatalf("without admin access\n%s", body)
	}
}

// A looser pick on the first run saves nothing until the yes button: the step
// itself asks, as Rules does, and the saved pick goes on to the tour.
func TestFirstRunCarefulLooserAsksFirst(t *testing.T) {
	t.Parallel()

	site, s, h, _, _ := firstApp(t)
	h.installed.Store(true)
	browser, _ := signIn(t, site, "good")
	c := keepJar(browser)
	v := carefulVersion(t, pageOK(t, browser, site.URL+"/start?repo=acme/app&step=careful"))
	resp, body := sendMerge(t, c, site.URL, url.Values{"action": {"answer:tests_pass"}, "v": {v}, "page": {firstRunPage}})
	if resp.StatusCode != http.StatusOK || screenOf(body) != stepCareful ||
		!strings.Contains(body, `<input type="hidden" name="page" value="first"><input type="hidden" name="v" value="`+v+`"><input type="hidden" name="confirm" value="1">`) {
		t.Fatalf("a looser pick: %d\n%s", resp.StatusCode, body)
	}
	inOrder(t, body, "Step 3 of 4", "How careful should it be?", `value="answer:tests_pass" checked>`, ">Use this</button>",
		"Fast instead of Careful?", "Nothing is saved yet.", "Most changes will merge with nobody reading them.", ">Let agents merge</button>", `href="/start?repo=acme%2Fapp&amp;step=tour">Keep Careful</a>`)
	if n := len(filledButton.FindAllString(body, -1)); n != 1 {
		t.Errorf("%d filled buttons, want 1", n)
	}
	if st, _ := s.Settings.Get("acme/app"); st.Merge != nil {
		t.Fatal("a looser pick saved before the yes button")
	}
	resp, _ = sendMerge(t, c, site.URL, url.Values{"action": {"answer:tests_pass"}, "v": {v}, "page": {firstRunPage}, "confirm": {"1"}})
	if loc := resp.Header.Get("Location"); resp.StatusCode != http.StatusSeeOther || !strings.HasPrefix(loc, "/start?repo=acme%2Fapp&step=tour&saved=answer") {
		t.Fatalf("the yes button: %d to %q", resp.StatusCode, loc)
	}
	if st, _ := s.Settings.Get("acme/app"); st.Merge == nil {
		t.Fatal("the yes button saved nothing")
	} else if on, _ := answerOf(*st.Merge); on != "tests_pass" {
		t.Fatalf("saved %q, want tests_pass", on)
	}
	// Change who may merge itself is unchanged: its picks stay there.
	if _, body := sendMerge(t, c, site.URL, url.Values{"action": {"answer:only_docs"}, "v": {"stale"}, "page": {changeMergePage}}); strings.Contains(body, `name="page" value="first"`) {
		t.Fatalf("a pick from Change who may merge kept to the first run\n%s", body)
	}
}

// #543: alone on a repository, "Use this" on the choice in force goes on to
// the tour and saves nothing. Another choice asks once: a reviewer agent
// reads risky files, as nobody else can approve, with a way on that keeps the
// choice in force. Change who may merge still warns on the choice in force.
func TestFirstRunCarefulAlone(t *testing.T) {
	t.Parallel()

	site, s, h, _, _ := firstApp(t)
	h.installed.Store(true)
	h.solo.Store(true)
	browser, _ := signIn(t, site, "good")
	c := keepJar(browser)
	body := pageOK(t, browser, site.URL+"/start?repo=acme/app&step=careful")
	v := carefulVersion(t, body)
	if !strings.Contains(body, `value="answer:only_docs" checked`) {
		t.Fatalf("Careful isn't the choice in force\n%s", body)
	}
	resp, body := sendMerge(t, c, site.URL, url.Values{"action": {"answer:only_docs"}, "v": {v}, "page": {firstRunPage}})
	if loc := resp.Header.Get("Location"); resp.StatusCode != http.StatusSeeOther || loc != "/start?repo=acme%2Fapp&step=tour&saved=answer&unchanged=1" {
		t.Fatalf("Use this on the choice in force: %d to %q\n%s", resp.StatusCode, loc, body)
	}
	if st, _ := s.Settings.Get("acme/app"); st.Merge != nil {
		t.Fatal("the choice in force saved something")
	}

	// Another choice gives risky files a reviewer agent, and says why.
	resp, body = sendMerge(t, c, site.URL, url.Values{"action": {"answer:small_changes"}, "v": {v}, "page": {firstRunPage}})
	if resp.StatusCode != http.StatusOK || screenOf(body) != stepCareful {
		t.Fatalf("another choice: %d\n%s", resp.StatusCode, body)
	}
	inOrder(t, body, "Balanced instead of Careful?", "Risky files get a reviewer agent.", ">Let agents merge</button>",
		`href="/start?repo=acme%2Fapp&amp;step=tour">Keep Careful</a>`, htmlText(noApproversSentence), `href="/r/acme/app/agents?open=addagent">Add a reviewer account</a>`)
	if st, _ := s.Settings.Get("acme/app"); st.Merge != nil {
		t.Fatal("the question saved something")
	}
	resp, _ = sendMerge(t, c, site.URL, url.Values{"action": {"answer:small_changes"}, "v": {v}, "page": {firstRunPage}, "risky": {"reviewer"}, "confirm": {"1"}})
	if loc := resp.Header.Get("Location"); resp.StatusCode != http.StatusSeeOther || !strings.HasPrefix(loc, "/start?repo=acme%2Fapp&step=tour&saved=answer") {
		t.Fatalf("the yes button: %d to %q", resp.StatusCode, loc)
	}
	// A pick from a step that is out of date saves nothing and says so there.
	resp, body = sendMerge(t, c, site.URL, url.Values{"action": {"answer:only_docs"}, "v": {v}, "page": {firstRunPage}})
	if resp.StatusCode != http.StatusConflict || screenOf(body) != stepCareful || !strings.Contains(body, "Nothing was saved: these rules changed") {
		t.Fatalf("out of date: %d\n%s", resp.StatusCode, body)
	}
	if st, _ := s.Settings.Get("acme/app"); answerNameOf(*st.Merge) != "small_changes" {
		t.Fatalf("saved %q", answerNameOf(*st.Merge))
	}
}

// The screen's check opens the tour when a first task was taken while it
// waited.
func TestFirstRunWaitingCheckOpensTheTourWhenDone(t *testing.T) {
	t.Parallel()

	site, s, h, _, _ := firstApp(t)
	h.installed.Store(true)
	browser, _ := signIn(t, site, "good")
	s.Events.Add(events.Event{Repo: "acme/app", Kind: events.ClaimGranted, Agent: "octo/b1", Task: "#3"})
	req, _ := http.NewRequest(http.MethodGet, site.URL+"/start/part?repo=acme%2Fapp&open=agent", nil)
	req.Header.Set("HX-Request", "true")
	resp, err := browser.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if got := resp.Header.Get("HX-Redirect"); got != "/start?repo=acme%2Fapp&step=tour" {
		t.Fatalf("HX-Redirect %q", got)
	}
}

// Each screen as a page: one h1, at most one filled button, plain words
// (docs/design/app, "Keeping later work on this design", item 3).
func TestFirstRunScreensFollowTheDesign(t *testing.T) {
	t.Parallel()

	site, s, h, _, _ := firstApp(t)
	h.installed.Store(true)
	h.second.Store(true)
	browser, _ := signIn(t, site, "good")
	s.mu.Lock()
	s.listReposFn = func(context.Context, *http.Request) ([]string, error) { return []string{"acme/app", "acme/two"}, nil }
	s.mu.Unlock()
	for _, step := range []string{stepRepo, stepAgent, stepLand, stepCareful, stepTour} {
		u := site.URL + "/start?repo=acme/app&step=" + step
		body := pageOK(t, browser, u)
		if screenOf(body) != step {
			t.Fatalf("%s shows %q", u, screenOf(body))
		}
		if n := strings.Count(body, "<h1"); n != 1 {
			t.Errorf("%s has %d h1, want 1", u, n)
		}
		if n := len(filledButton.FindAllString(body, -1)); n != 1 {
			t.Errorf("%s has %d filled buttons, want 1", u, n)
		}
		if w := shownWords(body); len(w) > 0 {
			t.Errorf("%s shows %v, words the design keeps off screen", u, w)
		}
	}
	// With two repositories and none named, step 1 offers both.
	body := pageOK(t, browser, site.URL+"/start?step=repo")
	inOrder(t, body, `<form method="get" action="/start">`, `<input type="hidden" name="step" value="agent">`,
		`name="repo" value="acme/app" checked`, `name="repo" value="acme/two"`, `<button type="submit" class="primary">Use this repository</button>`)
}

// Setup shows the first run's screen under its own title, its buttons
// outlined (Setup's own next step holds the page's one filled button); its
// check keeps that title size and look.
func TestFirstRunSetupShowsTheScreen(t *testing.T) {
	t.Parallel()

	site, _, h, _, _ := firstApp(t)
	h.installed.Store(true)
	browser, _ := signIn(t, site, "good")
	body := pageOK(t, browser, site.URL+"/r/acme/app/setup?open=setup")
	if screenOf(body) != stepAgent || !strings.Contains(body, `<h2 id="first-run-title">How do your agents work today?</h2>`) {
		t.Fatalf("setup\n%s", body)
	}
	if n := len(filledButton.FindAllString(body, -1)); n > 1 || !strings.Contains(body, `<button type="submit">Continue</button>`) {
		t.Fatalf("%d filled buttons\n%s", n, body)
	}
	part := pageOK(t, browser, site.URL+"/start/part?repo=acme%2Fapp&open=agent&way=tasks&inpage=1&quiet=1")
	if strings.Contains(part, "<h1") || !strings.Contains(part, `<h2 id="first-run-title">`) || filledButton.MatchString(part) {
		t.Fatalf("the check's answer on Setup\n%s", part)
	}
}

// The connected agent shows by its plain name (the start ID dropped).
func TestFirstRunShowsPlainAgentNames(t *testing.T) {
	t.Parallel()

	s := &Server{Log: slog.New(slog.DiscardHandler), Now: time.Now}
	f := firstFacts{repo: "acme/app", agent: "octo-owner/reviewer-a-s-c5c0a44389"}
	fr := s.firstRunSteps(f, stepAgent)
	s.firstScreen(context.Background(), httptest.NewRequest(http.MethodGet, "/", nil), fr, f)
	if fr.Agent != "octo-owner/reviewer-a" {
		t.Errorf("agent = %q", fr.Agent)
	}
}

// The second screen's guide link is a part of the guide that exists.
func TestFirstRunGuideLinkExists(t *testing.T) {
	t.Parallel()

	guide, err := os.ReadFile("../../docs/guide/getting-started.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(guide), "\n## 2. Connect your first agent\n") {
		t.Fatal("the guide has no part 2, Connect your first agent")
	}
}

// #1319: the Careful step says in one line that an approval counts after
// main is merged in, and where to turn it off, only while it does.
func TestFirstRunCarefulSaysCarryOver(t *testing.T) {
	t.Parallel()

	site, s, h, _, _ := firstApp(t)
	h.installed.Store(true)
	browser, _ := signIn(t, site, "good")
	u := site.URL + "/start?repo=acme/app&step=careful"
	if body := pageOK(t, browser, u); strings.Contains(body, firstCarryLine) {
		t.Fatalf("said it while it is off\n%s", body)
	}
	if _, _, err := s.Settings.Update("acme/app", func(st *settings.Settings) {
		m := s.Settings.Base.Merge
		on := true
		m.ApprovalCarriesOver = &on
		st.Merge = &m
	}); err != nil {
		t.Fatal(err)
	}
	if body := pageOK(t, browser, u); !strings.Contains(body, htmlText(firstCarryLine)) {
		t.Fatalf("didn't say it while it is on\n%s", body)
	}
}
