package web

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/ghapp"
)

func TestAgentTokensWorkOnOneRepository(t *testing.T) {
	t.Parallel()

	app, srv := tokenServer(t)
	tok, _, _ := listed(t, app)(app.Tokens.Make("Acme/App", "octo", time.Now())) // names ignore case

	if code, _ := call(t, "POST", srv.URL+"/api/v1/next", tok, `{"repo":"acme/app","agent":"a1"}`); code != http.StatusOK {
		t.Fatalf("own repository: %d", code)
	}
	if code, body := call(t, "POST", srv.URL+"/api/v1/next", tok, `{"repo":"other/x","agent":"a1"}`); code != http.StatusForbidden || !strings.Contains(body, "works only on Acme/App") {
		t.Fatalf("other repository: %d %s", code, body)
	}
	if code, _ := call(t, "POST", srv.URL+"/api/v1/claim", tok, `{"repo":"other/x","agent":"a1","task":"t","paths":["a.go"]}`); code != http.StatusForbidden {
		t.Fatalf("claim elsewhere: %d", code)
	}

	// Another repository's claim can't be renewed, released or listed.
	other, _ := app.Router.Leases.Grant("other/x", "b1", "#1", nil, time.Hour, time.Now())
	for _, op := range []string{"renew", "release"} {
		body, _ := json.Marshal(map[string]string{"lease_id": other.ID})
		if code, _ := call(t, "POST", srv.URL+"/api/v1/"+op, tok, string(body)); code != http.StatusNotFound {
			t.Errorf("%s another repository's claim: %d, want 404", op, code)
		}
	}
	if _, ok := app.Router.Leases.Get(other.ID, time.Now()); !ok {
		t.Fatal("another repository's claim was released")
	}
	code, body := call(t, "GET", srv.URL+"/api/v1/leases", tok, "")
	if code != http.StatusOK || strings.Contains(body, "other/x") {
		t.Fatalf("lease list: %d %s", code, body)
	}
	if code, _ := call(t, "GET", srv.URL+"/api/v1/leases?repo=other/x", tok, ""); code != http.StatusForbidden {
		t.Fatalf("listing another repository: %d", code)
	}

	// Expired, forged and missing tokens.
	old, _, _ := listed(t, app)(app.Tokens.Make("acme/app", "octo", time.Now().Add(-agenttoken.Lifetime-time.Hour)))
	if code, body := call(t, "POST", srv.URL+"/api/v1/next", old, `{"repo":"acme/app","agent":"a1"}`); code != http.StatusUnauthorized || !strings.Contains(body, "expired") {
		t.Fatalf("expired: %d %s", code, body)
	}
	if code, _ := call(t, "POST", srv.URL+"/api/v1/next", tok+"x", `{"repo":"acme/app","agent":"a1"}`); code != http.StatusUnauthorized {
		t.Fatalf("forged: %d", code)
	}
	if code, _ := call(t, "POST", srv.URL+"/api/v1/next", "", `{"repo":"acme/app","agent":"a1"}`); code != http.StatusUnauthorized {
		t.Fatalf("missing: %d", code)
	}
}

func TestSharedTokenStillWorksEverywhere(t *testing.T) {
	t.Parallel()

	app, srv := tokenServer(t)
	app.APIToken = "shared"
	if code, _ := call(t, "POST", srv.URL+"/api/v1/next", "shared", `{"repo":"acme/app","agent":"a1"}`); code != http.StatusOK {
		t.Fatalf("server-wide access key: %d", code)
	}
}

