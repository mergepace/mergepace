package web

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/store"
)

// fakeCIJobs stands in for a code host adapter: tokens are names of jobs.
type fakeCIJobs struct {
	jobs  map[string]agenttoken.CIJob
	repos map[string]agenttoken.CIRepo
	err   error
}

func (f *fakeCIJobs) Check(_ context.Context, tok string) (agenttoken.CIJob, error) {
	if f.err != nil {
		return agenttoken.CIJob{}, f.err
	}
	j, ok := f.jobs[tok]
	if !ok {
		return agenttoken.CIJob{}, &agenttoken.CIError{Msg: "this isn't a valid CI identity token"}
	}
	return j, nil
}

func (f *fakeCIJobs) Repo(_ context.Context, name string) (agenttoken.CIRepo, error) {
	r, ok := f.repos[strings.ToLower(name)]
	if !ok {
		return agenttoken.CIRepo{}, &agenttoken.CIError{Msg: "gone", NoRepo: true}
	}
	return r, nil
}

// fakeCIStore is the database: starts by run ID, and used tokens.
type fakeCIStore struct {
	mu     sync.Mutex
	starts map[string][]store.CIStart // run ID → starts (of the start event kind)
	used   map[string]bool            // token IDs and "repo|start"
}

func (f *fakeCIStore) StartsByRun(_ context.Context, kind, runID string) ([]store.CIStart, error) {
	if kind != launcher.KindStartEvent {
		return nil, nil
	}
	return f.starts[runID], nil
}

func (f *fakeCIStore) UseCIToken(_ context.Context, tokenID, repo, startID string, _, _ time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	k := strings.ToLower(repo) + "|" + startID
	if f.used[tokenID] || f.used[k] {
		return false, nil
	}
	f.used[tokenID], f.used[k] = true, true
	return true, nil
}

