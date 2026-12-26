package web

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/config"
)

// fakeGitHub serves a tiny repository: two pull requests on the same file and
// a red-then-green default branch.
func fakeGitHub(t *testing.T) *httptest.Server {
	now := time.Now().UTC()
	ts := func(h float64) string { return now.Add(time.Duration(h * float64(time.Hour))).Format(time.RFC3339) }
	return githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		switch {
		case p == "/repos/acme/app":
			io.WriteString(w, `{"id":1,"full_name":"acme/app","default_branch":"main"}`)
		case p == "/repos/acme/app/pulls":
			io.WriteString(w, `[
			 {"number":2,"created_at":"`+ts(-20)+`","updated_at":"`+ts(-1)+`","head":{"ref":"claude/b","repo":{"full_name":"acme/app"}},"base":{"repo":{"full_name":"acme/app"}},"user":{"login":"alex"}},
			 {"number":1,"created_at":"`+ts(-30)+`","updated_at":"`+ts(-10)+`","merged_at":"`+ts(-10)+`","closed_at":"`+ts(-10)+`","head":{"ref":"claude/a","repo":{"full_name":"acme/app"}},"base":{"repo":{"full_name":"acme/app"}},"user":{"login":"alex"}}]`)
		case strings.HasSuffix(p, "/files"):
			io.WriteString(w, `[{"filename":"api/openapi.yaml"}]`)
		case p == "/repos/acme/app/actions/runs":
			io.WriteString(w, `{"workflow_runs":[
			 {"id":1,"name":"ci","head_branch":"main","event":"push","conclusion":"failure","created_at":"`+ts(-9)+`","run_started_at":"`+ts(-9)+`","updated_at":"`+ts(-8.9)+`"},
			 {"id":2,"name":"ci","head_branch":"main","event":"push","conclusion":"success","created_at":"`+ts(-6)+`","run_started_at":"`+ts(-6)+`","updated_at":"`+ts(-5.9)+`"},
			 {"id":3,"name":"ci","head_branch":"claude/b","event":"pull_request","conclusion":"cancelled","created_at":"`+ts(-4)+`","run_started_at":"`+ts(-4)+`","updated_at":"`+ts(-3.9)+`"}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
}

func newTestServer(t *testing.T, gh *httptest.Server) *httptest.Server {
	t.Helper()
	return newWebTest(t, withGitHub(gh), withQuietReports(), withConfig(func(c *config.Config) {
		c.HotFiles = []string{"api/openapi.yaml"}
	})).Srv
}

func get(t *testing.T, c *http.Client, u string) (int, string) {
	t.Helper()
	// /live answers at once, with a loading row while the first read of the
	// cards runs (#4692). The server that serves u (serveApp keeps it) settles
	// its background work, so one more ask has the cards.
	if !strings.HasSuffix(u, "/live") {
		return getOnce(t, c, u)
	}
	code, body := getOnce(t, c, u)
	if !strings.Contains(body, liveLoadingMark) {
		return code, body
	}
	if pu, err := url.Parse(u); err == nil {
		if app, ok := servedApps.Load(pu.Host); ok {
			settleBackground(t, app.(*Server))
		}
	}
	return getOnce(t, c, u)
}

// oldRulesRe is the address of the old Rules page. A visit is led to Merging;
// only a page of it that is still open gets its body, with script. Its tests
// read it that way until it is deleted.
var oldRulesRe = regexp.MustCompile(`/r/[^/]+/[^/]+/rules(/merge)?(\?|$)`)

func getOnce(t *testing.T, c *http.Client, u string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, u, nil)
	if err != nil {
		t.Fatal(err)
	}
	if oldRulesRe.MatchString(u) {
		req.Header.Set("HX-Request", "true")
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return resp.StatusCode, string(b)
}

// liveLoadingMark is in /live's answer while there are no cards yet.
const liveLoadingMark = `hx-trigger="load delay:3s"`

func TestPagesRender(t *testing.T) {
	t.Parallel()

	gh := fakeGitHub(t)
	defer gh.Close()
	srv := newTestServer(t, gh)
	defer srv.Close()
	for path, want := range map[string]string{
		"/":           "All repositories",
		"/r/acme/app": "Task routing is off",
		"/connect":    "All repositories", // sends you to the home page
		"/healthz":    "ok unknown",
		"/health":     "ok unknown", // for Cloud Run, which keeps paths ending in "z"
	} {
		code, body := get(t, srv.Client(), srv.URL+path)
		if code != 200 || !strings.Contains(body, want) {
			t.Errorf("%s: got %d, missing %q", path, code, want)
		}
	}
}

func TestBadRepoNameShowsError(t *testing.T) {
	t.Parallel()

	gh := fakeGitHub(t)
	defer gh.Close()
	srv := newTestServer(t, gh)
	defer srv.Close()
	resp, err := srv.Client().PostForm(srv.URL+"/replay", url.Values{"repo": {"not a repo"}})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(string(b), "owner/name") {
		t.Fatalf("got %d: %s", resp.StatusCode, b)
	}
}

func TestJobLimits(t *testing.T) {
	t.Parallel()

	s := &Server{jobs: map[string]*job{}, MaxRunning: 1, MaxKept: 2}
	if !s.addJob(&job{ID: "a", Started: time.Unix(1, 0)}) {
		t.Fatal("first job refused")
	}
	if s.addJob(&job{ID: "b", Started: time.Unix(2, 0)}) {
		t.Fatal("second running job should be refused")
	}
	s.jobs["a"].Done = true
	s.addJob(&job{ID: "b", Started: time.Unix(2, 0), Done: true})
	s.jobs["b"].Done = true
	s.addJob(&job{ID: "c", Started: time.Unix(3, 0)})
	if len(s.jobs) != 2 || s.jobs["a"] != nil {
		t.Fatalf("oldest finished job should be dropped; have %d jobs", len(s.jobs))
	}
}