// While the saved access keys are still being read, making one says so in
// plain words, not that the server is full.
func TestMakeTokenPageWhileKeysAreBeingRead(t *testing.T) {
	t.Parallel()

	site, _, app := signinApp(t)
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	withPermission(t, app, "write")
	app.Issued.WaitForSaved()
	c, _ := signIn(t, site, "good")
	req, _ := http.NewRequest(http.MethodPost, site.URL+"/connect/tokens", strings.NewReader(url.Values{"repo": {"acme/app"}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", site.URL)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	body := string(b)
	if !strings.Contains(body, "still reading its saved access keys. Try again in a minute.") || strings.Contains(body, "holds as many access keys") {
		t.Fatalf("%d %s, want the still-reading words", resp.StatusCode, body)
	}
}

func TestMakeTokenPage(t *testing.T) {
	t.Parallel()

	site, _, app := signinApp(t)
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	withPermission(t, app, "write") // making a token needs write access
	c, _ := signIn(t, site, "good")
	post := func(repo string) (*http.Response, string) {
		req, _ := http.NewRequest(http.MethodPost, site.URL+"/connect/tokens", strings.NewReader(url.Values{"repo": {repo}}.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", site.URL)
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var b bytes.Buffer
		b.ReadFrom(resp.Body)
		return resp, b.String()
	}
	get := func(u string) (*http.Response, string) {
		resp, err := c.Get(u)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp, string(b)
	}
	// Making a key answers 303 to the Agents tab; the key is in neither
	// the address nor a cookie.
	resp, body := post("acme/app")
	loc := resp.Header.Get("Location")
	if resp.StatusCode != http.StatusSeeOther || loc != "/r/acme/app/agents" || strings.Contains(body, agenttoken.Prefix) {
		t.Fatalf("own repository: %d Location=%q", resp.StatusCode, loc)
	}
	for _, ck := range resp.Cookies() {
		if strings.Contains(ck.Value, agenttoken.Prefix) {
			t.Fatalf("the key is in cookie %s", ck.Name)
		}
	}
	// The first page after it shows the key once.
	resp, body = get(site.URL + loc)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, agenttoken.Prefix) || resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("first page: %d no-store=%q", resp.StatusCode, resp.Header.Get("Cache-Control"))
	}
	i := strings.Index(body, agenttoken.Prefix)
	tok := body[i : i+strings.IndexAny(body[i:], "<\n ")]
	cl, err := app.Tokens.Check(tok, time.Now())
	if err != nil || cl.Repo != "acme/app" || cl.By != "octo" {
		t.Fatalf("token on the page: %+v %v", cl, err)
	}
	// A reload shows no key and makes none.
	if resp, body := get(site.URL + loc); resp.StatusCode != http.StatusOK || strings.Contains(body, agenttoken.Prefix) {
		t.Fatalf("reload: %d, key shown again: %v", resp.StatusCode, strings.Contains(body, agenttoken.Prefix))
	}
	if n := len(app.Issued.Live(time.Now())); n != 1 {
		t.Fatalf("%d keys after making one and reloading, want 1", n)
	}
	if resp, body := post("other/secret"); resp.StatusCode != http.StatusUnprocessableEntity || strings.Contains(body, agenttoken.Prefix) {
		t.Fatalf("someone else's repository: %d", resp.StatusCode)
	}
	// Cross-site form posts are refused.
	req, _ := http.NewRequest(http.MethodPost, site.URL+"/connect/tokens", strings.NewReader("repo=acme/app"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "https://evil.example")
	if resp, _ := c.Do(req); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-site: %d", resp.StatusCode)
	}
}

// The just-made key is shown only to the browser that made it, only on
// that repository's Agents tab, and only for a few minutes.
func TestNewKeyShownOnceToItsBrowser(t *testing.T) {
	t.Parallel()

	app, srv := tokenServer(t)
	// The server reads the clock from its own goroutines (the host check), so
	// the test's clock is guarded.
	var mu sync.Mutex
	now := time.Now()
	app.Now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		mu.Lock()
		defer mu.Unlock()
		now = now.Add(d)
	}
	makeKey := func() *http.Cookie {
		t.Helper()
		advance(keyAgainWait) // not a double-click
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/connect/tokens", strings.NewReader("repo=acme/app"))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		resp, err := noFollow().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusSeeOther {
			t.Fatalf("make: %d, want 303", resp.StatusCode)
		}
		for _, ck := range resp.Cookies() {
			if ck.Name == newKeyCookie {
				if ck.Path != "/r/acme/app/agents" || !ck.HttpOnly || ck.SameSite != http.SameSiteStrictMode {
					t.Fatalf("cookie: %+v", ck)
				}
				return ck
			}
		}
		t.Fatal("no cookie for the new key")
		return nil
	}
	page := func(path string, ck *http.Cookie) string {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, srv.URL+path, nil)
		if ck != nil {
			req.AddCookie(&http.Cookie{Name: ck.Name, Value: ck.Value})
		}
		resp, err := noFollow().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return string(b)
	}
	ck := makeKey()
	if strings.Contains(page("/r/acme/app/agents", nil), agenttoken.Prefix) {
		t.Fatal("another browser sees the key")
	}
	if strings.Contains(page("/r/acme/other/agents", ck), agenttoken.Prefix) {
		t.Fatal("another repository's page shows the key")
	}
	if !strings.Contains(page("/r/acme/app/agents", ck), agenttoken.Prefix) {
		t.Fatal("the key isn't shown on its page")
	}
	if p := page("/r/acme/app/agents", ck); strings.Contains(p, agenttoken.Prefix) || !strings.Contains(p, "can't be shown any more") {
		t.Fatal("the key is shown twice, or the page doesn't say it's gone")
	}

	// Too late: after the wait, the page shows no key.
	ck = makeKey()
	advance(newKeyWait + time.Minute)
	if strings.Contains(page("/r/acme/app/agents", ck), agenttoken.Prefix) {
		t.Fatal("the key is shown after the wait")
	}
}

