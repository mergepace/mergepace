package web

import (
	"context"
	"html"
	"io"
	"regexp"
	"sync/atomic"

	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/mergepace/mergepace/internal/setupcheck"
)

// hostCalls records the requests that reach the git host fake, so a test
// can count what a press or a visit reads (#846). To count again by hand:
// run the test with -v and add t.Logf("%v", calls.take()) where a count is
// asserted.
type hostCalls struct {
	mu    sync.Mutex
	paths []string
	next  http.RoundTripper
}

func (c *hostCalls) RoundTrip(r *http.Request) (*http.Response, error) {
	c.mu.Lock()
	c.paths = append(c.paths, r.Method+" "+r.URL.Path)
	c.mu.Unlock()
	return c.next.RoundTrip(r)
}

// take is the requests since the last take.
func (c *hostCalls) take() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	p := c.paths
	c.paths = nil
	return p
}

// listReads is how many of calls read the open pull requests or their CI.
func listReads(calls []string) int {
	n := 0
	for _, c := range calls {
		if strings.Contains(c, "/pulls") || strings.Contains(c, "/actions/runs") || strings.Contains(c, "/check-runs") || strings.Contains(c, "/status") {
			n++
		}
	}
	return n
}

// A switch on Rules saves and answers from the list kept for the rules
// shown, with a git host that never lists the pull requests again. The
// fresh check of who may change it stays. The save itself starts a new read
// of the list behind the answer, which is the event's, not the answer's.
func TestRulesSwitchAnswersWithoutReadingThePullRequests(t *testing.T) {
	t.Parallel()
	srv, app, _, c := signedInMergeSite(t)
	app.KeepPageSnaps(&MemoryPageSnaps{})
	calls := &hostCalls{next: app.GitHub.HTTP.Transport}
	hold := make(chan struct{})
	t.Cleanup(func() { close(hold) })
	held := &holdListReads{next: calls, hold: hold}
	hc := *app.GitHub.HTTP
	hc.Transport = calls
	app.GitHub.HTTP = &hc
	app.App.HTTP = &hc

	// A visit builds the page and keeps its list.
	get(t, c, srv.URL+"/r/acme/app/rules")
	app.WaitRulesReads()
	if listReads(calls.take()) == 0 {
		t.Fatal("the visit read no pull requests: the test proves nothing")
	}

	hc.Transport = held
	app.GitHub.HTTP = &hc
	app.App.HTTP = &hc
	v := url.Values{"repo": {"acme/app"}, "action": {setBudget}, "daily_starts": {"12"}, "v": {setVersion(app.Settings.Config("acme/app"))}}
	code, _, body := postHX(t, c, srv.URL, "/r/acme/app/settings", v)
	if code != http.StatusOK || !strings.Contains(body, "12 agent starts a day") {
		t.Fatalf("the switch: %d\n%s", code, body)
	}
	if !strings.Contains(body, "What this means for your open pull requests") || strings.Contains(body, "Reading your open pull requests") {
		t.Errorf("the answer lost the kept list of pull requests:\n%s", body)
	}
	permission := false
	for _, g := range calls.take() {
		permission = permission || strings.Contains(g, "/permission")
	}
	if !permission {
		t.Error("the fresh check of who may change it was dropped")
	}
}

// With no list kept yet, a switch still answers at once: the list says it
// is being read and the page asks again by itself.
func TestRulesSwitchWithNothingKeptSaysItIsReading(t *testing.T) {
	t.Parallel()
	srv, app, _, c := signedInMergeSite(t)
	app.KeepPageSnaps(&MemoryPageSnaps{})
	hold := make(chan struct{})
	t.Cleanup(func() { close(hold) })
	calls := &holdListReads{next: app.GitHub.HTTP.Transport, hold: hold}
	hc := *app.GitHub.HTTP
	hc.Transport = calls
	app.GitHub.HTTP = &hc
	app.App.HTTP = &hc

	v := url.Values{"repo": {"acme/app"}, "action": {setBudget}, "daily_starts": {"12"}, "v": {setVersion(app.Settings.Config("acme/app"))}}
	code, _, body := postHX(t, c, srv.URL, "/r/acme/app/settings", v)
	if code != http.StatusOK || !strings.Contains(body, "Reading your open pull requests") {
		t.Fatalf("the switch with a git host that never lists pull requests: %d\n%s", code, body)
	}
}

