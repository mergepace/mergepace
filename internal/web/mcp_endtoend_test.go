package web

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
)

func TestConnectorEndToEnd(t *testing.T) {
	t.Parallel()

	var openPullReads atomic.Int64
	site, app := countingConnectorApp(t, "write", &openPullReads)
	app.Router.CacheFor = time.Hour // reads are reused for the whole test
	u := site.URL
	const cb = "https://claude.ai/api/mcp/auth_callback"

	// 1. Unauthenticated: 401 pointing at the metadata.
	code, out := rpc(t, u, "", "initialize", map[string]any{"protocolVersion": "2025-06-18"})
	if code != http.StatusUnauthorized || !strings.Contains(out["www"].(string), `resource_metadata="`+u+`/.well-known/oauth-protected-resource"`) {
		t.Fatalf("no token: %d %v", code, out)
	}
	var prm map[string]any
	resp, _ := http.Get(u + "/.well-known/oauth-protected-resource")
	json.NewDecoder(resp.Body).Decode(&prm)
	resp.Body.Close()
	if prm["resource"] != u+"/mcp" {
		t.Fatalf("resource metadata: %v", prm)
	}
	var asm map[string]any
	resp, _ = http.Get(u + "/.well-known/oauth-authorization-server")
	json.NewDecoder(resp.Body).Decode(&asm)
	resp.Body.Close()
	if asm["registration_endpoint"] != u+"/oauth/register" || asm["issuer"] != u {
		t.Fatalf("server metadata: %v", asm)
	}

	// 2. Register as Claude does.
	resp, _ = http.Post(u+"/oauth/register", "application/json", strings.NewReader(`{"redirect_uris":["`+cb+`"],"client_name":"Claude","token_endpoint_auth_method":"none"}`))
	var reg map[string]any
	json.NewDecoder(resp.Body).Decode(&reg)
	resp.Body.Close()
	clientID, _ := reg["client_id"].(string)
	if resp.StatusCode != http.StatusCreated || clientID == "" {
		t.Fatalf("register: %d %v", resp.StatusCode, reg)
	}
	resp, _ = http.Post(u+"/oauth/register", "application/json", strings.NewReader(`{"redirect_uris":["http://evil.example/cb"]}`))
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("http redirect to another host was registered: %d", resp.StatusCode)
	}

	// 3. Authorize: sign in, see the consent page, allow.
	verifier := strings.Repeat("v", 50)
	sum := sha256.Sum256([]byte(verifier))
	q := url.Values{"response_type": {"code"}, "client_id": {clientID}, "redirect_uri": {cb}, "state": {"st8"},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "code_challenge_method": {"S256"},
		"scope": {"mergepace"}, "resource": {u + "/mcp"}}
	anon := noFollow()
	r, _ := anon.Get(u + "/oauth/authorize?" + q.Encode())
	if r.StatusCode != http.StatusFound || !strings.HasPrefix(r.Header.Get("Location"), "/login?next=") {
		t.Fatalf("anonymous authorize: %d %s", r.StatusCode, r.Header.Get("Location"))
	}
	browser, _ := signIn(t, site, "good")
	if code, body := get(t, browser, u+"/oauth/authorize?"+q.Encode()); code != http.StatusOK || !strings.Contains(body, "claude.ai") || !strings.Contains(body, "octo") {
		t.Fatalf("consent page: %d", code)
	}
	bad := url.Values{}
	for k, v := range q {
		bad[k] = v
	}
	bad.Set("redirect_uri", "https://evil.example/cb")
	if code, _ := get(t, browser, u+"/oauth/authorize?"+bad.Encode()); code != http.StatusBadRequest {
		t.Fatalf("unregistered redirect: %d, want 400 on the page", code)
	}
	form := url.Values{"decision": {"allow"}}
	for k, v := range q {
		form[k] = v
	}
	req, _ := http.NewRequest(http.MethodPost, u+"/oauth/authorize", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "https://evil.example")
	if r, _ := browser.Do(req); r.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-site approval: %d", r.StatusCode)
	}
	req, _ = http.NewRequest(http.MethodPost, u+"/oauth/authorize", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", u)
	r, _ = browser.Do(req)
	loc, _ := url.Parse(r.Header.Get("Location"))
	authCode := loc.Query().Get("code")
	if r.StatusCode != http.StatusFound || !strings.HasPrefix(loc.String(), cb) || loc.Query().Get("state") != "st8" || authCode == "" || loc.Query().Get("iss") != u {
		t.Fatalf("approve: %d %s", r.StatusCode, loc)
	}

	// 4. Exchange the code (once), with PKCE.
	tokForm := url.Values{"grant_type": {"authorization_code"}, "code": {authCode}, "redirect_uri": {cb}, "client_id": {clientID}, "resource": {u + "/mcp"}}
	wrong := url.Values{}
	for k, v := range tokForm {
		wrong[k] = v
	}
	wrong.Set("code_verifier", strings.Repeat("w", 50))
	if code, out := postForm(t, u+"/oauth/token", wrong); code != http.StatusBadRequest || out["error"] != "invalid_grant" {
		t.Fatalf("wrong verifier: %d %v", code, out)
	}
	tokForm.Set("code_verifier", verifier)
	code, tok := postForm(t, u+"/oauth/token", tokForm)
	access, _ := tok["access_token"].(string)
	refresh, _ := tok["refresh_token"].(string)
	if code != http.StatusOK || access == "" || refresh == "" {
		t.Fatalf("token: %d %v", code, tok)
	}

	// 5. Use the tools.
	code, initOut := rpc(t, u, access, "initialize", map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "test"}})
	if code != 200 || initOut["result"].(map[string]any)["protocolVersion"] != "2025-06-18" {
		t.Fatalf("initialize: %d %v", code, initOut)
	}
	// Agents give the claim back once their pull request is open (#161).
	if ins, _ := initOut["result"].(map[string]any)["instructions"].(string); !strings.Contains(ins, releaseRule) || strings.Contains(ins, "released automatically") {
		t.Fatalf("server instructions don't say to release once the pull request is open: %q", ins)
	}
	_, out = rpc(t, u, access, "tools/list", map[string]any{})
	if n := len(out["result"].(map[string]any)["tools"].([]any)); n != 27 {
		t.Fatalf("%d tools, want 27 (request_changes, #1514)", n)
	}
	// The first tab is called Today, not Overview (#3275).
	if b, _ := json.Marshal(out["result"]); strings.Contains(string(b), "Overview") {
		t.Fatalf("tool text still says Overview: %s", b)
	}
	call := func(name string, args map[string]any) map[string]any {
		_, out := rpc(t, u, access, "tools/call", map[string]any{"name": name, "arguments": args})
		res, _ := out["result"].(map[string]any)
		if res == nil {
			t.Fatalf("%s: %v", name, out)
		}
		return res
	}
	if res := call("next_task", map[string]any{"repo": "acme/app"}); res["isError"] != true {
		t.Fatalf("next_task without an agent name: %v", res)
	}
	res := call("next_task", map[string]any{"repo": "acme/app", "agent": "b1"})
	sc := res["structuredContent"].(map[string]any)
	if res["isError"] == true || sc["status"] != "assigned" {
		t.Fatalf("next_task: %v", res)
	}
	if ins, _ := sc["instructions"].(string); !strings.Contains(ins, `"Fixes #6"`) || !strings.Contains(ins, "acme/app") || !strings.Contains(ins, "lasts 120 minutes") ||
		!strings.HasSuffix(ins, " "+releaseRule) {
		t.Fatalf("default instructions: %q", ins)
	}
	// The issue's own text comes in a marked block, apart from the
	// instructions (#252).
	if tt, _ := sc["task_text"].(string); !strings.Contains(tt, "--- task text from github ---\nTitle: ") || !strings.HasSuffix(tt, "--- end of task text ---\n") {
		t.Fatalf("task_text: %q", tt)
	}
	leaseID := sc["lease"].(map[string]any)["id"].(string)
	if l := sc["lease"].(map[string]any); l["agent"] != "octo/b1" {
		t.Fatalf("agent name: %v", l["agent"])
	}
	// A second session gets its own task, not the first one's.
	res2 := call("next_task", map[string]any{"repo": "acme/app", "agent": "b2"})
	if sc2, _ := res2["structuredContent"].(map[string]any); sc2["status"] == "assigned" && sc2["lease"].(map[string]any)["id"] == leaseID {
		t.Fatalf("second session got the first session's claim")
	}
	if res := call("next_task", map[string]any{"repo": "acme/renamed", "agent": "b1"}); res["isError"] != true {
		t.Fatalf("permission answered for another account was accepted: %v", res)
	}
	if res := call("next_task", map[string]any{"repo": "other/secret", "agent": "b1"}); res["isError"] != true || !strings.Contains(res["content"].([]any)[0].(map[string]any)["text"].(string), "isn't installed") {
		t.Fatalf("repo without the app: %v", res)
	}
	if res := call("repo_status", map[string]any{"repo": "other/secret"}); res["isError"] != true || !strings.Contains(res["content"].([]any)[0].(map[string]any)["text"].(string), "my_repos") {
		t.Fatalf("repo_status for a repository you can't see offers no next step: %v", res)
	}
	if res := call("repo_status", map[string]any{"repo": "acme/app"}); res["isError"] == true {
		t.Fatalf("repo_status: %v", res)
	}
	// Without a repo, the last one used is taken.
	if res := call("repo_status", map[string]any{}); res["isError"] == true || res["structuredContent"].(map[string]any)["repo"] != "acme/app" {
		t.Fatalf("repo_status without repo: %v", res)
	}
	// "6" is the same task as "#6": b1's own claim is renewed.
	if res := call("claim_task", map[string]any{"repo": "acme/app", "agent": "b1", "task": "6", "paths": []any{"web/index.html"}}); res["isError"] == true ||
		res["structuredContent"].(map[string]any)["task"].(map[string]any)["ref"] != "#6" ||
		res["structuredContent"].(map[string]any)["lease"].(map[string]any)["id"] != leaseID ||
		!strings.HasSuffix(res["structuredContent"].(map[string]any)["instructions"].(string), " "+releaseRule) {
		t.Fatalf("claim_task with a bare number: %v, want b1's claim on #6 renewed, with the release rule", res)
	}
	if res := call("renew_claim", map[string]any{"lease_id": leaseID}); res["isError"] == true {
		t.Fatalf("renew: %v", res)
	}
	call("next_task", map[string]any{"repo": "acme/app", "agent": "b3"}) // warms the router's cache
	before := openPullReads.Load()
	call("next_task", map[string]any{"repo": "acme/app", "agent": "b3"})
	if openPullReads.Load() != before {
		t.Fatalf("next_task read the open pull requests again within CacheFor; the cache is the premise of this check: check that route.Router.snapshot still reuses its reads for CacheFor")
	}
	if res := call("release_claim", map[string]any{"lease_id": leaseID}); res["isError"] == true ||
		res["structuredContent"].(map[string]any)["reason"] != "Task #6 stays held for about two minutes." {
		t.Fatalf("release: %v, want it to say #6 stays held", res)
	}
	// The next decision reads the git host again.
	call("next_task", map[string]any{"repo": "acme/app", "agent": "b3"})
	if openPullReads.Load() == before {
		t.Fatalf("next_task after release_claim did not read the open pull requests again")
	}
	if res := call("next_task", map[string]any{"repo": "acme/app", "agent": "b1", "sneaky": 1}); res["isError"] != true {
		t.Fatalf("unknown argument accepted: %v", res)
	}
	// Pause everything (#724): write access pauses; work waits after.
	if res := call("pause_everything", map[string]any{"repo": "acme/app", "until": "soon"}); res["isError"] != true {
		t.Fatalf("pause with a bad until: %v", res)
	}
	if res := call("pause_everything", map[string]any{"repo": "acme/app"}); res["isError"] == true || res["structuredContent"].(map[string]any)["paused"] != true ||
		res["structuredContent"].(map[string]any)["by"] != "octo" {
		t.Fatalf("pause: %v", res)
	}
	if res := call("next_task", map[string]any{"repo": "acme/app", "agent": "b1"}); res["structuredContent"].(map[string]any)["why"] != WhyPaused {
		t.Fatalf("next_task while paused: %v", res)
	}
	if _, err := app.resume("acme/app", "admin"); err != nil {
		t.Fatal(err)
	}
	// A launcher start whose first next_task finds no task is recorded
	// once as start_empty (#3079); a start that gets a task is not.
	app.Events.UseClaims(savedClaims{}) // the saved claims show b9 never held one
	startEmpty := func() (n int) {
		pending, _ := app.Events.Pending()
		for _, e := range pending {
			if e.Kind == events.StartEmpty && e.Agent == "octo/b9-s-9999aaaa" {
				n++
			}
		}
		return n
	}
	first := call("next_task", map[string]any{"repo": "acme/app", "agent": "b9-s-9999aaaa"})
	if st, _ := first["structuredContent"].(map[string]any)["status"].(string); st == "assigned" {
		t.Fatalf("a third session got a task, so this check can't see an empty start: %v", first)
	}
	call("next_task", map[string]any{"repo": "acme/app", "agent": "b9-s-9999aaaa"})
	if n := startEmpty(); n != 1 {
		t.Fatalf("%d start_empty events for an empty first next_task asked twice, want 1", n)
	}

	// 6. Refresh rotates. A racing refresh with the token just replaced gets
	// the same answer; an older one ends the whole sign-in.
	rf := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refresh}, "client_id": {clientID}}
	code, r1 := postForm(t, u+"/oauth/token", rf)
	if code != http.StatusOK || r1["refresh_token"] == refresh {
		t.Fatalf("refresh: %d %v", code, r1)
	}
	if code, again := postForm(t, u+"/oauth/token", rf); code != http.StatusOK || again["refresh_token"] != r1["refresh_token"] {
		t.Fatalf("racing refresh within the grace window: %d %v", code, again)
	}
	next := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {r1["refresh_token"].(string)}, "client_id": {clientID}}
	code, r2 := postForm(t, u+"/oauth/token", next)
	if code != http.StatusOK {
		t.Fatalf("second refresh: %d %v", code, r2)
	}
	if code, out := postForm(t, u+"/oauth/token", rf); code != http.StatusBadRequest || out["error"] != "invalid_grant" {
		t.Fatalf("old refresh token reused: %d %v", code, out)
	}
	latest := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {r2["refresh_token"].(string)}, "client_id": {clientID}}
	if code, _ := postForm(t, u+"/oauth/token", latest); code != http.StatusBadRequest {
		t.Fatalf("the sign-in should have ended after a reused token: %d", code)
	}
	rf.Set("refresh_token", access)
	if code, _ := postForm(t, u+"/oauth/token", rf); code != http.StatusBadRequest {
		t.Fatalf("access token accepted as refresh: %d", code)
	}
	// A refresh token isn't an access token either.
	if code, _ := rpc(t, u, refresh, "ping", nil); code != http.StatusUnauthorized {
		t.Fatalf("refresh token accepted as access: %d", code)
	}
	// Browsers from other sites are refused.
	req, _ = http.NewRequest(http.MethodPost, u+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	req.Header.Set("Authorization", "Bearer "+access)
	req.Header.Set("Origin", "https://evil.example")
	if r, _ := http.DefaultClient.Do(req); r.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-site MCP call: %d", r.StatusCode)
	}
	// A code works once; using it again also ends the sign-in made from it
	// (internal/oauth tests that part, #1646).
	if code, out := postForm(t, u+"/oauth/token", tokForm); code != http.StatusBadRequest || out["error"] != "invalid_grant" {
		t.Fatalf("code reused: %d %v", code, out)
	}
}
