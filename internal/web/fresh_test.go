package web

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"

	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/mcp"
	"github.com/mergepace/mergepace/internal/oauth"
)

// The tests below cover #387: writes ask GitHub for the person's access
// again instead of trusting an answer kept for up to permTTL, and refuse
// when GitHub can't answer. Reads and pages keep using the kept answer.

// permSwitch answers GitHub's permission lookups for octo (account 1) on
// acme/app with the permission set, or fails them when it is "outage", and
// counts them. Every other request goes on to app's own fake.
func permSwitch(t *testing.T, app *Server, perm string) (set func(string), lookups func() int) {
	t.Helper()
	base, err := url.Parse(app.GitHub.BaseURL)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	n := 0
	proxy := httputil.NewSingleHostReverseProxy(base)
	proxy.Transport = app.GitHub.HTTP.Transport
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/acme/app/collaborators/octo/permission" {
			mu.Lock()
			p := perm
			n++
			mu.Unlock()
			if p == "outage" {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadGateway)
				io.WriteString(w, `{"message":"Server Error"}`)
				return
			}
			io.WriteString(w, `{"permission":"`+p+`","user":{"id":1}}`)
			return
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	app.GitHub = &github.Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}
	return func(p string) { mu.Lock(); perm = p; mu.Unlock() },
		func() int { mu.Lock(); defer mu.Unlock(); return n }
}

// postRules sends a form to one of the Rules page's addresses as the
// signed-in browser c.
func postRules(t *testing.T, c *http.Client, site, path string, v url.Values) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, site+path, strings.NewReader(v.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", site)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// Cancelling someone else's token asks GitHub again whether the person is
// still an admin, and is refused when GitHub can't say.
func TestCancelTokenAsksForAccessAgain(t *testing.T) {
	t.Parallel()

	site, app := connectorApp(t, "admin")
	set, _ := permSwitch(t, app, "admin")
	browser, _ := signIn(t, site, "good")
	_, theirs, _ := app.Tokens.Make("acme/app", "someone", time.Now())
	if err := app.Issued.Add(theirs, time.Now()); err != nil {
		t.Fatal(err)
	}
	get(t, browser, site.URL+"/r/acme/app/rules") // keeps "admin"
	cancel := func() (int, string) {
		return tokenForm(t, browser, site.URL+"/connect/tokens/cancel", site.URL, url.Values{"token": {theirs.Nonce}})
	}

	set("outage")
	if code, body := cancel(); code != http.StatusServiceUnavailable || !strings.Contains(body, "Try again in a minute") {
		t.Fatalf("cancel during the outage: %d, want 503", code)
	}
	set("write")
	if code, _ := cancel(); code != http.StatusForbidden {
		t.Fatalf("cancel after admin was removed: %d, want 403", code)
	}
	if got, _ := app.Issued.Get(theirs.Nonce); !got.Cancelled.IsZero() {
		t.Fatal("the token was cancelled by someone who is no longer an admin")
	}
	set("admin")
	if code, _ := cancel(); code != http.StatusOK {
		t.Fatalf("cancel as admin: %d, want 200", code)
	}
}

// slowAnswer keeps the first answer about a person's access until release is
// closed, and says on got when it has it.
type slowAnswer struct {
	next         http.RoundTripper
	used         atomic.Bool
	got, release chan struct{}
}

func (h *slowAnswer) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := h.next.RoundTrip(r)
	if strings.HasSuffix(r.URL.Path, "/permission") && h.used.CompareAndSwap(false, true) {
		close(h.got)
		<-h.release
	}
	return resp, err
}

// A change never uses the answer to a page's own question that GitHub gave
// before: it asks again, also while that one is still on its way (#1608).
func TestChangeDoesNotJoinAPagesLookup(t *testing.T) {
	t.Parallel()

	_, app := connectorApp(t, "admin")
	set, _ := permSwitch(t, app, "admin")
	h := &slowAnswer{next: app.GitHub.HTTP.Transport, got: make(chan struct{}), release: make(chan struct{})}
	app.GitHub.HTTP.Transport = h
	ctx := context.Background()
	page := make(chan string, 1)
	go func() {
		perm, _ := app.permission(ctx, "octo", 1, "acme/app", false)
		page <- perm
	}()
	<-h.got
	set("read")
	change := make(chan string, 1)
	go func() {
		perm, _ := app.permission(ctx, "octo", 1, "acme/app", true)
		change <- perm
	}()
	select {
	case perm := <-change:
		if perm != "read" {
			t.Errorf("the change got %q, want read", perm)
		}
	case <-time.After(10 * time.Second):
		t.Error("the change waited for the page's lookup")
	}
	close(h.release)
	<-page
	if perm, _ := app.permission(ctx, "octo", 1, "acme/app", false); perm != "read" {
		t.Errorf("the page's older answer replaced the newer one: %q", perm)
	}
}