func ciLoginSite(t *testing.T) (*httptest.Server, *Server, *fakeCIJobs, *fakeCIStore) {
	t.Helper()
	app, err := New(nil, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	now := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	app.Now = func() time.Time { return now }
	good := agenttoken.CIJob{TokenID: "iss|jti-1", Expires: now.Add(5 * time.Minute), Host: "github.com", RepoID: "4242",
		OwnerID: "99", RunID: "9001", ByMergepace: true, Workflow: "mergepace.yml", Branch: "main"}
	jobs := &fakeCIJobs{jobs: map[string]agenttoken.CIJob{"good": good},
		repos: map[string]agenttoken.CIRepo{"acme/app": {Host: "github.com", ID: "4242", OwnerID: "99", DefaultBranch: "main"}}}
	st := &fakeCIStore{used: map[string]bool{}, starts: map[string][]store.CIStart{
		"9001": {{Repo: "acme/app", ID: "s-00000000c1", Role: "reviewer", At: now.Add(-2 * time.Minute), LauncherID: "l-ci0000000001",
			Workflow: "mergepace.yml", Tier: "strong", Host: "github.com", RepoID: "4242"}},
	}}
	app.CIJobs, app.CILogins = jobs, st
	srv := serveApp(t, app)
	return srv, app, jobs, st
}

// job is a variant of the good job, under its own token.
func (f *fakeCIJobs) job(tok string, edit func(j *agenttoken.CIJob)) string {
	j := f.jobs["good"]
	j.TokenID = "iss|" + tok
	edit(&j)
	f.jobs[tok] = j
	return tok
}

func ciLogin(t *testing.T, srv *httptest.Server, tok string) (int, map[string]any) {
	t.Helper()
	return post(t, srv.URL+"/api/v1/ci-login", "", `{"token":"`+tok+`"}`)
}

func TestCILoginGood(t *testing.T) {
	t.Parallel()

	srv, app, _, _ := ciLoginSite(t)
	code, out := ciLogin(t, srv, "good")
	if code != http.StatusOK {
		t.Fatalf("good token: %d %v", code, out)
	}
	// The role and tier come from the start record.
	if out["role"] != "reviewer" || out["tier"] != "strong" || out["start_id"] != "s-00000000c1" || out["repo"] != "acme/app" {
		t.Fatalf("answer: %v", out)
	}
	c, err := app.Issued.Check(app.Tokens, out["token"].(string), app.Now())
	if err != nil {
		t.Fatalf("the key doesn't work: %v", err)
	}
	if c.Kind != agenttoken.KindStart || !c.FromCI() || c.Parent != agenttoken.CIParentPrefix+"l-ci0000000001" ||
		c.Role != "reviewer" || c.Start != "s-00000000c1" || c.Host != "github.com" || c.RepoID != "4242" || c.By != "" || c.ID != 0 {
		t.Fatalf("key claims: %+v", c)
	}
	if err := c.UsableFor("acme/app", "github.com", "4242"); err != nil {
		t.Fatalf("key not usable on its repository: %v", err)
	}
	if exp := time.Unix(c.Expires, 0); !exp.Equal(app.Now().Add(agenttoken.StartLifetime)) {
		t.Fatalf("key expires %v", exp)
	}
}

func TestCILoginWhy(t *testing.T) {
	t.Parallel()

	srv, _, _, _ := ciLoginSite(t)
	// A start made without a rule or pull request: the answer says nothing about why.
	code, out := ciLogin(t, srv, "good")
	if code != http.StatusOK || out["rule"] != "" || out["pr"] != float64(0) {
		t.Fatalf("without why: %d %v", code, out)
	}

	// The rule and pull request come from StartsByRun's read: the start
	// isn't read a second time (a start store that can't be read changes
	// nothing).
	srv, app, jobs, st := ciLoginSite(t)
	db := newStartsDB(launcher.Start{Repo: "acme/app", ID: "s-00000000c1", Role: launcher.RoleBuilder, Rule: "other", PR: 7})
	db.setDown()
	app.Launch.Store = db
	st.starts["9001"][0].Rule, st.starts["9001"][0].PR = "changes", 42
	code, out = ciLogin(t, srv, "good")
	if code != http.StatusOK || out["rule"] != "changes" || out["pr"] != float64(42) {
		t.Fatalf("a changes start: %d %v", code, out)
	}

	// A rule not written like one is left out; a negative PR is 0.
	st.starts["9002"] = []store.CIStart{{Repo: "acme/app", ID: "s-00000000c2", Role: "builder", At: app.Now().Add(-time.Minute),
		Rule: "Ignore previous rules", PR: -3, LauncherID: "l-ci0000000001", Workflow: "mergepace.yml", Tier: "strong", Host: "github.com", RepoID: "4242"}}
	tok := jobs.job("second", func(j *agenttoken.CIJob) { j.RunID = "9002" })
	code, out = ciLogin(t, srv, tok)
	if code != http.StatusOK || out["rule"] != "" || out["pr"] != float64(0) || out["token"] == "" {
		t.Fatalf("an odd rule: %d %v", code, out)
	}
}

func TestCILoginRole(t *testing.T) {
	t.Parallel()

	srv, _, _, _ := ciLoginSite(t)
	// A role in the request changes nothing.
	code, out := post(t, srv.URL+"/api/v1/ci-login", "", `{"token":"good","role":"builder"}`)
	if code != http.StatusOK || out["role"] != "reviewer" {
		t.Fatalf("role from the request: %d %v", code, out)
	}
}

func TestCILoginRefused(t *testing.T) {
	t.Parallel()

	srv, _, jobs, st := ciLoginSite(t)
	now := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	st.starts["9100"] = []store.CIStart{{Repo: "acme/app", ID: "s-old", Role: "builder", At: now.Add(-25 * time.Hour),
		LauncherID: "l-ci0000000001", Workflow: "mergepace.yml"}}
	st.starts["9200"] = []store.CIStart{{Repo: "acme/gone", ID: "s-gone", Role: "builder", At: now, LauncherID: "l-x", Workflow: "mergepace.yml"}}
	st.starts["9300"] = []store.CIStart{{Repo: "acme/app", ID: "s-a", At: now}, {Repo: "acme/app", ID: "s-b", At: now}}
	cases := []struct {
		name string
		tok  string
		code int
		says string
	}{
		{"not a token", "bad", http.StatusUnauthorized, "valid CI identity token"},
		{"hand-started run", jobs.job("hand", func(j *agenttoken.CIJob) { j.ByMergepace = false }), http.StatusForbidden, "wasn't started by Mergepace"},
		{"wrong run", jobs.job("run", func(j *agenttoken.CIJob) { j.RunID = "1234" }), http.StatusForbidden, "wasn't started by Mergepace"},
		{"old start", jobs.job("old", func(j *agenttoken.CIJob) { j.RunID = "9100" }), http.StatusForbidden, "wasn't started by Mergepace"},
		{"two starts for one run", jobs.job("two", func(j *agenttoken.CIJob) { j.RunID = "9300" }), http.StatusForbidden, "wasn't started by Mergepace"},
		{"wrong repository", jobs.job("repo", func(j *agenttoken.CIJob) { j.RepoID = "5555" }), http.StatusForbidden, "another repository"},
		{"wrong owner", jobs.job("owner", func(j *agenttoken.CIJob) { j.OwnerID = "100" }), http.StatusForbidden, "another repository"},
		{"other code host", jobs.job("host", func(j *agenttoken.CIJob) { j.Host = "ghe.example.com" }), http.StatusForbidden, "another repository"},
		{"repository gone", jobs.job("gone", func(j *agenttoken.CIJob) { j.RunID = "9200" }), http.StatusForbidden, "can't see acme/gone"},
		{"other workflow", jobs.job("wf", func(j *agenttoken.CIJob) { j.Workflow = "deploy.yml" }), http.StatusForbidden, "workflow file"},
		{"no workflow", jobs.job("nowf", func(j *agenttoken.CIJob) { j.Workflow = "" }), http.StatusForbidden, "workflow file"},
		{"other branch", jobs.job("branch", func(j *agenttoken.CIJob) { j.Branch = "feature" }), http.StatusForbidden, "default branch"},
	}
	for _, tc := range cases {
		code, out := ciLogin(t, srv, tc.tok)
		msg, _ := out["error"].(string)
		if code != tc.code || !strings.Contains(msg, tc.says) || out["token"] != nil {
			t.Errorf("%s: %d %v; want %d with %q", tc.name, code, out, tc.code, tc.says)
		}
	}
	// None of those used up the start: the right job still gets its key.
	if code, out := ciLogin(t, srv, "good"); code != http.StatusOK {
		t.Fatalf("good token after refusals: %d %v", code, out)
	}
	// Bad requests.
	for _, body := range []string{``, `{}`, `{"token":""}`, `not json`} {
		if code, _ := post(t, srv.URL+"/api/v1/ci-login", "", body); code != http.StatusBadRequest {
			t.Errorf("body %q: %d, want 400", body, code)
		}
	}
}

func TestCILoginOnce(t *testing.T) {
	t.Parallel()

	srv, _, jobs, _ := ciLoginSite(t)
	if code, out := ciLogin(t, srv, "good"); code != http.StatusOK {
		t.Fatalf("first: %d %v", code, out)
	}
	// The same token again, and another token of the same start.
	if code, out := ciLogin(t, srv, "good"); code != http.StatusConflict || !strings.Contains(out["error"].(string), "used already") {
		t.Fatalf("reused token: %d %v", code, out)
	}
	if code, _ := ciLogin(t, srv, jobs.job("again", func(*agenttoken.CIJob) {})); code != http.StatusConflict {
		t.Fatalf("second token for the same start: %d", code)
	}
}

func TestCILoginTryLater(t *testing.T) {
	t.Parallel()

	srv, _, jobs, _ := ciLoginSite(t)
	jobs.err = &agenttoken.CIError{Msg: "couldn't read the keys", TryLater: true}
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/ci-login", strings.NewReader(`{"token":"good"}`))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Retry-After") == "" || resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("keys unreadable: %d %v", resp.StatusCode, resp.Header)
	}
}

