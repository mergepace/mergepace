package web

import (
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
)

// #2980: Make the key, Cancel this key and Cancel every key here answer an
// htmx press with the "Access keys" block only. A new key is in that
// answer once and nowhere else: no cookie, no later page shows it.
func TestKeysOverHTMX(t *testing.T) {
	t.Parallel()

	app, srv := tokenServer(t)
	clock := &firstClock{}
	app.Now = clock.now
	_, team := getTeam(t, http.DefaultClient, srv.URL+"/r/acme/app/agents")
	page := []byte(team)
	// The /cli/setup form answers in place (#setup-lines); without script it goes to that page.
	for _, w := range []string{`hx-post="/connect/tokens" hx-target="#keys-card"`, `id="keys-card"`, `action="/cli/setup" hx-post="/cli/setup" hx-target="#setup-lines"`} {
		if !strings.Contains(string(page), w) {
			t.Errorf("the Agents page lacks %q", w)
		}
	}
	once := regexp.MustCompile(`name="once" value="([0-9a-f]{32})"`).FindSubmatch(page)
	if once == nil {
		t.Fatal("no form ID on Make the key")
	}

	// Make the key: the block, with the key once.
	form := url.Values{"repo": {"acme/app"}, "name": {"laptop-1"}, "once": {string(once[1])}}
	resp, body := keyHXPost(t, http.DefaultClient, srv.URL+"/connect/tokens", "", form)
	keysBlock(t, resp, body)
	if n := strings.Count(body, agenttoken.Prefix); n != 1 {
		t.Fatalf("the key is in the answer %d times, want once", n)
	}
	i := strings.Index(body, agenttoken.Prefix)
	tok := body[i : i+strings.IndexAny(body[i:], "<\n ")]
	if cl, err := app.Tokens.Check(tok, clock.now()); err != nil || cl.Repo != "acme/app" {
		t.Fatalf("token in the answer: %+v %v", cl, err)
	}
	if !strings.Contains(body, "Shown once: copy it now.") || !strings.Contains(body, `action="/connect/tokens/cancel"`) {
		t.Fatal("the block doesn't say the key is shown once, or doesn't list it")
	}
	for _, ck := range resp.Cookies() {
		if ck.Name == newKeyCookie || strings.Contains(ck.Value, agenttoken.Prefix) {
			t.Fatalf("cookie %s set for a key shown in the answer", ck.Name)
		}
	}
	if resp.Header.Get("Location") != "" {
		t.Fatalf("redirected to %s", resp.Header.Get("Location"))
	}
	// The same form again (a second press): no second key, not shown again.
	resp, body = keyHXPost(t, http.DefaultClient, srv.URL+"/connect/tokens", "", form)
	keysBlock(t, resp, body)
	if strings.Contains(body, agenttoken.Prefix) || !strings.Contains(body, keyAgainMsg) {
		t.Fatalf("second press: key shown %v, %.300s", strings.Contains(body, agenttoken.Prefix), body)
	}
	if n := len(app.Issued.Live(clock.now())); n != 1 {
		t.Fatalf("%d keys after pressing twice, want 1", n)
	}
	// No later page shows it.
	resp, err := http.Get(srv.URL + "/r/acme/app/agents?open=keys")
	if err != nil {
		t.Fatal(err)
	}
	page, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if strings.Contains(string(page), agenttoken.Prefix) {
		t.Fatal("the page shows the key again")
	}

	// A name that can't be kept: the block says so, 200.
	app.WaitTeamReads() // the page's background read uses the clock below
	clock.add(keyAgainWait)
	resp, body = keyHXPost(t, http.DefaultClient, srv.URL+"/connect/tokens", "", url.Values{"repo": {"acme/app"}, "name": {strings.Repeat("x", 61)}})
	keysBlock(t, resp, body)
	if !strings.Contains(body, `<p class="error" role="alert">`+keyNameMsg) || strings.Contains(body, agenttoken.Prefix) {
		t.Fatalf("bad name: %.400s", body)
	}

	// Cancel this key: the block, with the notice and the key gone.
	nonce := app.Issued.Live(clock.now())[0].Nonce
	resp, body = keyHXPost(t, http.DefaultClient, srv.URL+"/connect/tokens/cancel", "", url.Values{"token": {nonce}, "repo": {"acme/app"}})
	keysBlock(t, resp, body)
	if !strings.Contains(body, "is cancelled") || strings.Contains(body, `action="/connect/tokens/cancel"`) {
		t.Fatalf("cancel: %.400s", body)
	}
	if code, _ := call(t, "POST", srv.URL+"/api/v1/next", tok, `{"repo":"acme/app","agent":"a1"}`); code != http.StatusUnauthorized {
		t.Fatalf("cancelled key: %d, want 401", code)
	}
	// Already cancelled: the problem, above the page's keys.
	resp, body = keyHXPost(t, http.DefaultClient, srv.URL+"/connect/tokens/cancel", "", url.Values{"token": {nonce}, "repo": {"acme/app"}})
	keysBlock(t, resp, body)
	if !strings.Contains(body, "already cancelled") || !strings.Contains(body, `action="/connect/tokens"`) {
		t.Fatalf("cancel again: %.400s", body)
	}

	// Cancel every key here: the block, with how many.
	for i := 0; i < 2; i++ {
		_, c, _ := app.Tokens.Make("acme/app", "", clock.now())
		if err := app.Issued.Add(c, clock.now()); err != nil {
			t.Fatal(err)
		}
	}
	resp, body = keyHXPost(t, http.DefaultClient, srv.URL+"/r/acme/app/agents/keys/cancel-all", "", nil)
	keysBlock(t, resp, body)
	if !strings.Contains(body, "2 access keys for acme/app cancelled") || strings.Contains(body, `action="/connect/tokens/cancel"`) {
		t.Fatalf("cancel all: %.400s", body)
	}
	if n := len(app.Issued.Live(clock.now())); n != 0 {
		t.Fatalf("%d keys left after cancelling every key", n)
	}
	// A form from another site is still refused.
	if resp, _ := keyHXPost(t, http.DefaultClient, srv.URL+"/connect/tokens", "https://evil.example", url.Values{"repo": {"acme/app"}}); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-site: %d, want 403", resp.StatusCode)
	}
}

