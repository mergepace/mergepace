package web

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/oauth"
	"github.com/mergepace/mergepace/internal/route"
)

// withAccounts answers GitHub's permission question on acme/app for each
// login in accounts (its permission and account ID), and passes everything
// else on to app's GitHub.
func withAccounts(t *testing.T, app *Server, accounts map[string]struct {
	perm string
	id   int64
}) {
	t.Helper()
	base, err := url.Parse(app.GitHub.BaseURL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(base)
	proxy.Transport = app.GitHub.HTTP.Transport
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if login, ok := strings.CutPrefix(r.URL.Path, "/repos/acme/app/collaborators/"); ok {
			login = strings.TrimSuffix(login, "/permission")
			if a, ok := accounts[login]; ok {
				b, _ := json.Marshal(map[string]any{"permission": a.perm, "user": map[string]any{"id": a.id}})
				w.Write(b)
				return
			}
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	app.GitHub = &github.Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv), RepoToken: app.GitHub.RepoToken}
}

// #390: a connector claim belongs to the account that made it, not to the
// login in front of its agent name. A renamed login keeps renewing and
// releasing it; whoever takes over the old login doesn't get it. A claim
// saved before holders were kept still compares logins.
func TestConnectorClaimsFollowTheAccount(t *testing.T) {
	t.Parallel()

	const missing = "No active claim with that ID"
	op := func(app *Server, who *oauth.User, id string, release bool) (any, error) {
		ctx := mcpHolder(context.WithValue(context.Background(), mcpUserKey{}, who))
		return app.mcpLeaseOp(ctx, json.RawMessage(`{"lease_id":"`+id+`"}`), release)
	}
	setup := func(t *testing.T) *Server {
		_, app := connectorApp(t, "write")
		// octo (account 1) renamed itself octocat; account 2 took the
		// login octo. Both can write to acme/app.
		withAccounts(t, app, map[string]struct {
			perm string
			id   int64
		}{"octocat": {"write", 1}, "octo": {"write", 2}})
		return app
	}
	renamed := &oauth.User{Login: "octocat", ID: 1}
	taker := &oauth.User{Login: "octo", ID: 2}

	t.Run("a renamed login keeps its claim", func(t *testing.T) {
		app := setup(t)
		l, _ := app.Router.Leases.GrantBy("acme/app", "octo/b1", lease.AccountHolder(1), "#6", nil, time.Minute, time.Now())
		if out, err := op(app, renamed, l.ID, false); err != nil || !out.(lease.Lease).Expires.After(l.Expires) {
			t.Fatalf("renew after the rename: %v %v", out, err)
		}
		if _, err := op(app, renamed, l.ID, true); err != nil {
			t.Fatalf("release after the rename: %v", err)
		}
		if _, ok := app.Router.Leases.Get(l.ID, time.Now()); ok {
			t.Fatal("the claim wasn't released")
		}
	})

	t.Run("someone who takes over the login doesn't get it", func(t *testing.T) {
		app := setup(t)
		l, _ := app.Router.Leases.GrantBy("acme/app", "octo/b1", lease.AccountHolder(1), "#6", nil, time.Hour, time.Now())
		for _, release := range []bool{false, true} {
			if _, err := op(app, taker, l.ID, release); err == nil || !strings.Contains(err.Error(), missing) {
				t.Fatalf("the login's new owner (release %v): %v, want %q", release, err, missing)
			}
		}
		if got, ok := app.Router.Leases.Get(l.ID, time.Now()); !ok || !got.Expires.Equal(l.Expires) {
			t.Fatal("the claim was changed")
		}
	})

	t.Run("a claim without a holder compares logins", func(t *testing.T) {
		app := setup(t)
		l, _ := app.Router.Leases.Grant("acme/app", "octo/b1", "#6", nil, time.Hour, time.Now())
		if _, err := op(app, renamed, l.ID, false); err == nil || !strings.Contains(err.Error(), missing) {
			t.Fatalf("another login on an old claim: %v, want %q", err, missing)
		}
		if _, err := op(app, taker, l.ID, true); err != nil {
			t.Fatalf("the same login on an old claim: %v", err)
		}
	})
}