// The key is used up only by a GET that loaded the repository: a failed
// GitHub read or a HEAD leaves it waiting; afterwards the page says it's gone.
func TestNewKeyWaitsForAPageThatLoads(t *testing.T) {
	t.Parallel()

	app, site, c, fail := keySite(t)
	id := plantKey(t, app, "octo")
	page := site.URL + "/r/acme/app/agents"

	// Sign-in starts checks behind it that may keep a yes for the page. Let
	// them end, then forget any yes, so the failed read below is the one the
	// page waits for.
	settleBackground(t, app)
	app.accessSeen.mu.Lock()
	for _, el := range app.accessSeen.by {
		el.Value.(*accessEntry).yes = time.Time{}
	}
	app.accessSeen.mu.Unlock()

	fail.Store(true)
	if code, body := keyPage(t, c, http.MethodGet, page, id); code == http.StatusOK || strings.Contains(body, agenttoken.Prefix) {
		t.Fatalf("failed read: %d, key shown %v", code, strings.Contains(body, agenttoken.Prefix))
	}
	fail.Store(false)
	if code, _ := keyPage(t, c, http.MethodHead, page, id); code != http.StatusOK {
		t.Fatalf("HEAD: %d", code)
	}
	if code, body := keyPage(t, c, http.MethodGet, page, id); code != http.StatusOK || !strings.Contains(body, agenttoken.Prefix+"planted") {
		t.Fatalf("the key isn't shown after a failed read and a HEAD: %d", code)
	}
	code, body := keyPage(t, c, http.MethodGet, page, id)
	if code != http.StatusOK || strings.Contains(body, agenttoken.Prefix) {
		t.Fatalf("the key is shown twice: %d", code)
	}
	if !strings.Contains(body, "The key you just made can't be shown any more.") || !strings.Contains(body, "Cancel it below and make a new one.") {
		t.Fatal("the page doesn't say the key can't be shown any more")
	}
	for _, w := range []string{"token", "session"} {
		i := strings.Index(body, "can't be shown any more")
		if i < 0 {
			t.Fatal("the page doesn't say the key can't be shown any more")
		}
		if end := min(i+120, len(body)); strings.Contains(strings.ToLower(body[i:end]), w) {
			t.Fatalf("the notice says %q", w)
		}
	}
}

