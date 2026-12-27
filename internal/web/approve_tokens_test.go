package web

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/settings"
)

// Approvals through the API are stored under the access key's owner and
// bound to the key, which joins its maker's group: "rev" approving on
// GitHub and rev's key approving through the API is 1 reviewer.
func TestAPIApprovalsAreTheKeyOwners(t *testing.T) {
	t.Parallel()

	srv, app, h := mergeSite(t)
	app.AgentClaimed = func(context.Context, string, string) (bool, error) { return false, nil }
	app.KeyClaimed = func(context.Context, string, string) (bool, error) { return false, nil }
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	tok, c, _ := listed(t, app)(app.Tokens.MakeBy("acme/app", "rev", 5, time.Now()))
	ask := func() map[string]any { app.forgetPR("acme/app", 42); _, out := canMerge(t, srv.URL, 42); return out }
	p := mergerule.Policy{Default: mergerule.Outcome{Kind: mergerule.ReviewerAgent, Reviewers: 2}}
	st := settings.From("acme/app", app.Settings.Base)
	st.Merge, st.UpdatedAt = &p, time.Now()
	if err := app.Settings.Set(st); err != nil {
		t.Fatal(err)
	}
	approve := func(agent string) (int, map[string]any) {
		return post(t, srv.URL+"/api/v1/approve", tok, `{"repo":"acme/app","pr":42,"agent":"`+agent+`","head":"abc123"}`)
	}

	// Another login in front is refused.
	if code, out := approve("lead/reviewer"); code != http.StatusUnprocessableEntity {
		t.Fatalf("approving as lead/reviewer with rev's key: %d %v", code, out)
	}
	// A session that claimed tasks under its bare name can't approve
	// under the owner's name either.
	app.Router.Leases.Grant("acme/app", "b1", "#6", []string{"web/**"}, time.Hour, time.Now())
	if code, out := approve("b1"); code != http.StatusConflict || !strings.Contains(out["error"].(string), "b1 has claimed tasks") {
		t.Fatalf("builder approving with the key: %d %v", code, out)
	}

	code, out := approve("reviewer")
	if code != http.StatusOK || out["agent"] != "rev/reviewer" {
		t.Fatalf("approving with rev's key: %d %v", code, out)
	}
	if a := app.Approvals.For("acme/app", 42, "abc123"); len(a) != 1 || a[0].Agent != "rev/reviewer" || a[0].TokenNonce != c.Nonce || a[0].MakerID != 5 {
		t.Fatalf("stored approvals: %+v", a)
	}
	h.mu.Lock()
	h.reviews = `[{"state":"APPROVED","commit_id":"abc123","user":{"login":"rev"}}]`
	h.mu.Unlock()
	if out := ask(); out["allowed"] != false || !strings.Contains(out["why"].(string), "(1 so far)") {
		t.Fatalf("rev on GitHub plus rev's key through the API: %v", out)
	}
	// The same name with the key's own login in front is the same session.
	if code, out := approve("REV/reviewer"); code != http.StatusOK {
		t.Fatalf("approving as REV/reviewer: %d %v", code, out)
	}
	if out := ask(); !strings.Contains(out["why"].(string), "(1 so far)") {
		t.Fatalf("after approving again as REV/reviewer: %v", out)
	}
}