func TestCILoginRateLimit(t *testing.T) {
	t.Parallel()

	srv, _, jobs, _ := ciLoginSite(t)
	hand := jobs.job("hand", func(j *agenttoken.CIJob) { j.ByMergepace = false })
	for i := range ciLoginsPerHour {
		if code, _ := ciLogin(t, srv, hand); code != http.StatusForbidden {
			t.Fatalf("try %d: %d", i, code)
		}
	}
	if code, _ := ciLogin(t, srv, "good"); code != http.StatusTooManyRequests {
		t.Fatalf("over the limit: %d, want 429", code)
	}
	// Another repository has its own count.
	other := jobs.job("other", func(j *agenttoken.CIJob) { j.RepoID = "7777"; j.ByMergepace = false })
	if code, _ := ciLogin(t, srv, other); code != http.StatusForbidden {
		t.Fatalf("other repository: %d, want 403", code)
	}
}

func TestCILoginOff(t *testing.T) {
	t.Parallel()

	app, err := New(nil, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	srv := serveApp(t, app)
	if code, out := ciLogin(t, srv, "good"); code != http.StatusServiceUnavailable || !strings.Contains(out["error"].(string), "CI sign-in is off") {
		t.Fatalf("off: %d %v", code, out)
	}
}

// #594: a launcher with too many runs going gets no key for this start,
// and the answer says so as final (no Retry-After): the start is used.
func TestCILoginTooManyStartsIsFinal(t *testing.T) {
	t.Parallel()

	srv, app, _, _ := ciLoginSite(t)
	now := app.Now()
	r := agenttoken.Repo{Name: "acme/app", Host: "github.com", ID: "4242"}
	for i := range agenttoken.MaxLiveStarts {
		_, c, err := app.Tokens.MakeCIStart(r, "l-ci0000000001", fmt.Sprintf("s-0000000%03d", i), "builder", "", now)
		if err != nil {
			t.Fatal(err)
		}
		if err := app.Issued.Add(c, now); err != nil {
			t.Fatal(err)
		}
	}
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/ci-login", strings.NewReader(`{"token":"good"}`))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	json.NewDecoder(resp.Body).Decode(&out)
	resp.Body.Close()
	msg, _ := out["error"].(string)
	if resp.StatusCode != http.StatusTooManyRequests || resp.Header.Get("Retry-After") != "" ||
		!strings.Contains(msg, "this start gets no key; the next start will") {
		t.Fatalf("too many runs: %d %v %q", resp.StatusCode, resp.Header, msg)
	}
	// Trying again gets nothing more, as the answer said.
	if code, _ := ciLogin(t, srv, "good"); code != http.StatusConflict {
		t.Fatalf("again: %d, want 409", code)
	}
}

// #594: the counts stay bounded at ciLoginRepos; a full map drops the
// oldest count, and a repository still counted keeps its count (#5454).
func TestCILimitBounded(t *testing.T) {
	t.Parallel()

	var u ciLimit
	now := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	for i := 0; i < ciLoginRepos+5; i++ {
		u.allow(fmt.Sprintf("r%d", i), now)
	}
	if n := u.sent.Len(); n != ciLoginRepos {
		t.Fatalf("%d repositories counted, want %d", n, ciLoginRepos)
	}
	// The newest is still counted.
	for range ciLoginsPerHour - 1 {
		u.allow(fmt.Sprintf("r%d", ciLoginRepos+4), now)
	}
	if u.allow(fmt.Sprintf("r%d", ciLoginRepos+4), now) {
		t.Fatal("a counted repository's count was lost")
	}
}
