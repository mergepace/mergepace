package web

import (
	"context"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/access"
	"github.com/mergepace/mergepace/internal/mergerule"
)

// forgetKeptAccess drops the access answers kept in memory: with none, the
// Rules page has nothing to draw from (rulesFromSaved) and answers with the
// short page.
func forgetKeptAccess(app *Server) {
	app.permMu.Lock()
	app.perms = nil
	app.permMu.Unlock()
}

// heldHost holds every code host call until release is closed (or the
// caller gives up): a code host too slow for the page.
type heldHost struct {
	inner   http.RoundTripper
	release chan struct{}
	armed   chan struct{} // closed: hold calls from now on
}

func (h *heldHost) RoundTrip(r *http.Request) (*http.Response, error) {
	select {
	case <-h.armed:
		select {
		case <-h.release:
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
	default:
	}
	return h.inner.RoundTrip(r)
}

// #3426: a cold load of the Rules tab doesn't wait for the code host: it
// says "Updating the rest from GitHub" (no rule, no state, nothing looser) and asks again by
// itself, and once the code host answers the refresh shows the rules.
func TestRulesColdLoadDoesNotWaitOnHost(t *testing.T) {
	t.Parallel()

	srv, app, _, c := signedInMergeSite(t)
	app.rulesFlights.keep = 0 // keep builds, as a server does: the refresh finds the finished one
	app.rulesWait = noWait
	inner := app.GitHub.HTTP.Transport
	if inner == nil {
		inner = http.DefaultTransport
	}
	host := &heldHost{inner: inner, release: make(chan struct{}), armed: make(chan struct{})}
	app.GitHub.HTTP.Transport = host
	// The frame every page shares (who the person is, what they may see) is
	// kept from an earlier page; Rules itself has not been read.
	if code, _ := get(t, c, srv.URL+"/r/acme/app/agents"); code != http.StatusOK {
		t.Fatalf("warming: %d", code)
	}
	app.WaitTeamReads() // the visit's own read ends before the host is held
	app.forgetRequire("acme/app")
	forgetKeptAccess(app)
	close(host.armed)

	code, b := get(t, c, srv.URL+"/r/acme/app/rules")
	if code != http.StatusOK {
		t.Fatalf("cold rules: %d\n%s", code, b)
	}
	for _, want := range []string{"Updating the rest from", `hx-get="/r/acme/app/rules?refreshed=1"`, `hx-trigger="load"`} {
		if !strings.Contains(b, want) {
			t.Errorf("cold page lacks %q", want)
		}
	}
	for _, not := range []string{"Merge rules", "Required", "Require Mergepace", `id="rules-form"`, "Agent merges"} {
		if strings.Contains(b, not) {
			t.Errorf("cold page shows %q before it is read", not)
		}
	}

	// The code host answers: the build that was under way finishes, and the
	// refresh (htmx asks for the body alone) shows the real page.
	close(host.release)
	var body string
	waitUntil(t, "the refresh to show the page", func() bool {
		req, _ := http.NewRequest(http.MethodGet, srv.URL+"/r/acme/app/rules?refreshed=1", nil)
		req.Header.Set("HX-Request", "true")
		req.Header.Set("HX-Target", rulesBodyID)
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		buf := new(strings.Builder)
		_, _ = bufCopy(buf, resp)
		resp.Body.Close()
		body = buf.String()
		return !strings.Contains(body, "Updating the rest from") && !strings.Contains(body, "Reading your open pull requests")
	})
	if strings.Contains(body, "Updating the rest from") || !strings.Contains(body, "Merge rules") || !strings.Contains(body, "It isn't required yet") ||
		!strings.Contains(body, `<strong>Required checks</strong> <span class="hint">Not required yet</span>`) {
		t.Fatalf("refresh didn't show the rules:\n%s", body)
	}
}

// The cold page asks again a few times, then says to reload: it never
// loops for ever.
func TestRulesColdLoadStopsAsking(t *testing.T) {
	t.Parallel()

	srv, app, _, c := signedInMergeSite(t)
	app.rulesWait = noWait
	inner := app.GitHub.HTTP.Transport
	if inner == nil {
		inner = http.DefaultTransport
	}
	host := &heldHost{inner: inner, release: make(chan struct{}), armed: make(chan struct{})}
	defer close(host.release)
	app.GitHub.HTTP.Transport = host
	get(t, c, srv.URL+"/r/acme/app/agents")
	app.WaitTeamReads() // the visit's own read ends before the host is held
	forgetKeptAccess(app)
	close(host.armed)
	_, b := get(t, c, srv.URL+"/r/acme/app/rules?refreshed="+itoa(rulesRefreshMax))
	if !strings.Contains(b, "Updating the rest from") || strings.Contains(mainOf(b), "hx-trigger") || !strings.Contains(b, "Reload this page") {
		t.Fatalf("last refresh:\n%s", b)
	}
}

func bufCopy(sb *strings.Builder, resp *http.Response) (int64, error) { return io.Copy(sb, resp.Body) }

// #3929, #5658: while the code host hasn't answered, the page still shows
// everything Mergepace keeps itself: the merge stop with Resume merging for
// an admin, and the saved merge rules. Only the open pull requests say they
// are being read.
func TestRulesColdLoadShowsSavedStopAndRules(t *testing.T) {
	t.Parallel()

	srv, app, c := stoppedRulesSite(t, "admin", mergerule.StopUntilPerson)
	app.rulesWait = noWait
	inner := app.GitHub.HTTP.Transport
	if inner == nil {
		inner = http.DefaultTransport
	}
	host := &heldHost{inner: inner, release: make(chan struct{}), armed: make(chan struct{})}
	defer close(host.release)
	app.GitHub.HTTP.Transport = host
	// The person's access is kept from an earlier page.
	if code, _ := get(t, c, srv.URL+"/r/acme/app/agents"); code != http.StatusOK {
		t.Fatalf("warming: %d", code)
	}
	app.WaitTeamReads() // the visit's own read ends before the host is held
	app.forgetRequire("acme/app")
	close(host.armed)

	_, b := get(t, c, srv.URL+"/r/acme/app/rules")
	for _, want := range []string{"Mergepace stopped merging here", `value="resume_merging"`, "Merge rules", "Reading your open pull requests from"} {
		if !strings.Contains(b, want) {
			t.Errorf("cold page lacks %q:\n%s", want, b)
		}
	}
	if strings.Contains(b, "Updating the rest from") {
		t.Error("the short page's line is shown")
	}
}

// Someone whose access isn't kept yet (or kept too long ago) is never
// offered Resume merging on a guess, and nothing is asked of the code host.
func TestKeptRolesNeverAsk(t *testing.T) {
	t.Parallel()

	_, app, h, _ := signedInMergeSite(t)
	h.mu.Lock()
	before := h.total
	h.mu.Unlock()
	who := access.Who{Login: "octo", AccountID: 1}
	lvl := access.Repo("acme/app")
	k := keptRoles{app}
	if _, err := k.Role(context.Background(), who, lvl, false); err == nil {
		t.Fatal("answered with nothing kept")
	}
	app.permMu.Lock()
	app.perms = permsFrom(map[string]permEntry{permKey("octo", 1, "acme/app", false): {perm: "admin", at: app.Now()}})
	app.permMu.Unlock()
	if role, err := k.Role(context.Background(), who, lvl, false); err != nil || role != access.FromCodeHost("admin") {
		t.Fatalf("kept answer: %v %v", role, err)
	}
	app.permMu.Lock()
	app.perms.Put(permKey("octo", 1, "acme/app", false), permEntry{perm: "admin", at: app.Now().Add(-2 * permTTL)})
	app.permMu.Unlock()
	if _, err := k.Role(context.Background(), who, lvl, false); err == nil {
		t.Fatal("answered from an old answer")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.total != before {
		t.Fatalf("%d code host calls", h.total-before)
	}
}

// limitHost answers every call with GitHub's used-up hourly limit.
type limitHost struct{ reset time.Time }

func (l limitHost) RoundTrip(r *http.Request) (*http.Response, error) {
	h := http.Header{}
	h.Set("X-RateLimit-Limit", "5000")
	h.Set("X-RateLimit-Remaining", "0")
	h.Set("X-RateLimit-Reset", strconv.FormatInt(l.reset.Unix(), 10))
	return &http.Response{StatusCode: http.StatusForbidden, Header: h, Request: r,
		Body: io.NopCloser(strings.NewReader(`{"message":"API rate limit exceeded for installation ID 77 ghs_secrettoken"}`))}, nil
}

// With the hourly limit used up the part that needs the code host says so,
// with the reset time and nothing raw, makes no call of its own, and the
// saved rules still show.
func TestRulesReadingSaysTheLimitIsUsedUp(t *testing.T) {
	t.Parallel()

	_, app, h, _ := signedInMergeSite(t)
	reset := time.Now().Add(20 * time.Minute)
	app.GitHub.HTTP.Transport = limitHost{reset: reset}
	if _, _, err := app.GitHub.Permission(context.Background(), "acme", "app", "octo"); err == nil {
		t.Fatal("the fake limit didn't refuse the call")
	}
	h.mu.Lock()
	before := h.total
	h.mu.Unlock()

	rec := httptest.NewRecorder()
	app.rulesReading(rec, httptest.NewRequest(http.MethodGet, "/r/acme/app/rules", nil), "acme/app", 0)
	b := rec.Body.String()
	want := html.EscapeString("GitHub's limit for this hour is nearly used up (resets at " + reset.UTC().Format("15:04") + " UTC). Showing what Mergepace saw last.")
	if !strings.Contains(b, want) || strings.Contains(b, "ghs_") || strings.Contains(b, "ID 77") {
		t.Fatalf("limit page:\n%s", b)
	}
	// #841: the loading page has the same cards as the finished one: the
	// choice and its sections, then one folded Customize line, grey inside.
	for _, want := range []string{`id="rules-level"`, `id="rules-gates"`, `id="customize-fold"`, `id="rest-loading"`} {
		if !strings.Contains(b, want) {
			t.Errorf("loading page lacks %s:\n%s", want, b)
		}
	}
	if strings.Contains(b, `id="mode-loading"`) || strings.Index(b, `id="customize-fold"`) > strings.Index(b, "Updating the rest from") {
		t.Error("the loading page draws other cards than the finished one, or its note isn't last")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.total != before {
		t.Fatalf("the page made %d code host calls", h.total-before)
	}
}