// #390: a token's maker is its maker's account ID. The signed-in person
// (octo, account 1) cancels a token they made under an older login, and
// can't cancel one made by the account that had the login octo before.
func TestCancelTokenByAccountID(t *testing.T) {
	t.Parallel()

	site, _, app := signinApp(t)
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	withPermission(t, app, "write") // neither maker nor admin on its own
	c, _ := signIn(t, site, "good") // octo, account 1
	now := time.Now()
	_, renamed, _ := listed(t, app)(app.Tokens.MakeBy("acme/app", "oldocto", 1, now))
	_, taken, _ := listed(t, app)(app.Tokens.MakeBy("acme/app", "octo", 999, now))
	for _, cl := range []agenttoken.Claims{renamed, taken} {
		if err := app.Issued.Add(cl, now); err != nil {
			t.Fatal(err)
		}
	}
	resp, err := c.Get(site.URL + "/r/acme/app/agents?open=keys")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if page := string(b); !strings.Contains(page, renamed.Nonce) || strings.Contains(page, taken.Nonce) {
		t.Fatal("want Cancel on the token octo's account made only")
	}
	cancel := func(nonce string) int {
		code, _ := tokenForm(t, c, site.URL+"/connect/tokens/cancel", site.URL, url.Values{"token": {nonce}})
		return code
	}
	if code := cancel(taken.Nonce); code != http.StatusForbidden {
		t.Fatalf("a token of the login's former owner: %d, want 403", code)
	}
	if code := cancel(renamed.Nonce); code != http.StatusOK {
		t.Fatalf("own token made under an older login: %d, want 200", code)
	}
	if got, _ := app.Issued.Get(renamed.Nonce); got.Cancelled.IsZero() || got.CancelledBy != "octo" || got.CancelledByID != 1 {
		t.Fatalf("cancelled token: %+v, want cancelled by octo (1)", got)
	}
	if got, _ := app.Issued.Get(taken.Nonce); !got.Cancelled.IsZero() {
		t.Fatal("the former owner's token was cancelled")
	}
}

// The key just made is shown only to the account that made it.
func TestNewKeyMadeBy(t *testing.T) {
	t.Parallel()

	k := newKey{User: "octo", UserID: 1}
	for _, c := range []struct {
		login string
		id    int64
		want  bool
	}{{"octo", 1, true}, {"octocat", 1, true}, {"octo", 2, false}, {"octocat", 0, false}, {"octo", 0, false}} {
		if got := k.madeBy(c.login, c.id); got != c.want {
			t.Errorf("madeBy(%q, %d) = %v, want %v", c.login, c.id, got, c.want)
		}
	}
	if !(newKey{}).madeBy("", 0) || (newKey{}).madeBy("octo", 1) {
		t.Error("without sign-in, only no one matches")
	}
}