// An approval through the API is stored under the key's owner
// ("rev/reviewer"), while claims through the API keep the name as typed
// ("reviewer"). Claiming that bare name later still voids the approval,
// as it did before approvals were stored under the owner.
func TestAPIApprovalVoidedByLaterBareClaim(t *testing.T) {
	t.Parallel()

	srv, app, _ := mergeSite(t)
	app.AgentClaimed = func(context.Context, string, string) (bool, error) { return false, nil }
	app.KeyClaimed = func(context.Context, string, string) (bool, error) { return false, nil }
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	tok, tc, _ := listed(t, app)(app.Tokens.MakeBy("acme/app", "rev", 5, time.Now()))
	holdClaims(t, app, tc)
	ask := func() map[string]any { app.forgetPR("acme/app", 42); _, out := canMerge(t, srv.URL, 42); return out }
	p := mergerule.Policy{Default: mergerule.Outcome{Kind: mergerule.ReviewerAgent}}
	st := settings.From("acme/app", app.Settings.Base)
	st.Merge, st.UpdatedAt = &p, time.Now()
	if err := app.Settings.Set(st); err != nil {
		t.Fatal(err)
	}

	code, out := post(t, srv.URL+"/api/v1/approve", tok, `{"repo":"acme/app","pr":42,"agent":"reviewer","head":"abc123"}`)
	if code != http.StatusOK || out["agent"] != "rev/reviewer" {
		t.Fatalf("approving with rev's key: %d %v", code, out)
	}
	if out := ask(); out["allowed"] != true {
		t.Fatalf("after rev/reviewer approved: %v", out)
	}
	app.Router.Leases.Grant("acme/app", "reviewer", "#6", []string{"web/**"}, time.Hour, time.Now())
	if out := ask(); out["allowed"] != false {
		t.Fatalf("rev/reviewer still counts after claiming as bare reviewer: %v", out)
	}
}

// Five agent names sent through one token count as one reviewer, through
// an access key and through the server-wide access key alike. Once the token counts,
// its other names are skipped (not looked up), so only the first is named.
func TestOneTokenIsOneReviewer(t *testing.T) {
	t.Parallel()

	srv, app, _ := mergeSite(t)
	app.AgentClaimed = func(context.Context, string, string) (bool, error) { return false, nil }
	app.KeyClaimed = func(context.Context, string, string) (bool, error) { return false, nil }
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	tok, tc, _ := listed(t, app)(app.Tokens.MakeBy("acme/app", "rev", 5, time.Now()))
	holdClaims(t, app, tc)
	ask := func() map[string]any { app.forgetPR("acme/app", 42); _, out := canMerge(t, srv.URL, 42); return out }
	p := mergerule.Policy{Default: mergerule.Outcome{Kind: mergerule.ReviewerAgent, Reviewers: 2}}
	st := settings.From("acme/app", app.Settings.Base)
	st.Merge, st.UpdatedAt = &p, time.Now()
	if err := app.Settings.Set(st); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{tok, "tok"} {
		for _, name := range []string{"r1", "r2", "r3", "r4", "r5"} {
			if code, out := post(t, srv.URL+"/api/v1/approve", key, `{"repo":"acme/app","pr":42,"agent":"`+name+`","head":"abc123"}`); code != http.StatusOK {
				t.Fatalf("approving as %s: %d %v", name, code, out)
			}
		}
		if key == tok {
			out := ask()
			why, _ := out["why"].(string)
			if out["allowed"] != false || !strings.Contains(why, "(1 so far)") || !strings.Contains(why, "Approved by r1 (through an access key made by rev).") {
				t.Fatalf("five names through one token: %v", out)
			}
		}
	}
	// The server-wide access key is a second reviewer: different tokens, and it has no maker.
	out := ask()
	why, _ := out["why"].(string)
	if out["allowed"] != true || !strings.Contains(why, "(through an access key made by rev)") || !strings.Contains(why, "(through the server-wide access key)") {
		t.Fatalf("rev's token plus the server-wide access key: %v", out)
	}
}

