package web

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/approvals"
	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/settings"
)

// #388: a token stops working once its maker loses write access, works
// again once it's back, and uses the last answer for up to an hour while
// GitHub can't answer.
func TestTokenStopsWhenMakerLosesWrite(t *testing.T) {
	t.Parallel()

	srv, app, h, _ := signedInMergeSite(t)
	app.AgentClaimed = func(context.Context, string, string) (bool, error) { return false, nil }
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	now := time.Now()
	app.Now = func() time.Time { return now }
	tok, _, _ := listed(t, app)(app.Tokens.MakeBy("acme/app", "rev", 5, now))
	call := func() (int, map[string]any) {
		return post(t, srv.URL+"/api/v1/can-merge", tok, `{"repo":"acme/app","pr":42}`)
	}
	set := func(f func()) { h.mu.Lock(); f(); h.mu.Unlock(); forgetPerms(app) }

	set(func() { h.perm = "read" })
	if code, out := call(); code != http.StatusForbidden || !strings.Contains(out["error"].(string), "Stopped: rev made this access key and no longer has write access to acme/app") {
		t.Fatalf("maker without write: %d %v", code, out)
	}
	set(func() { h.perm = "write" })
	if code, out := call(); code != http.StatusOK {
		t.Fatalf("maker with write again: %d %v", code, out)
	}

	// GitHub can't answer: a write uses only the cached answer (up to
	// permTTL old), then is refused (#1677); a read uses the kept answer
	// for up to an hour.
	h.mu.Lock()
	h.badPerm = "rev"
	h.mu.Unlock()
	now = now.Add(permTTL - time.Minute)
	if code, out := call(); code != http.StatusOK {
		t.Fatalf("outage, cached answer: %d %v", code, out)
	}
	now = now.Add(30 * time.Minute)
	makerOutageCalls(t, srv.URL, tok, true)
	now = now.Add(31 * time.Minute)
	makerOutageCalls(t, srv.URL, tok, false)
}

// makerOutageCalls checks a key while GitHub can't answer about its
// maker and the cached answer has expired (#1677): a write (POST) is
// refused with what to do next; a read (GET, and POST /api/v1/can-merge,
// which only reads) works while readOK.
func makerOutageCalls(t *testing.T, url, tok string, readOK bool) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, url+"/api/v1/renew", strings.NewReader(`{"lease_id":"l-none"}`))
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Retry-After") != "60" || !strings.Contains(string(b), "Try again in a minute") {
		t.Fatalf("outage, write: %d %q %s", resp.StatusCode, resp.Header.Get("Retry-After"), b)
	}
	for _, c := range []struct{ method, path, body string }{
		{http.MethodGet, "/api/v1/leases?repo=acme/app", ""},
		{http.MethodPost, "/api/v1/can-merge", `{"repo":"acme/app","pr":42}`},
	} {
		code, body := call(t, c.method, url+c.path, tok, c.body)
		refused := code == http.StatusServiceUnavailable && strings.Contains(body, "Couldn't check with GitHub")
		if readOK && code != http.StatusOK || !readOK && !refused {
			t.Fatalf("outage, read %s %s (want it to work: %v): %d %s", c.method, c.path, readOK, code, body)
		}
	}
}

// #388: an approval made through a key stops counting at merge time once
// its maker loses write access.
func TestApprovalStopsCountingWhenMakerLosesWrite(t *testing.T) {
	t.Parallel()

	srv, app, h, _ := signedInMergeSite(t)
	app.AgentClaimed = func(context.Context, string, string) (bool, error) { return false, nil }
	app.KeyClaimed = func(context.Context, string, string) (bool, error) { return false, nil }
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	tok, c, _ := app.Tokens.MakeBy("acme/app", "rev", 5, time.Now())
	if err := app.Issued.Add(c, time.Now()); err != nil {
		t.Fatal(err)
	}
	p := mergerule.Policy{Default: mergerule.Outcome{Kind: mergerule.ReviewerAgent}}
	st := settings.From("acme/app", app.Settings.Base)
	st.Merge, st.UpdatedAt = &p, time.Now()
	if err := app.Settings.Set(st); err != nil {
		t.Fatal(err)
	}
	if code, out := post(t, srv.URL+"/api/v1/approve", tok, `{"repo":"acme/app","pr":42,"agent":"reviewer","head":"abc123"}`); code != http.StatusOK {
		t.Fatalf("approving: %d %v", code, out)
	}
	ask := func() map[string]any { app.forgetPR("acme/app", 42); _, out := canMerge(t, srv.URL, 42); return out }
	if out := ask(); out["allowed"] != true {
		t.Fatalf("after rev approved: %v", out)
	}
	h.mu.Lock()
	h.perm = "read"
	h.mu.Unlock()
	forgetPerms(app)
	if out := ask(); out["allowed"] != false {
		t.Fatalf("rev lost write, approval still counts: %v", out)
	}
	// An approval with no maker ID whose token record is gone can't be
	// checked, so it doesn't count either (docs/design/access).
	h.mu.Lock()
	h.perm = "write"
	h.mu.Unlock()
	forgetPerms(app)
	list := app.Approvals.For("acme/app", 42, "abc123")
	for i := range list {
		list[i].MakerID, list[i].TokenNonce = 0, "gone"
	}
	app.Approvals = &approvals.Store{}
	app.Approvals.Restore(list)
	if out := ask(); out["allowed"] != false {
		t.Fatalf("approval with an unknown maker counts: %v", out)
	}
}