// What a save says, with its Undo, stays when the page's own refresh lands
// (#1132): the refresh asks for the page that says it too.
func TestRulesSavedLineStaysAfterTheRefresh(t *testing.T) {
	t.Parallel()
	srv, app, _, c := signedInMergeSite(t)
	app.KeepPageSnaps(&MemoryPageSnaps{})
	ask := func(method, path string, v url.Values) string {
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(v.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", srv.URL)
		req.Header.Set("HX-Request", "true")
		req.Header.Set("HX-Target", rulesBodyID)
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return string(b)
	}
	version := rulesVersion(app.Settings.For("acme/app").Apply(app.Settings.Base).Merge, false)
	body := ask(http.MethodPost, "/r/acme/app/settings/merge", url.Values{"action": {"answer:tests_pass"}, "v": {version}, "confirm": {"1"}})
	if !strings.Contains(body, `id="saved-line"`) {
		t.Fatalf("the save doesn't say what was saved:\n%s", body)
	}
	m := regexp.MustCompile(`id="rules-body"[^>]* hx-get="([^"]+)"`).FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("the answer asks for no refresh: the test proves nothing\n%s", body)
	}
	// While the page asks for itself again, a part that names no target of
	// its own would put its answer in place of the whole page.
	for _, tag := range regexp.MustCompile(`<[a-z]+[^>]* hx-(?:get|post)=[^>]*>`).FindAllString(body, -1) {
		if !strings.Contains(tag, " hx-target=") {
			t.Errorf("no target of its own: %s", tag)
		}
	}
	app.WaitRulesReads()
	b := ask(http.MethodGet, html.UnescapeString(m[1]), nil)
	if !strings.Contains(b, `id="saved-line"`) || !strings.Contains(b, "Undo") {
		t.Errorf("the refresh %s lost what was saved:\n%s", m[1], b)
	}
	if strings.Contains(b, `hx-get="/r/acme/app/rules?`) {
		t.Error("the refreshed page asks again: it would refresh forever")
	}
}

// holdListReads never answers a read of the pull requests or their CI
// until hold is closed (or the caller gives up).
type holdListReads struct {
	next http.RoundTripper
	hold chan struct{}
}

func (c *holdListReads) RoundTrip(r *http.Request) (*http.Response, error) {
	if listReads([]string{r.URL.Path}) > 0 {
		select {
		case <-c.hold:
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
	}
	return c.next.RoundTrip(r)
}

// pressSetupHost is the code host's side of Setup's check: it counts the reads
// of the check a press makes.
type pressSetupHost struct{ reads atomic.Int32 }

func (h *pressSetupHost) Name() string                            { return "GitHub" }
func (h *pressSetupHost) Repos(context.Context) ([]string, error) { return []string{"acme/app"}, nil }
func (h *pressSetupHost) Read(_ context.Context, _ string, f *setupcheck.Facts) error {
	h.reads.Add(1)
	f.Installed = setupcheck.Yes
	return nil
}

// holdAllButAccess never answers a read of the code host except the checks
// of who the person is and of the installation.
type holdAllButAccess struct {
	next http.RoundTripper
	hold chan struct{}
}

func (c *holdAllButAccess) RoundTrip(r *http.Request) (*http.Response, error) {
	path := r.URL.Path
	if !strings.HasSuffix(path, "/installation") && !strings.Contains(path, "/permission") && path != "/app" && !strings.HasPrefix(path, "/app/") {
		select {
		case <-c.hold:
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
	}
	return c.next.RoundTrip(r)
}

// A button on Setup answers once the check it asks for is made: the one
// fresh check of the setup and of who may press stay, and nothing else
// from the code host is read before the answer (the task list, the
// person's role in the organization, the found files).
func TestSetupPressReadsOnlyTheCheckItAsksFor(t *testing.T) {
	t.Parallel()
	srv, app, _, c := signedInMergeSite(t)
	host := &pressSetupHost{}
	app.Setup = &setupcheck.Runner{Host: host, Now: app.Now}
	calls := &hostCalls{next: app.GitHub.HTTP.Transport}
	hc := *app.GitHub.HTTP
	hc.Transport = calls
	app.GitHub.HTTP = &hc
	app.App.HTTP = &hc
	// Visits before the press, as a person makes them, keep what the answer uses.
	get(t, c, srv.URL+"/r/acme/app/rules")
	get(t, c, srv.URL+"/settings?repo=acme/app&open=setup")
	settleBackground(t, app)
	calls.take()

	hold := make(chan struct{})
	t.Cleanup(func() { close(hold) })
	hc2 := hc
	hc2.Transport = &holdAllButAccess{next: calls, hold: hold}
	app.GitHub.HTTP = &hc2
	app.App.HTTP = &hc2
	before := host.reads.Load()
	code, _, body := postHX(t, c, srv.URL, "/r/acme/app/setup/check", url.Values{"in": {"todo"}})
	if code != http.StatusOK || !strings.Contains(body, `id="setup-required"`) {
		t.Fatalf("the press: %d\n%s", code, body)
	}
	if n := host.reads.Load() - before; n != 1 {
		t.Errorf("the press checked the setup %d times, want 1", n)
	}
}