// A token can approve only while its maker has write access, asked fresh
// at approve time; a token without its maker's account ID (made before
// approvals were bound) can't approve at all.
func TestTokenMakerNeedsWriteToApprove(t *testing.T) {
	t.Parallel()

	srv, app, h := mergeSite(t)
	app.AgentClaimed = func(context.Context, string, string) (bool, error) { return false, nil }
	app.KeyClaimed = func(context.Context, string, string) (bool, error) { return false, nil }
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	now := time.Now()
	approve := func(tok string) (int, map[string]any) {
		return post(t, srv.URL+"/api/v1/approve", tok, `{"repo":"acme/app","pr":42,"agent":"reviewer","head":"abc123"}`)
	}
	old, _, _ := listed(t, app)(app.Tokens.Make("acme/app", "rev", now))
	if code, out := approve(old); code != http.StatusForbidden || !strings.Contains(out["error"].(string), "Make a new access key on the repository's Agents tab to approve through it.") {
		t.Fatalf("token without an account ID: %d %v", code, out)
	}
	// The login now belongs to another account (renamed and taken).
	taken, _, _ := listed(t, app)(app.Tokens.MakeBy("acme/app", "rev", 6, now))
	if code, out := approve(taken); code != http.StatusForbidden || !strings.Contains(out["error"].(string), "no longer has write access") {
		t.Fatalf("token of another account named rev: %d %v", code, out)
	}
	tok, _, _ := listed(t, app)(app.Tokens.MakeBy("acme/app", "rev", 5, now))
	h.mu.Lock()
	h.perm = "read"
	h.mu.Unlock()
	if code, out := approve(tok); code != http.StatusForbidden || !strings.Contains(out["error"].(string), "rev made this access key and no longer has write access to acme/app") {
		t.Fatalf("maker lost write: %d %v", code, out)
	}
	if got := app.Approvals.For("acme/app", 42, "abc123"); len(got) != 0 {
		t.Fatalf("refused approvals were stored: %+v", got)
	}
	h.mu.Lock()
	h.perm = "maintain"
	h.mu.Unlock()
	if code, out := approve(tok); code != http.StatusOK {
		t.Fatalf("maker with maintain: %d %v", code, out)
	}
}

// withPermission answers the GitHub permission lookups of app's client for
// the signed-in test person octo (account 1) with perm, and passes every
// other request on to the client's own fake. The returned func changes the
// answer.
func withPermission(t *testing.T, app *Server, perm string) (set func(string)) {
	t.Helper()
	base, err := url.Parse(app.GitHub.BaseURL)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	proxy := httputil.NewSingleHostReverseProxy(base)
	proxy.Transport = app.GitHub.HTTP.Transport
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/acme/app/collaborators/octo/permission" {
			mu.Lock()
			p := perm
			mu.Unlock()
			io.WriteString(w, `{"permission":"`+p+`","user":{"id":1}}`)
			return
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	app.GitHub = &github.Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}
	return func(p string) { mu.Lock(); perm = p; mu.Unlock() }
}

// Making an access key needs write access, asked fresh every time: a
// person who can only read the repository gets none, and a token made
// with write access carries its maker's account ID.
func TestMakeTokenNeedsWrite(t *testing.T) {
	t.Parallel()

	site, _, app := signinApp(t)
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	setPerm := withPermission(t, app, "read")
	c, _ := signIn(t, site, "good") // octo
	code, body := tokenForm(t, c, site.URL+"/connect/tokens", site.URL, url.Values{"repo": {"acme/app"}})
	if code != http.StatusForbidden || !strings.Contains(body, "Access keys need write access to acme/app. Ask an admin.") || strings.Contains(body, agenttoken.Prefix) {
		t.Fatalf("read-only person making a token: %d", code)
	}
	setPerm("write")
	code, body = tokenForm(t, c, site.URL+"/connect/tokens", site.URL, url.Values{"repo": {"acme/app"}})
	i := strings.Index(body, agenttoken.Prefix)
	if code != http.StatusOK || i < 0 {
		t.Fatalf("writer making a token: %d", code)
	}
	got, err := app.Tokens.Check(body[i:i+strings.IndexAny(body[i:], "<\n ")], time.Now())
	if err != nil || got.By != "octo" || got.ID != 1 {
		t.Fatalf("token: %+v %v", got, err)
	}
	// Losing write shows at once, not after the access cache expires.
	setPerm("read")
	if code, _ := tokenForm(t, c, site.URL+"/connect/tokens", site.URL, url.Values{"repo": {"acme/app"}}); code != http.StatusForbidden {
		t.Fatalf("after losing write: %d", code)
	}
}