// #390: renewing a connector claim ties the claim's start to the caller
// (its call-in, and the login usage reports are taken from) only when the
// claim is the caller's own account's. The renamed account's renew counts;
// the new owner of the old login, acting as an admin on the claim, renews
// it but doesn't tie the start to themselves.
func TestRenewCallInFollowsTheAccount(t *testing.T) {
	t.Parallel()

	_, app := connectorApp(t, "write")
	withAccounts(t, app, map[string]struct {
		perm string
		id   int64
	}{"octocat": {"write", 1}, "octo": {"admin", 2}})
	db := &fakeLaunchers{saved: map[string]launcher.Launcher{}}
	app.Launch.Store = db
	now := time.Now()
	db.starts = []launcher.Start{
		sentStart("acme/app", "s-aaaa111111", "l-1", now.Add(-time.Minute)),
		sentStart("acme/app", "s-bbbb222222", "l-2", now.Add(-time.Minute)),
	}
	db.saved["l-1"] = launcher.Launcher{ID: "l-1", Repo: "acme/app", RunsAs: "octocat"}
	db.saved["l-2"] = launcher.Launcher{ID: "l-2", Repo: "acme/app", RunsAs: "octo"}
	ch := handledCallIns(app)
	renew := func(who *oauth.User, id string) {
		t.Helper()
		ctx := mcpHolder(context.WithValue(context.Background(), mcpUserKey{}, who))
		if _, err := app.mcpLeaseOp(ctx, json.RawMessage(`{"lease_id":"`+id+`"}`), false); err != nil {
			t.Fatalf("renew as %s: %v", who.Login, err)
		}
	}

	// Account 1 made this claim as octo, then renamed itself octocat.
	own, _ := app.Router.Leases.GrantBy("acme/app", "octo/builder-s-aaaa111111", lease.AccountHolder(1), "#6", nil, time.Hour, now)
	renew(&oauth.User{Login: "octocat", ID: 1}, own.ID)
	waitCallIn(t, ch, "acme/app s-aaaa111111")
	if st := db.start("acme/app", "s-aaaa111111"); st.CalledIn.IsZero() || st.MCPLogin != "octocat" {
		t.Fatalf("the renamed account's renew: %+v, want the start called in and tied to octocat", st)
	}

	// Account 2 now has the login octo and is an admin: it may renew
	// account 1's claim, but that isn't its run.
	other, _ := app.Router.Leases.GrantBy("acme/app", "octo/builder-s-bbbb222222", lease.AccountHolder(1), "#7", nil, time.Hour, now)
	renew(&oauth.User{Login: "octo", ID: 2}, other.ID)
	noCallIn(t, app, ch)
	if st := db.start("acme/app", "s-bbbb222222"); !st.CalledIn.IsZero() || st.MCPLogin != "" {
		t.Fatalf("an admin renewing another account's claim: %+v, want no call-in", st)
	}
}

// #390: a claim made through an access key follows the key maker's
// account. The server tells the claims who made each key (keyMaker, wired
// by Handler): account 1 made key A as octo and renamed itself octocat;
// account 2 took the login octo and made key C.
func TestKeyClaimsFollowTheMaker(t *testing.T) {
	t.Parallel()

	_, app := connectorApp(t, "write")
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	app.Handler()
	now := time.Now()
	_, a, _ := listed(t, app)(app.Tokens.MakeBy("acme/app", "octo", 1, now))
	_, c, _ := listed(t, app)(app.Tokens.MakeBy("acme/app", "octo", 2, now))
	for _, cl := range []agenttoken.Claims{a, c} {
		if err := app.Issued.Add(cl, now); err != nil {
			t.Fatal(err)
		}
	}
	if id, ok := app.keyMaker(a.Nonce); !ok || id != 1 {
		t.Fatalf("keyMaker(A) = %d %v, want 1", id, ok)
	}
	if _, ok := app.keyMaker("gone"); ok {
		t.Fatal("keyMaker of a key Mergepace doesn't hold: want unknown")
	}
	quiet := func() lease.Lease {
		l, err := app.Router.Leases.GrantBy("acme/app", "octo/b1", "token:"+a.Nonce, "#6", []string{"api/x.go"}, routerTTL(t, app.Router, "acme/app"), now.Add(-100*time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		return l
	}

	old := quiet()
	res, err := app.Router.Claim(route.WithHolder(context.Background(), "token:"+c.Nonce), "acme/app", "octo/b2", "#6", []string{"api/x.go"})
	if err != nil || res.Status != route.Conflict {
		t.Fatalf("the login's new owner, with its own key: %+v %v, want a conflict", res, err)
	}
	if _, ok := app.Router.Leases.Get(old.ID, time.Now()); !ok {
		t.Fatal("the key claim was ended")
	}
	res, err = app.Router.Claim(route.WithHolder(context.Background(), lease.AccountHolder(1)), "acme/app", "octocat/b2", "#6", []string{"api/x.go"})
	if err != nil || res.Status != route.Assigned || res.Lease == nil || res.Lease.From != "octo/b1" {
		t.Fatalf("the key's maker, renamed: %+v %v, want its quiet claim taken over", res, err)
	}
}