// #388 / docs/design/access: a token made before the maker's account ID
// was stored (ID 0) is not exempt: its maker is checked by login.
func TestOldTokenIsCheckedByLogin(t *testing.T) {
	t.Parallel()

	srv, app, h, _ := signedInMergeSite(t)
	app.AgentClaimed = func(context.Context, string, string) (bool, error) { return false, nil }
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	tok, _, _ := listed(t, app)(app.Tokens.MakeBy("acme/app", "rev", 0, time.Now()))
	call := func() int {
		code, _ := post(t, srv.URL+"/api/v1/can-merge", tok, `{"repo":"acme/app","pr":42}`)
		return code
	}
	set := func(p string) { h.mu.Lock(); h.perm = p; h.mu.Unlock(); forgetPerms(app) }
	set("read")
	if code := call(); code != http.StatusForbidden {
		t.Fatalf("old token, maker without write: %d", code)
	}
	set("write")
	if code := call(); code != http.StatusOK {
		t.Fatalf("old token, maker with write: %d", code)
	}
}

// #388: the Agents tab says a token is stopped once its maker lost write.
func TestTokenStoppedLine(t *testing.T) {
	t.Parallel()

	_, app, h, _ := signedInMergeSite(t)
	tok := agenttoken.Issued{Repo: "acme/app", By: "rev"}
	set := func(p string) { h.mu.Lock(); h.perm = p; h.mu.Unlock(); forgetPerms(app) }
	set("write")
	if got := app.tokenStopped(context.Background(), tok); got != "" {
		t.Fatalf("rev has write: %q", got)
	}
	set("read")
	if got := app.tokenStopped(context.Background(), tok); !strings.Contains(got, "Stopped: rev no longer has write access") {
		t.Fatalf("rev lost write: %q", got)
	}
	// With sign-in on, a key with no maker was made before sign-in (#1630).
	if got := app.tokenStopped(context.Background(), agenttoken.Issued{Repo: "acme/app"}); got != "Made before sign-in: make a new one." {
		t.Fatalf("no maker: %q", got)
	}
}

// A by-login answer (old key) and a sign-in's answer never share a cache
// entry: a session with no account ID must not read the old key's "write".
func TestByLoginAnswerIsKeptApart(t *testing.T) {
	t.Parallel()

	_, app, h, _ := signedInMergeSite(t)
	h.mu.Lock()
	h.perm = "write"
	h.mu.Unlock()
	forgetPerms(app)
	ctx := context.Background()
	if ok, err := app.makerCanWrite(ctx, "rev", 0, "acme/app"); err != nil || !ok {
		t.Fatalf("old key by login: %v, %v", ok, err)
	}
	if p, err := app.permission(ctx, "rev", 0, "acme/app", false); err != nil || p != "none" {
		t.Fatalf("a sign-in with no account ID read %q, %v; want none", p, err)
	}
	// And the other way: the sign-in's "none" doesn't refuse the old key.
	if ok, err := app.makerCanWrite(ctx, "rev", 0, "acme/app"); err != nil || !ok {
		t.Fatalf("old key after the sign-in's answer: %v, %v", ok, err)
	}
}

