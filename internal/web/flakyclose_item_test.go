package web

import (
	"context"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/route"
)

// QuietTests is flakyQuietReader on the in-memory quarantine store.
func (m *flakyQuietMem) QuietTests(context.Context, string) ([]route.FlakyQuiet, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []route.FlakyQuiet
	for _, q := range m.list {
		since := q.Added
		if m.red[q.Test].After(since) {
			since = m.red[q.Test]
		}
		out = append(out, route.FlakyQuiet{Test: q.Test, Job: q.Job, Issue: q.Issue, Since: since, Runs: m.runs[q.Test]})
	}
	return out, nil
}

var _ flakyQuietReader = (*flakyQuietMem)(nil)

// flakyCloseSite is a signed-in site (permission perm) where TestRace (issue
// 7) has been quiet for 30 days over 25 runs, and TestNew (issue 8) failed
// yesterday. The code host that takes the writes is host; while hang is
// true it never answers.
func flakyCloseSite(t *testing.T, perm string) (*httptest.Server, *Server, *http.Client, *flakyCloseHost, *flakyQuietMem, *atomic.Bool) {
	t.Helper()
	srv, app, c, _ := taskSite(t, perm, `[]`, "decide")
	host := &flakyCloseHost{state: map[int]string{7: "open", 8: "open"}}
	hang := &atomic.Bool{}
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })
	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hang.Load() {
			select {
			case <-done:
			case <-r.Context().Done():
			}
			return
		}
		host.serve(w, r)
	}))
	t.Cleanup(gh.Close)
	client := &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
	now := time.Now()
	mem := newFlakyQuietMem(
		route.QuarantinedTest{Repo: "acme/app", Test: "TestRace", Job: "test", Issue: 7, Added: now.Add(-30 * 24 * time.Hour)},
		route.QuarantinedTest{Repo: "acme/app", Test: "TestNew", Job: "test", Issue: 8, Added: now.Add(-24 * time.Hour)},
	)
	mem.runs["TestRace"], mem.runs["TestNew"] = 25, 25
	app.Router.Quarantine = mem
	app.StatusIssues = github.IssueWriter{C: client, Author: func(context.Context) string { return "mergepace[bot]" }}
	return srv, app, c, host, mem, hang
}

const flakyCloseForm = `action="/r/acme/app/flaky/close"`

func pressFlakyClose(t *testing.T, c *http.Client, site, bearer, test string) (int, string) {
	t.Helper()
	code, _, msg := postAgentsForm(t, c, site, "/r/acme/app/flaky/close", bearer, url.Values{"test": {test}})
	return code, msg
}

// #332: a test the decision calls fixed shows in Needs you as "Looks fixed:
// close?" with Close it, and a test that failed lately doesn't. The press
// writes the same comment as Mergepace's own close, closes the issue and
// takes the test off the list. The page reads saved facts only: the code
// host that takes the writes never answers while the page is drawn.
func TestFlakyCloseItemAndButton(t *testing.T) {
	t.Parallel()
	srv, _, c, host, mem, hang := flakyCloseSite(t, "write")
	hang.Store(true)
	_, body := get(t, c, srv.URL+"/r/acme/app/live")
	body = html.UnescapeString(body)
	for _, want := range []string{"Close a flaky test's issue: TestRace", "Looks fixed: close?", flakyCloseForm, `name="test" value="TestRace"`, ">Close it</button>", "passed 25 times"} {
		if !strings.Contains(body, want) {
			t.Fatalf("Needs you lacks %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "TestNew") || strings.Count(body, ">Close it</button>") != 1 {
		t.Fatalf("an item for a test that failed lately, or more than one button:\n%s", body)
	}
	hang.Store(false)
	if code, msg := pressFlakyClose(t, c, srv.URL, "", "TestNew"); code != http.StatusConflict || host.took() != "" {
		t.Fatalf("a test that failed lately: %d %q, wrote %q", code, msg, host.took())
	}
	if code, msg := pressFlakyClose(t, c, srv.URL, "", "TestRace"); code != http.StatusSeeOther {
		t.Fatalf("press: %d %q", code, msg)
	}
	if got := host.took(); got != "comment 7,closed 7" || len(host.bodies) != 1 || !strings.Contains(host.bodies[0], "passed 25 times on `main` with no failure") {
		t.Fatalf("wrote %q %q", got, host.bodies)
	}
	if g := mem.gone(); len(g) != 1 || g[0] != "TestRace" {
		t.Fatalf("took off %v", g)
	}
	// Pressed again from an old page: nothing more is written.
	if code, _ := pressFlakyClose(t, c, srv.URL, "", "TestRace"); code != http.StatusConflict || host.took() != "" {
		t.Fatalf("a second press: %d, wrote %q", code, host.took())
	}
	if _, body := get(t, c, srv.URL+"/r/acme/app/live"); strings.Contains(body, "Looks fixed") {
		t.Fatalf("the item stays after its issue closed:\n%s", body)
	}
}

// #332: without write access the item and its button aren't shown and a
// press is refused; an access key can't press it; a code host that refuses
// writes is told to the person; with flaky.issues on, Mergepace closes the
// issue itself, so there is no item. Nothing is written in any of them.
func TestFlakyCloseRefusals(t *testing.T) {
	t.Parallel()
	srv, _, c, host, mem, _ := flakyCloseSite(t, "read")
	_, body := get(t, c, srv.URL+"/r/acme/app/live")
	if strings.Contains(body, "Looks fixed") || strings.Contains(body, flakyCloseForm) {
		t.Fatalf("read access sees the item:\n%s", body)
	}
	if code, _ := pressFlakyClose(t, c, srv.URL, "", "TestRace"); code != http.StatusForbidden {
		t.Fatalf("read access pressed: %d", code)
	}
	if host.took() != "" || len(mem.gone()) != 0 {
		t.Fatalf("a refused press wrote %q, took off %v", host.took(), mem.gone())
	}

	srv, app, c, host, mem, _ := flakyCloseSite(t, "write")
	if code, _ := pressFlakyClose(t, c, srv.URL, "a-key", "TestRace"); code != http.StatusForbidden || host.took() != "" {
		t.Fatalf("an access key pressed: %d, wrote %q", code, host.took())
	}
	host.refuse = true
	if code, msg := pressFlakyClose(t, c, srv.URL, "", "TestRace"); code != http.StatusForbidden || !strings.Contains(msg, "Issues: write") || len(mem.gone()) != 0 {
		t.Fatalf("a refusing code host: %d %q, took off %v", code, msg, mem.gone())
	}
	host.refuse = false
	app.statusIssue.putAlerts("acme/app", repoAlerts{FlakyIssues: true, at: app.Now()})
	if _, body := get(t, c, srv.URL+"/r/acme/app/live"); strings.Contains(body, "Looks fixed") {
		t.Fatalf("flaky.issues is on and the item shows:\n%s", body)
	}
}
