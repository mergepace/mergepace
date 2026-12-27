package web

import (
	"context"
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