// #388 / docs/design/access: a repository-owned key keeps working for 7
// days after its maker loses admin, then stops; admin again resets it.
// Its approvals stop at once when the maker loses write.
func TestRepositoryOwnedKey(t *testing.T) {
	t.Parallel()

	srv, app, h, _ := signedInMergeSite(t)
	app.AgentClaimed = func(context.Context, string, string) (bool, error) { return false, nil }
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	now := time.Now()
	app.Now = func() time.Time { return now }
	tok, cl, _ := app.Tokens.MakeOwned("acme/app", "rev", 5, now)
	if err := app.Issued.Add(cl, now); err != nil {
		t.Fatal(err)
	}
	call := func() (int, map[string]any) {
		return post(t, srv.URL+"/api/v1/can-merge", tok, `{"repo":"acme/app","pr":42}`)
	}
	set := func(p string) { h.mu.Lock(); h.perm = p; h.mu.Unlock(); forgetPerms(app) }

	set("admin")
	if code, out := call(); code != http.StatusOK {
		t.Fatalf("maker is admin: %d %v", code, out)
	}
	// Loses admin and write: the key still works within the grace...
	set("read")
	if code, out := call(); code != http.StatusOK {
		t.Fatalf("within the grace: %d %v", code, out)
	}
	// ...but can't approve.
	if code, _ := post(t, srv.URL+"/api/v1/approve", tok, `{"repo":"acme/app","pr":42,"agent":"reviewer","head":"abc123"}`); code == http.StatusOK {
		t.Fatal("approved through a repository-owned key whose maker has no write")
	}
	if got, _ := app.Issued.Get(cl.Nonce); got.LostAdmin.IsZero() {
		t.Fatal("loss of admin not recorded")
	}
	now = now.Add(agenttoken.OwnedGrace - time.Minute)
	forgetPerms(app)
	if code, _ := call(); code != http.StatusOK {
		t.Fatalf("just before the grace ends: %d", code)
	}
	now = now.Add(2 * time.Minute)
	forgetPerms(app)
	if code, out := call(); code != http.StatusForbidden || !strings.Contains(out["error"].(string), "hasn't had admin access") {
		t.Fatalf("after the grace: %d %v", code, out)
	}
	// Admin again: works, and the clock starts over.
	set("admin")
	if code, _ := call(); code != http.StatusOK {
		t.Fatalf("admin again: %d", code)
	}
	if got, _ := app.Issued.Get(cl.Nonce); !got.LostAdmin.IsZero() {
		t.Fatal("regaining admin didn't reset the grace")
	}
	// GitHub can't answer: writes are refused once the cached answer has
	// expired (#1677); reads use the kept answer for up to an hour.
	h.mu.Lock()
	h.badPerm = "rev"
	h.mu.Unlock()
	now = now.Add(30 * time.Minute)
	makerOutageCalls(t, srv.URL, tok, true)
	now = now.Add(31 * time.Minute)
	makerOutageCalls(t, srv.URL, tok, false)
	h.mu.Lock()
	h.badPerm = ""
	h.mu.Unlock()
	// An owned key that isn't in the token list is refused, as every key
	// Mergepace has no record of is.
	other, _, _ := app.Tokens.MakeOwned("acme/app", "rev", 5, now)
	set("write")
	if code, body := post(t, srv.URL+"/api/v1/can-merge", other, `{"repo":"acme/app","pr":42}`); code != http.StatusUnauthorized || !strings.Contains(fmt.Sprint(body["error"]), "Agents tab") {
		t.Fatalf("unlisted owned key: %d %s", code, body)
	}
}

// The sweep starts an unused owned key's grace (#388 review).
func TestSweepStartsGraceOfUnusedOwnedKey(t *testing.T) {
	t.Parallel()

	_, app, h, _ := signedInMergeSite(t)
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	now := time.Now()
	app.Now = func() time.Time { return now }
	_, owned, _ := listed(t, app)(app.Tokens.MakeOwned("acme/app", "rev", 5, now))
	_, plain, _ := listed(t, app)(app.Tokens.MakeBy("acme/app", "rev", 5, now))
	for _, c := range []agenttoken.Claims{owned, plain} {
		if err := app.Issued.Add(c, now); err != nil {
			t.Fatal(err)
		}
	}
	set := func(p string) { h.mu.Lock(); h.perm = p; h.mu.Unlock(); forgetPerms(app) }
	set("admin")
	app.sweepOwnedKeys(context.Background())
	if got, _ := app.Issued.Get(owned.Nonce); !got.LostAdmin.IsZero() {
		t.Fatal("grace started while the maker is admin")
	}
	set("write")
	app.sweepOwnedKeys(context.Background())
	if got, _ := app.Issued.Get(owned.Nonce); !got.LostAdmin.Equal(now) {
		t.Fatalf("sweep didn't start the grace: %+v", got)
	}
	if got, _ := app.Issued.Get(plain.Nonce); !got.LostAdmin.IsZero() {
		t.Fatal("sweep touched a key that isn't repository-owned")
	}
	// A later sweep keeps the first time.
	now = now.Add(time.Hour)
	app.sweepOwnedKeys(context.Background())
	if got, _ := app.Issued.Get(owned.Nonce); !got.LostAdmin.Equal(now.Add(-time.Hour)) {
		t.Fatalf("a later sweep moved the start: %+v", got)
	}
}

