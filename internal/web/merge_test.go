package web

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/mcp"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/oauth"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
	"html"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func mergeSite(t *testing.T) (*httptest.Server, *Server, *prHost) {
	t.Helper()
	h := &prHost{files: `[{"filename":"web/app.ts"}]`, lines: 40, ci: "success", reviews: `[]`, comments: `[]`, perm: "write",
		headBy: "octo", statuses: `{"state":"pending","total_count":0}`,
		headRepo: `{"full_name":"acme/app"}`, baseRepo: `{"full_name":"acme/app"}`}
	gh := httptest.NewTLSServer(http.HandlerFunc(h.serve))
	t.Cleanup(gh.Close)
	client := &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
	cfg := config.Default()
	app, err := New(client, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	store, _ := lease.Open("")
	app.Settings = &settings.Store{Base: cfg}
	app.Router = &route.Router{Src: client, Leases: store, Config: cfg, ConfigFor: byName(app.Settings), Now: time.Now}
	app.APIToken = "tok"
	// Rules builds aren't kept between loads here (#4200): the page tests
	// that count reads, or change what the page reads in the fakes without
	// an event, expect each load to read afresh. rulesSavedSite turns
	// keeping back on.
	app.rulesFlights.keep = -1
	// A first load of Rules waits for its whole build, not the page's
	// quick wait: on a busy CI runner the build can take longer, and the
	// page tests would then see "still reading" instead of the page.
	// Tests of that state set a short rulesWait themselves.
	app.rulesWait = time.Minute
	// The saved log of keys' claims, empty: a server with a database sets
	// it with AgentClaimed, and the server-wide access key's approvals read
	// it (#1633). Tests that need it missing set it to nil.
	app.KeyClaimed = func(context.Context, string, string) (bool, error) { return false, nil }
	// The saved claims by files (#1634), as a server with a database has
	// them: #42's author claimed its file, so its builder is known. Tests
	// that need them missing or other use their own.
	app.Events.UseClaims(savedClaims{list: []events.Event{{Repo: "acme/app", Kind: events.ClaimGranted, Agent: "builder", Task: "#1", Maker: "octo", Paths: "web/app.ts"}}})
	srv := serveApp(t, app)
	return srv, app, h
}

// savedClaims is a saved claim log (events.ClaimReader) for tests: list,
// read as the database reads it (events.ActiveClaims; a claim with no time
// was granted long ago), or err.
type savedClaims struct {
	list []events.Event
	err  error
}

func (c savedClaims) ClaimsActive(_ context.Context, repo string, from, to time.Time, keep func(events.Event) bool, limit, scan int) ([]events.Event, error) {
	if c.err != nil {
		return nil, c.err
	}
	var out []events.Event
	scanned := 0
	for _, e := range events.ActiveClaims(c.list, from, to) {
		if !strings.EqualFold(e.Repo, repo) {
			continue
		}
		if scanned++; scanned > scan {
			return nil, events.ErrTooManyClaims
		}
		e.Paths = events.ClaimPaths(e.Paths.List())
		if keep == nil || keep(e) {
			out = append(out, e)
		}
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

func canMerge(t *testing.T, srv string, pr int) (int, map[string]any) {
	t.Helper()
	return post(t, srv+"/api/v1/can-merge", "tok", `{"repo":"acme/app","pr":`+fmtInt(pr)+`}`)
}

func rulesForm(rules ...url.Values) url.Values {
	v := url.Values{"n": {fmtInt(len(rules))}, "default_then": {"people"}, "default_people": {"1"}}
	for i, r := range rules {
		for k, vals := range r {
			v["r"+fmtInt(i+1)+"_"+k] = vals
		}
	}
	return v
}

func sendMerge(t *testing.T, c *http.Client, site string, v url.Values) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, site+"/r/acme/app/settings/merge", strings.NewReader(v.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", site)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

// sendMergeConfirmed is sendMerge for a save of looser rules: when the page
// lists "Looser:" lines first (409, "Use it"), it presses "Use it" with
// those lines, as a person does.
func sendMergeConfirmed(t *testing.T, c *http.Client, site string, v url.Values) (*http.Response, string) {
	t.Helper()
	resp, b := sendMerge(t, c, site, v)
	m := regexp.MustCompile(`name="confirm" value="([^"]*)">\s*<input type="hidden" name="looser_action" value="([^"]*)">`).FindStringSubmatch(b)
	if resp.StatusCode != http.StatusConflict || m == nil {
		return resp, b
	}
	w := url.Values{}
	for k, vals := range v {
		w[k] = vals
	}
	w.Set("action", "confirm_looser")
	w.Set("looser_action", m[2])
	w.Set("confirm", html.UnescapeString(m[1]))
	return sendMerge(t, c, site, w)
}

// signedInMergeSite is mergeSite with GitHub sign-in and the GitHub App
// (id 99), and a browser signed in as octo.
func signedInMergeSite(t *testing.T) (*httptest.Server, *Server, *prHost, *http.Client) {
	t.Helper()
	srv, app, h := mergeSite(t)
	gh := app.GitHub.BaseURL
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	app.App = ghapp.New(99, key, gh)
	app.App.HTTP = app.GitHub.HTTP
	a, err := auth.New(auth.Config{ClientID: "cid", ClientSecret: "sec", PublicURL: srv.URL, GitHubURL: gh, APIURL: gh, HTTP: app.GitHub.HTTP})
	if err != nil {
		t.Fatal(err)
	}
	app.Auth = a
	// The handler was built before sign-in was set: serve a fresh one.
	mountApp(t, srv, app)
	browser, _ := signIn(t, srv, "good")
	return srv, app, h, browser
}

// tryBox returns the "Pull request #" input of the Try it form.
func tryBox(t *testing.T, body string) string {
	t.Helper()
	i := strings.Index(body, `<input id="try-pr"`)
	if i < 0 {
		t.Fatalf("no Try it box:\n%s", body)
	}
	j := strings.Index(body[i:], ">")
	return body[i : i+j+1]
}

func testCanMergeIgnoresChangesAsked(t *testing.T, trusted bool) {
	_, app, h := mergeSite(t)
	if trusted {
		cfg := app.Settings.Base
		cfg.Merge.Reviewers = []string{"coderabbitai[bot]"}
		app.Settings = &settings.Store{Base: cfg}
	}
	review := func(state, login string) string {
		return `{"state":"` + state + `","commit_id":"abc123","user":{"login":"` + login + `"},"submitted_at":"2026-11-01T10:00:00Z"}`
	}
	var capped []string
	for i := range maxReviewerChecks { // approvals from accounts without write access use up the cap
		capped = append(capped, review("APPROVED", "a"+itoa(i)))
	}
	asks := []string{review("CHANGES_REQUESTED", "lead"), review("CHANGES_REQUESTED", "coderabbitai[bot]")}
	const asksComment = `{"body":"Review on abc123: Request changes","user":{"login":"lead"},"created_at":"2026-11-01T11:00:00Z","updated_at":"2026-11-01T11:00:00Z"}`
	for _, c := range []struct {
		name    string
		reviews []string
		capped  bool
	}{
		{"approved", []string{review("APPROVED", "rev")}, false},
		{"not approved", nil, false},
		{"lookup cap reached", append(capped, review("APPROVED", "rev")), true},
	} {
		type result struct {
			approvals int
			reviewers []string
			err       error
			answer    string
		}
		run := func(reviews []string, comments string) (result, bool) {
			h.mu.Lock()
			h.reviews, h.comments = "["+strings.Join(reviews, ",")+"]", comments
			h.mu.Unlock()
			app.forgetMerge("acme/app")
			app.forgetPR("acme/app", 42)
			f, err := app.prFacts(context.Background(), "acme/app", 42)
			app.forgetMerge("acme/app")
			ans, derr := app.decideMerge(context.Background(), "acme/app", 42)
			if derr != nil {
				t.Fatal(derr)
			}
			b, _ := json.Marshal(struct {
				mergerule.Decision
				MergeWith  string
				WaitsForCI bool
			}{ans.Decision, ans.MergeWith, ans.WaitsForCI})
			return result{f.Approvals, f.Reviewers, err, string(b)}, f.ChangesAsked
		}
		without, asked := run(c.reviews, `[]`)
		if asked {
			t.Errorf("%s: ChangesAsked without any asking", c.name)
		}
		with, asked := run(append(append([]string{}, c.reviews...), asks...), "["+asksComment+"]")
		// Past the cap, lead (a person) can't be looked up: only the
		// trusted account, which needs no lookup, still asks.
		if want := trusted || !c.capped; asked != want {
			t.Errorf("%s: ChangesAsked = %v with reviews and a comment asking, want %v", c.name, asked, want)
		}
		if with.approvals != without.approvals || strings.Join(with.reviewers, ",") != strings.Join(without.reviewers, ",") ||
			fmt.Sprint(with.err) != fmt.Sprint(without.err) || with.answer != without.answer || len(without.answer) < 10 {
			t.Errorf("%s: changes asked changed the decision:\n without %+v\n with    %+v", c.name, without, with)
		}
	}
}

// phaseEvents lists the pr_phase details recorded for acme/app#42 (saved
// only, so read from the events waiting to be written).
func phaseEvents(app *Server) []string {
	pending, _ := app.Events.Pending()
	var out []string
	for _, e := range pending {
		if e.Kind == events.PRPhase && e.PR == 42 {
			out = append(out, e.Detail)
		}
	}
	return out
}

// canMergeEvents are the recorded can_merge events as "agent|detail".
func canMergeEvents(app *Server) []string {
	var out []string
	for _, e := range pendingOf(app) {
		if e.Kind == events.CanMerge {
			out = append(out, e.Agent+"|"+e.Detail)
		}
	}
	return out
}

// reviewerSite is mergeSite with a reviewer start (s-00000000a1) in
// acme/app and a GitHub that gives octo write access through the app's
// installation, as the connector's hand-out asks for afresh; the connector
// call runs as octo.
func reviewerSite(t *testing.T) (*httptest.Server, *Server, *prHost, func(agent string) map[string]any) {
	t.Helper()
	srv, app, h := mergeSite(t)
	app.AgentClaimed = func(context.Context, string, string) (bool, error) { return false, nil }
	app.Launch.Store = &fakeLaunchers{saved: map[string]launcher.Launcher{}, starts: []launcher.Start{
		{ID: "s-00000000a1", Repo: "acme/app", Role: launcher.RoleReviewer, Rule: "review", PR: 42, Head: "abc123", At: time.Now().Add(-10 * time.Minute)},
	}}
	app.perms = permsFrom(map[string]permEntry{permKey("octo", 1, "acme/app", false): {perm: "write", at: app.Now()}})
	base, _ := url.Parse(app.GitHub.BaseURL)
	proxy := httputil.NewSingleHostReverseProxy(base)
	proxy.Transport = app.GitHub.HTTP.Transport
	gh := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/acme/app/installation":
			io.WriteString(w, `{"id":7}`)
		case "/app/installations/7/access_tokens":
			io.WriteString(w, `{"token":"ghs_x","expires_at":"2099-01-01T00:00:00Z"}`)
		case "/repos/acme/app/collaborators/octo/permission":
			io.WriteString(w, `{"permission":"write","user":{"id":1}}`)
		default:
			proxy.ServeHTTP(w, r)
		}
	}))
	t.Cleanup(gh.Close)
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	app.App = ghapp.New(1, key, gh.URL)
	app.App.HTTP = githubtest.HTTP(gh)
	app.GitHub = &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
	octo := context.WithValue(context.Background(), mcpUserKey{}, &oauth.User{Login: "octo", ID: 1})
	var tool mcp.Tool
	for _, tl := range app.mcpTools(httptest.NewRequest(http.MethodPost, "/mcp", nil)) {
		if tl.Name == "can_merge" {
			tool = tl
		}
	}
	connector := func(agent string) map[string]any {
		t.Helper()
		res, err := tool.Call(octo, json.RawMessage(`{"repo":"acme/app","pr":42,"agent":`+strconv.Quote(agent)+`}`))
		if err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(res)
		var out map[string]any
		if err := json.Unmarshal(b, &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	return srv, app, h, connector
}

// reviewerKey is an access key for acme/app made by octo (account 1, write
// access in reviewerSite), with which a reviewer start may approve, so
// can_merge through the API may hand it a head. The server-wide key may
// not on an App server (tokenBinding), so it is handed none there.
func reviewerKey(t *testing.T, app *Server) string {
	t.Helper()
	if app.Tokens == nil {
		app.Tokens, _ = agenttoken.NewSigner(testKey)
	}
	if app.KeyClaimed == nil {
		app.KeyClaimed = func(context.Context, string, string) (bool, error) { return false, nil }
	}
	tok, _, err := listed(t, app)(app.Tokens.MakeBy("acme/app", "octo", 1, time.Now()))
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

// policyOf is the merge rules in force for repo (policyChecked); the test
// fails when they can't be read.
func policyOf(t *testing.T, s *Server, repo string) mergerule.Policy {
	t.Helper()
	p, err := s.policyChecked(context.Background(), repo)
	if settingsStop(err) {
		t.Fatalf("policyChecked(%s): %v", repo, err)
	}
	return p
}

// byName is the router's ConfigFor reading st's settings by name (no
// repository IDs).
func byName(st *settings.Store) func(string) (config.Config, error) {
	return func(repo string) (config.Config, error) { return st.Config(repo), nil }
}

// routerTTL is r.TTLFor(repo); the test fails when it can't be read.
func routerTTL(t *testing.T, r *route.Router, repo string) time.Duration {
	t.Helper()
	ttl, err := r.TTLFor(repo)
	if err != nil {
		t.Fatalf("TTLFor(%s): %v", repo, err)
	}
	return ttl
}

// routerCfg is r.ConfigOf(repo); the test fails when it can't be read.
func routerCfg(t *testing.T, r *route.Router, repo string) config.Config {
	t.Helper()
	c, err := r.ConfigOf(repo)
	if err != nil {
		t.Fatalf("ConfigOf(%s): %v", repo, err)
	}
	return c
}

// foundHost is a pickers fake that also reads CODEOWNERS, so the tree
// cache finds entries in the repository's own files.
type foundHost struct {
	*pickerFake
	codeowners string
}

func (f foundHost) ReadFile(_ context.Context, _, _, _, path string) ([]byte, bool, error) {
	if path == "CODEOWNERS" && f.codeowners != "" {
		return []byte(f.codeowners), true, nil
	}
	return nil, false, nil
}

// fullReviewPages is n full pages of 100 comment reviews on abc123 and an
// empty one after them: past 1,000 reviews at n = 10 (revPages).
func fullReviewPages(n int) []string {
	var out []string
	for p := range n {
		var page []string
		for i := range 100 {
			m := p*100 + i
			page = append(page, fmt.Sprintf(`{"state":"COMMENTED","commit_id":"abc123","user":{"login":"lead"},"submitted_at":"2026-11-01T%02d:%02d:00Z"}`, m/60, m%60))
		}
		out = append(out, "["+strings.Join(page, ",")+"]")
	}
	return append(out, "[]")
}

// The GitHub client must keep naming a head's author and committer to the
// dispatcher (#1841): a changed CommitPeople signature would otherwise
// turn that check off without a compile error (#2083).
var _ commitPeopleReader = (*github.Client)(nil)

// agentChecksMem is an AgentCheckStore in memory for tests: reports by
// repository, pull request and head, as the database keeps them (reports
// on other heads are kept, never read for this one), or err for every call.
type agentChecksMem struct {
	mu   sync.Mutex
	rows map[string][]store.AgentCheck // "repo#pr@head"
	err  error
}

func agentChecksKey(repo string, pr int, head string) string {
	return strings.ToLower(repo) + "#" + strconv.Itoa(pr) + "@" + strings.ToLower(head)
}

func (m *agentChecksMem) ReportAgentChecks(_ context.Context, repo string, pr int, head, agent string, checks []store.AgentCheck, at time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return m.err
	}
	if m.rows == nil {
		m.rows = map[string][]store.AgentCheck{}
	}
	// Other heads' reports are kept, as the database keeps them.
	k := agentChecksKey(repo, pr, head)
	for _, c := range checks {
		c.Agent, c.At = agent, at
		m.rows[k] = append(slices.DeleteFunc(m.rows[k], func(o store.AgentCheck) bool { return o.Name == c.Name }), c)
	}
	return nil
}

func (m *agentChecksMem) AgentChecks(_ context.Context, repo string, pr int, head string) ([]store.AgentCheck, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return nil, m.err
	}
	return slices.Clone(m.rows[agentChecksKey(repo, pr, head)]), nil
}

// reportChecksAPI sends a report of agent checks through the API.
func reportChecksAPI(t *testing.T, srv, head, checks string) (int, map[string]any) {
	t.Helper()
	return post(t, srv+"/api/v1/checks", "tok", `{"repo":"acme/app","agent":"builder-a","pr":42,"head":"`+head+`","checks":`+checks+`}`)
}

// useRules saves p as acme/app's merge rules.
func useRules(t *testing.T, app *Server, p mergerule.Policy) {
	t.Helper()
	st := settings.From("acme/app", app.Settings.Base)
	st.Merge, st.UpdatedAt = &p, time.Now()
	if err := app.Settings.Set(st); err != nil {
		t.Fatal(err)
	}
	app.forgetMerge("acme/app")
}