// Another signed-in person holding the same cookie doesn't see the key,
// nor use it up.
func TestNewKeyOnlyForItsMaker(t *testing.T) {
	t.Parallel()

	app, site, c, _ := keySite(t)
	id := plantKey(t, app, "someone-else")
	code, body := keyPage(t, c, http.MethodGet, site.URL+"/r/acme/app/agents", id)
	if code != http.StatusOK || strings.Contains(body, agenttoken.Prefix) {
		t.Fatalf("another person sees the key: %d", code)
	}
	if strings.Contains(body, "can't be shown any more") {
		t.Fatal("another person is told about the key")
	}
	app.newKeyMu.Lock()
	_, ok := app.newKeys[id]
	app.newKeyMu.Unlock()
	if !ok {
		t.Fatal("another person used up the key")
	}
}

// A cookie with no key waiting (restart, another copy, too late) gets the
// notice, not an empty page.
func TestNewKeyGoneNotice(t *testing.T) {
	t.Parallel()

	_, site, c, _ := keySite(t)
	_, body := keyPage(t, c, http.MethodGet, site.URL+"/r/acme/app/agents", "unknown")
	if strings.Contains(body, agenttoken.Prefix) || !strings.Contains(body, "can't be shown any more") {
		t.Fatal("no notice for a key that isn't waiting")
	}
	_, body = keyPage(t, c, http.MethodGet, site.URL+"/r/acme/app/agents", "")
	if strings.Contains(body, "can't be shown any more") {
		t.Fatal("notice without a key cookie")
	}
}

// At most maxNewKeys keys wait to be shown; the oldest goes first.
func TestNewKeysBounded(t *testing.T) {
	t.Parallel()

	app, _ := tokenServer(t)
	now := time.Now()
	app.Now = func() time.Time { return now }
	r := httptest.NewRequest(http.MethodPost, "/connect/tokens", nil)
	for i := range maxNewKeys + 5 {
		now = now.Add(time.Millisecond)
		app.keepNewKey(httptest.NewRecorder(), r, newKey{Token: fmt.Sprint("k", i), Repo: "acme/app"})
	}
	if n := len(app.newKeys); n != maxNewKeys {
		t.Fatalf("%d keys waiting, want %d", n, maxNewKeys)
	}
	for _, k := range app.newKeys {
		if k.Token == "k0" {
			t.Fatal("the oldest key wasn't dropped")
		}
	}
}

func TestTokenStopsWhenTheAppIsRemoved(t *testing.T) {
	t.Parallel()

	app, srv := tokenServer(t)
	key := testAppKey(t)
	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound) // not installed anywhere
	}))
	defer gh.Close()
	app.App = ghapp.New(1, key, gh.URL)
	app.App.HTTP = githubtest.HTTP(gh)
	tok, _, _ := listed(t, app)(app.Tokens.Make("acme/app", "octo", time.Now()))
	if code, body := call(t, "POST", srv.URL+"/api/v1/next", tok, `{"repo":"acme/app","agent":"a1"}`); code != http.StatusForbidden || !strings.Contains(body, "no longer installed") {
		t.Fatalf("after uninstall: %d %s", code, body)
	}
}

func TestTokenRefusedWhenGitHubIsDown(t *testing.T) {
	t.Parallel()

	app, srv := tokenServer(t)
	key := testAppKey(t)
	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "down", http.StatusBadGateway)
	}))
	defer gh.Close()
	app.App = ghapp.New(1, key, gh.URL)
	app.App.HTTP = githubtest.HTTP(gh)
	tok, _, _ := listed(t, app)(app.Tokens.Make("acme/app", "octo", time.Now()))
	if code, _ := call(t, "POST", srv.URL+"/api/v1/next", tok, `{"repo":"acme/app","agent":"a1"}`); code != http.StatusBadGateway {
		t.Fatalf("GitHub down: %d, want 502 (refused, not allowed)", code)
	}
}