// Every owned key is swept, not only the newest ones (#479 review).
func TestSweepChecksEveryOwnedKey(t *testing.T) {
	t.Parallel()

	_, app, h, _ := signedInMergeSite(t)
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	now := time.Now()
	app.Now = func() time.Time { return now }
	var nonces []string
	for i := 0; i < 600; i++ {
		repo := fmt.Sprintf("acme/app%d", i%4) // at most 200 per repository
		if i%4 == 0 {
			repo = "acme/app"
		}
		_, c, _ := app.Tokens.MakeOwned(repo, "rev", 5, now.Add(time.Duration(i)*time.Second))
		if err := app.Issued.Add(c, now); err != nil {
			t.Fatal(err)
		}
		if repo == "acme/app" {
			nonces = append(nonces, c.Nonce)
		}
	}
	h.mu.Lock()
	h.perm = "write"
	h.mu.Unlock()
	forgetPerms(app)
	app.sweepOwnedKeys(context.Background())
	for _, n := range nonces {
		if got, _ := app.Issued.Get(n); got.LostAdmin.IsZero() {
			t.Fatal("an owned key was left out of the sweep")
		}
	}
}

// #1630: with sign-in on, the Agents tab marks a key with no maker; a CI
// job's start key isn't marked, and with sign-in off nothing is.
func TestTokenStoppedMadeBeforeSignIn(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	off := &Server{}
	on := &Server{Auth: &auth.Sessions{}}
	nobody := agenttoken.Issued{Repo: "acme/app"}
	ci := agenttoken.Issued{Repo: "acme/app", Kind: agenttoken.KindStart, Parent: agenttoken.CIParentPrefix + "l-ci1"}
	if got := off.tokenStopped(ctx, nobody); got != "" {
		t.Fatalf("sign-in off: %q", got)
	}
	if got := on.tokenStopped(ctx, nobody); got != "Made before sign-in: make a new one." {
		t.Fatalf("sign-in on: %q", got)
	}
	if got := on.tokenStopped(ctx, ci); got != "" {
		t.Fatalf("CI start key: %q", got)
	}
}

// #3694: no owned key sweep runs at start. The first comes after the
// random wait (below every), then one each every.
func TestSweepOwnedKeysWaitsBeforeFirstSweep(t *testing.T) {
	t.Parallel()

	_, app, h, _ := signedInMergeSite(t)
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	now := time.Now()
	app.Now = func() time.Time { return now }
	_, owned, _ := listed(t, app)(app.Tokens.MakeOwned("acme/app", "rev", 5, now))
	if err := app.Issued.Add(owned, now); err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	h.perm = "write"
	h.mu.Unlock()
	forgetPerms(app)

	const every = time.Hour
	var waits []time.Duration
	started := func() bool {
		got, _ := app.Issued.Get(owned.Nonce)
		return !got.LostAdmin.IsZero()
	}
	wait := func(d time.Duration) bool {
		waits = append(waits, d)
		switch len(waits) {
		case 1:
			if started() {
				t.Error("a sweep ran before the first wait")
			}
		case 2:
			if !started() {
				t.Error("no sweep ran after the first wait")
			}
		}
		return len(waits) < 4
	}
	jitter := func(max time.Duration) time.Duration {
		if max != every {
			t.Errorf("jitter asked below %v, want %v", max, every)
		}
		return 17 * time.Minute
	}
	app.sweepOwnedKeysEvery(context.Background(), every, wait, jitter)
	want := []time.Duration{17 * time.Minute, every, every, every}
	if fmt.Sprint(waits) != fmt.Sprint(want) {
		t.Fatalf("waits = %v, want %v", waits, want)
	}
}

// Stopping during the first wait runs no sweep.
func TestSweepOwnedKeysStopsDuringFirstWait(t *testing.T) {
	t.Parallel()

	_, app, h, _ := signedInMergeSite(t)
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	now := time.Now()
	_, owned, _ := listed(t, app)(app.Tokens.MakeOwned("acme/app", "rev", 5, now))
	if err := app.Issued.Add(owned, now); err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	h.perm = "write"
	h.mu.Unlock()
	forgetPerms(app)
	app.sweepOwnedKeysEvery(context.Background(), time.Hour, func(time.Duration) bool { return false }, func(d time.Duration) time.Duration { return d / 2 })
	if got, _ := app.Issued.Get(owned.Nonce); !got.LostAdmin.IsZero() {
		t.Fatal("a sweep ran although the copy stopped before the first one")
	}
}