// The connector's write tools (next_task, claim_task, approve_pr through
// need; renew_claim and release_claim) ask GitHub again; looking
// (repo_status, can_merge) keeps the kept answer.
func TestConnectorWritesAskForAccessAgain(t *testing.T) {
	t.Parallel()

	_, app := connectorApp(t, "write")
	clock := &firstClock{}
	app.Now = clock.now
	set, lookups := permSwitch(t, app, "write")
	ctx := context.WithValue(context.Background(), mcpUserKey{}, &oauth.User{Login: "octo", ID: 1})
	if err := app.need(ctx, "acme/app", true); err != nil {
		t.Fatalf("write access: %v", err)
	}
	set("read") // write access removed on GitHub

	before := lookups()
	if err := app.need(ctx, "acme/app", false); err != nil {
		t.Fatalf("looking with the kept answer: %v", err)
	}
	if got := lookups(); got != before {
		t.Fatalf("a read asked GitHub again (%d lookups, then %d)", before, got)
	}
	var ue *mcp.UserError
	if err := app.need(ctx, "acme/app", true); !errors.As(err, &ue) || !strings.Contains(ue.Msg, "can only read") {
		t.Fatalf("taking work after write access was removed: %v, want refused", err)
	}

	l, err := app.Router.Leases.Grant("acme/app", "octo/b1", "#6", nil, time.Hour, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	args := json.RawMessage(`{"lease_id":"` + l.ID + `"}`)
	if _, err := app.mcpLeaseOp(ctx, args, false); !errors.As(err, &ue) || !strings.Contains(ue.Msg, "No active claim") {
		t.Fatalf("renew_claim after write access was removed: %v, want it to look missing", err)
	}

	set("outage")
	if err := app.need(ctx, "acme/app", false); err != nil {
		t.Fatalf("looking during the outage: %v, want the kept answer", err)
	}
	// Within the minute the kept refusal answers a write; after it GitHub is
	// asked again (#1643).
	if err := app.need(ctx, "acme/app", true); !errors.As(err, &ue) || !strings.Contains(ue.Msg, "can only read") {
		t.Fatalf("taking work within the minute: %v, want the kept refusal", err)
	}
	clock.add(time.Minute)
	if err := app.need(ctx, "acme/app", true); !errors.As(err, &ue) || ue.Msg != accessCheckFailed {
		t.Fatalf("taking work during the outage: %v, want %q", err, accessCheckFailed)
	}
	if _, err := app.mcpLeaseOp(ctx, args, true); !errors.As(err, &ue) || ue.Msg != accessCheckFailed {
		t.Fatalf("release_claim during the outage: %v, want %q", err, accessCheckFailed)
	}
	if _, ok := app.Router.Leases.Get(l.ID, time.Now()); !ok {
		t.Fatal("the claim was released without checking access")
	}

	set("write")
	if _, err := app.mcpLeaseOp(ctx, args, true); err != nil {
		t.Fatalf("release_claim with write access: %v", err)
	}
}

// A slower lookup that started earlier can't overwrite a fresher answer.
func TestPermissionKeepsOnlyNewerAnswers(t *testing.T) {
	t.Parallel()

	_, app := connectorApp(t, "write")
	permSwitch(t, app, "write")
	key := permKey("octo", 1, "acme/app", false)
	future := app.Now().Add(time.Hour) // a fresher answer than any lookup that starts now
	app.permMu.Lock()
	app.perms = permsFrom(map[string]permEntry{key: {perm: "admin", at: future}})
	app.permMu.Unlock()

	got, err := app.permission(context.Background(), "octo", 1, "acme/app", true)
	if err != nil || got != "write" {
		t.Fatalf("lookup: %q %v, want write", got, err)
	}
	app.permMu.Lock()
	kept, _ := app.perms.Get(key)
	app.permMu.Unlock()
	if kept.perm != "admin" || !kept.at.Equal(future) {
		t.Fatalf("the older lookup replaced the kept answer: %+v", kept)
	}
}

// Lookups for the same key that run at the same time share one call.
func TestSharedCallsRunOnce(t *testing.T) {
	// Not parallel: watchLookupWaits sets a package-wide hook.
	_, f := connectorApp(t, "write")
	waits := watchLookupWaits(t, "k")
	var mu sync.Mutex
	calls := 0
	release := make(chan struct{})
	started := make(chan struct{}, 1)
	var wg sync.WaitGroup
	results := make([]string, 5)
	for i := range results {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i], _ = f.sharedLookupCtx(context.Background(), "k", func() (string, error) {
				mu.Lock()
				calls++
				mu.Unlock()
				started <- struct{}{}
				<-release
				return "admin", nil
			})
		}()
		if i == 0 {
			<-started // the first call is running before the others arrive
		}
	}
	for range results[1:] {
		<-waits // each of the others is waiting on the first call
	}
	close(release)
	wg.Wait()
	if calls != 1 {
		t.Fatalf("%d calls, want 1", calls)
	}
	for _, r := range results {
		if r != "admin" {
			t.Fatalf("results %v", results)
		}
	}
	// A later call runs again.
	if _, _ = f.sharedLookupCtx(context.Background(), "k", func() (string, error) { mu.Lock(); calls++; mu.Unlock(); return "", nil }); calls != 2 {
		t.Fatalf("a later call didn't run: %d", calls)
	}
}

// During a GitHub outage, renew_claim / release_claim answer the same for a
// claim that exists (not the caller's) and one that doesn't.
func TestLeaseOpsDontLeakDuringOutage(t *testing.T) {
	t.Parallel()

	_, app := connectorApp(t, "write")
	set, _ := permSwitch(t, app, "write")
	ctx := context.WithValue(context.Background(), mcpUserKey{}, &oauth.User{Login: "octo", ID: 1})
	theirs, err := app.Router.Leases.Grant("acme/app", "other/b1", "#7", nil, time.Hour, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	set("outage")
	for _, release := range []bool{false, true} {
		_, e1 := app.mcpLeaseOp(ctx, json.RawMessage(`{"lease_id":"`+theirs.ID+`"}`), release)
		_, e2 := app.mcpLeaseOp(ctx, json.RawMessage(`{"lease_id":"nope"}`), release)
		if e1 == nil || e2 == nil || e1.Error() != e2.Error() {
			t.Fatalf("release=%v: %v vs %v, want the same answer", release, e1, e2)
		}
	}
	if _, ok := app.Router.Leases.Get(theirs.ID, time.Now()); !ok {
		t.Fatal("another login's claim was released")
	}
}
