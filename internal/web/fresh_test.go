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
	"regexp"
	"strings"
	"sync"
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

// An admin whose access is removed after the page kept "admin" can't save
// settings or merge rules; the fresh answer then shows on the page too.
func TestWritesAskForAccessAgain(t *testing.T) {
	t.Parallel()

	site, app := connectorApp(t, "admin")
	set, lookups := permSwitch(t, app, "admin")
	browser, _ := signIn(t, site, "good")
	if code, body := get(t, browser, site.URL+"/r/acme/app/rules"); code != http.StatusOK || formDisabled(body) {
		t.Fatalf("rules page as admin: %d, want an editable form", code)
	}
	set("write") // an owner takes admin away on GitHub

	// Pages still use the kept answer: no new lookup.
	before := lookups()
	if code, body := get(t, browser, site.URL+"/r/acme/app/rules"); code != http.StatusOK || formDisabled(body) {
		t.Fatalf("rules page within %v: %d, want the kept answer", permTTL, code)
	}
	if got := lookups(); got != before {
		t.Fatalf("showing the page asked GitHub again (%d lookups, then %d)", before, got)
	}

	if code, body := postRules(t, browser, site.URL, "/r/acme/app/settings", goodForm()); code != http.StatusForbidden || !strings.Contains(body, "Only the repository") {
		t.Fatalf("saving settings after admin was removed: %d, want 403", code)
	}
	if _, saved := app.Settings.Get("acme/app"); saved {
		t.Fatal("settings were saved by someone who is no longer an admin")
	}
	if code, _ := postRules(t, browser, site.URL, "/r/acme/app/settings/merge", url.Values{"action": {"save"}}); code != http.StatusForbidden {
		t.Fatalf("saving merge rules after admin was removed: %d, want 403", code)
	}
	// The fresh answer replaced the kept one.
	if _, body := get(t, browser, site.URL+"/r/acme/app/rules"); !formDisabled(body) {
		t.Fatal("the page still offers changes after GitHub said the person isn't an admin")
	}

	// Given back: saving works at once.
	set("admin")
	if code, _ := postRules(t, browser, site.URL, "/r/acme/app/settings", goodForm()); code != http.StatusSeeOther {
		t.Fatalf("saving settings as admin again: %d, want 303", code)
	}
}

// When GitHub can't answer, writes are refused with what to do, never
// allowed from the kept answer; pages keep working.
func TestWritesRefusedWhenGitHubCantAnswer(t *testing.T) {
	t.Parallel()

	site, app := connectorApp(t, "admin")
	set, _ := permSwitch(t, app, "admin")
	browser, _ := signIn(t, site, "good")
	get(t, browser, site.URL+"/r/acme/app/rules") // keeps "admin"
	set("outage")

	if code, body := get(t, browser, site.URL+"/r/acme/app/rules"); code != http.StatusOK || formDisabled(body) {
		t.Fatalf("rules page during the outage: %d, want the kept answer", code)
	}
	code, body := postRules(t, browser, site.URL, "/r/acme/app/settings", goodForm())
	if code != http.StatusServiceUnavailable || !strings.Contains(body, "Couldn&#39;t check your access with GitHub. Try again in a minute.") {
		t.Fatalf("saving settings during the outage: %d, want 503 with what to do", code)
	}
	if _, saved := app.Settings.Get("acme/app"); saved {
		t.Fatal("settings were saved without checking access")
	}
	if code, body := postRules(t, browser, site.URL, "/r/acme/app/settings/merge", url.Values{"action": {"save"}}); code != http.StatusServiceUnavailable || !strings.Contains(body, "Try again in a minute") {
		t.Fatalf("saving merge rules during the outage: %d, want 503", code)
	}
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

// disabledAttr matches a disabled attribute inside a tag, not the word
// "disabled" in the page's text.
var disabledAttr = regexp.MustCompile(`<(?:input|select|textarea|button|fieldset)\b[^>]*\sdisabled\b`)

// formDisabled says whether the page's form is read-only: a form control
// or fieldset carries the disabled attribute.
func formDisabled(body string) bool { return disabledAttr.MatchString(body) }