// #2980, signed in: over htmx, a repository the person can't see gets the
// problem alone, no keys and no form; a key of a repository they can't see
// can't be cancelled, and no other repository's keys are shown for it;
// cancelling every key still needs write access.
func TestKeysOverHTMXRefusals(t *testing.T) {
	t.Parallel()

	site, app, h, c := signedInMergeSite(t) // octo
	clock := &firstClock{}
	app.Now = clock.now
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	setPerm := func(perm string) { h.mu.Lock(); h.octo = perm; h.mu.Unlock() }
	setPerm("read")

	resp, body := keyHXPost(t, c, site.URL+"/connect/tokens", site.URL, url.Values{"repo": {"other/secret"}})
	keysBlock(t, resp, body)
	if !strings.Contains(body, "open this repository on GitHub, or the Mergepace app") || strings.Contains(body, `id="new-key"`) || strings.Contains(body, agenttoken.Prefix) {
		t.Fatalf("someone else's repository: %.400s", body)
	}
	if n := len(app.Issued.Live(time.Now())); n != 0 {
		t.Fatalf("%d keys made", n)
	}

	now := time.Now()
	_, kc, _ := app.Tokens.Make("acme/app", "someone", now)
	if err := app.Issued.Add(kc, now); err != nil {
		t.Fatal(err)
	}
	// Read access: neither one key (made by someone else) nor every key.
	resp, body = keyHXPost(t, c, site.URL+"/connect/tokens/cancel", site.URL, url.Values{"token": {kc.Nonce}, "repo": {"acme/app"}})
	keysBlock(t, resp, body)
	if !strings.Contains(body, `class="error"`) || strings.Contains(body, "is cancelled") {
		t.Fatalf("cancel by a reader: %.400s", body)
	}
	resp, body = keyHXPost(t, c, site.URL+"/r/acme/app/agents/keys/cancel-all", site.URL, nil)
	keysBlock(t, resp, body)
	if !strings.Contains(body, "Only people with write access to acme/app") {
		t.Fatalf("cancel all by a reader: %.400s", body)
	}
	if got, _ := app.Issued.Get(kc.Nonce); !got.Cancelled.IsZero() {
		t.Fatal("cancelled by someone who can only read")
	}
	// A form naming a repository they can't see shows nothing of it.
	resp, body = keyHXPost(t, c, site.URL+"/connect/tokens/cancel", site.URL, url.Values{"token": {"no-such-key"}, "repo": {"other/secret"}})
	keysBlock(t, resp, body)
	if !strings.Contains(body, "already cancelled") || strings.Contains(body, "other/secret") {
		t.Fatalf("unknown key, unseen repository: %.400s", body)
	}
}
