package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/oauth"
	"github.com/mergepace/mergepace/internal/store"
)

// #3216: a connection Mergepace can't tell is yours is named by its host,
// or its kind's title when it has no address; two in one repository that
// would read the same each say what they start. Never an ID or kind name.
func TestConnectionLabels(t *testing.T) {
	t.Parallel()
	_, app, _ := mergeSite(t)
	kinds := new(launcher.Registry)
	kinds.Register(routineFake{&launcher.Fake{KindName: "routine"}})
	app.Launch.Kinds = kinds
	list := []launcher.Launcher{
		{ID: "l-1", Repo: "acme/app", Kind: "routine", Role: launcher.RoleBuilder, URL: "https://agents.example/a"},
		{ID: "l-2", Repo: "acme/app", Kind: "routine", Role: launcher.RoleReviewer, Roles: []launcher.Role{launcher.RoleReviewer, launcher.RolePlanner}, URL: "https://Agents.example/b"},
		{ID: "l-3", Repo: "acme/web", Kind: "routine", Role: launcher.RoleBuilder, URL: "https://agents.example/c"},
		{ID: "l-4", Repo: "acme/app", Kind: "routine", Role: launcher.RoleBuilder},
		{ID: "l-5", Repo: "acme/app", Kind: "gone", Role: launcher.RoleBuilder},
	}
	want := []string{"agents.example, starts builders", "agents.example, starts reviewers and planners", "agents.example", "Test routine", "a connection"}
	if got := app.connectionLabels(list); !slices.Equal(got, want) {
		t.Fatalf("labels %q, want %q", got, want)
	}
}

// #3554: Disconnect on an agent app's row ends that app's sign-in only:
// its next call is refused with the connector's usual "sign in again"
// answer, while this browser and the other apps stay signed in. Without
// script the page comes back naming the app; with htmx only the "Where
// you're signed in" block is swapped, saying the same. Another account's
// app, an unknown ID and one disconnected already are refused (404) with
// nothing ended.
func TestDisconnectAgentApp(t *testing.T) {
	t.Parallel()

	db := sharedDB(t)
	site, app := connectorApp(t, "write")
	sealer, err := secret.NewSealer(testKey)
	if err != nil {
		t.Fatal(err)
	}
	app.SignIns = func() SignInStore { return db }
	app.Auth.UseDatabase(func() auth.Backend { return db }, sealer)
	app.OAuth.UseDatabase(func() oauth.Backend { return db }, sealer)
	claude, other := connectorAccess(t, site), connectorAccess(t, site)
	init := map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "test"}}
	works := func(tok string) bool {
		t.Helper()
		code, _ := rpc(t, site.URL, tok, "initialize", init)
		return code == http.StatusOK
	}
	if !works(claude) || !works(other) {
		t.Fatal("the apps don't work before")
	}
	// Someone else's app, in the same database.
	n := time.Now()
	if err := db.SpendCode(context.Background(), "code-theirs", n.Add(time.Minute), "grant-theirs",
		oauth.Grant{User: 2, Gen: 1, Created: n, Expires: n.Add(24 * time.Hour), Approved: n, App: "Claude"}, n, 10, 20); err != nil {
		t.Fatal(err)
	}
	theirs := sha256.Sum256([]byte("grant-theirs"))

	browser, _ := signIn(t, site, "good")
	_, page := get(t, browser, site.URL+"/settings?open=signin")
	ids := regexp.MustCompile(`name="app" value="([0-9a-f]{64})"><button type="submit" aria-label="Disconnect Claude">Disconnect</button>`).FindAllStringSubmatch(page, -1)
	if len(ids) != 2 {
		t.Fatalf("want 2 agent app rows with Disconnect:\n%s", page)
	}
	press := func(c *http.Client, form url.Values) (int, string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, site.URL+signOutBrowserPath, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", site.URL)
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		// Without script: a redirect to the page, followed here.
		if resp.StatusCode == http.StatusSeeOther {
			loc := resp.Header.Get("Location")
			if !strings.HasPrefix(loc, "/settings?open=signin&signed-out=") {
				t.Fatalf("redirected to %q, want its panel with signed-out=…", loc)
			}
			_, page := get(t, c, site.URL+loc)
			return resp.StatusCode, page
		}
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}

	for name, id := range map[string]string{"someone else's": hex.EncodeToString(theirs[:]), "unknown": strings.Repeat("ab", 32), "not an ID": "Claude"} {
		if code, b := press(browser, url.Values{"app": {id}}); code != http.StatusSeeOther || !strings.Contains(b, html.EscapeString(msgAppGone)) {
			t.Errorf("%s: %d, want a redirect to the page saying it isn't connected", name, code)
		}
	}
	if g, _, _ := db.Grant(context.Background(), "grant-theirs", time.Now()); g.Ended {
		t.Fatal("someone else's app was disconnected")
	}
	if !works(claude) || !works(other) {
		t.Fatal("a refusal disconnected an app")
	}

	// Without script: a redirect to the page, which says an app was disconnected (the name isn't carried in the address).
	code, b := press(browser, url.Values{"app": {ids[0][1]}})
	if code != http.StatusSeeOther || !strings.Contains(b, `<div class="ui-notice" role="status"><p>`+html.EscapeString(disconnectedLine(""))+`</p></div>`) || !strings.Contains(b, "<html") {
		t.Fatalf("disconnect: %d, want the page naming the app\n%s", code, b)
	}
	if strings.Contains(b, ids[0][1]) || !strings.Contains(b, ids[1][1]) {
		t.Fatal("the list still shows the app disconnected, or lost the other")
	}
	left := 0
	for _, tok := range []string{claude, other} {
		if works(tok) {
			left++
		}
	}
	if left != 1 {
		t.Fatalf("%d apps work after disconnecting one, want 1", left)
	}
	// The one disconnected gets the connector's "sign in again" answer.
	gone := claude
	if works(claude) {
		gone = other
	}
	if code, out := rpc(t, site.URL, gone, "initialize", init); code != http.StatusUnauthorized || !strings.Contains(fmt.Sprint(out["www"]), `error="invalid_token"`) {
		t.Fatalf("the app's next call: %d %v, want 401 invalid_token", code, out)
	}
	if st, _ := get(t, browser, site.URL+"/settings?open=signin"); st != http.StatusOK {
		t.Fatal("disconnecting an app signed the browser out")
	}
	if code, _ := press(browser, url.Values{"app": {ids[0][1]}}); code != http.StatusSeeOther {
		t.Errorf("again: %d, want a redirect to the page", code)
	}

	// With htmx: the block only, saying the same.
	resp, hb := hxPost(t, browser, site.URL, signOutBrowserPath, url.Values{"app": {ids[1][1]}})
	if resp.StatusCode != http.StatusOK || strings.Contains(hb, "<html") || !strings.HasPrefix(hb, `<section class="card" id="signins"`) ||
		!strings.Contains(hb, html.EscapeString(disconnectedLine("Claude"))) || strings.Contains(hb, `name="app"`) {
		t.Fatalf("htmx: %d\n%s", resp.StatusCode, hb)
	}
	if works(claude) || works(other) {
		t.Fatal("htmx: the app still works")
	}
}

// #3554: the line after Disconnect names the app, or says "that agent
// app" when it registered no name.
func TestDisconnectedLine(t *testing.T) {
	t.Parallel()
	if got := disconnectedLine("Claude"); !strings.HasPrefix(got, "Disconnected Claude.") {
		t.Errorf("named: %q", got)
	}
	if got := disconnectedLine(""); !strings.HasPrefix(got, "Disconnected that agent app.") {
		t.Errorf("unnamed: %q", got)
	}
}

// Linking a company sign-in alone on an account tied to a GitHub user's
// agent key (an agent app allowed there with GitHub user 9) is refused on
// the account page, saying what to do next; nothing moves.
func TestLinkCompanyAccountMade(t *testing.T) {
	t.Parallel()
	site, db, _ := linkSite(t)
	ana := noFollowT(t)
	companySignInFlow(t, site, ana, "fabrikam")
	anaAcc := sessionOf(t, site, db, ana).User.AccountID
	// The account had GitHub user 9, allowed an agent app with it, which
	// made a key, and then GitHub was unlinked.
	n := time.Now()
	ctx := context.Background()
	gh := auth.Identity{Provider: auth.ProviderGitHub, Issuer: "https://github.com", Subject: "9", Display: "ana-gh"}
	if _, err := db.LinkIdentity(ctx, store.LinkRequest{Account: anaAcc, Identity: gh, Now: n}); err != nil {
		t.Fatal(err)
	}
	if err := db.SpendCode(context.Background(), "code-ana", n.Add(time.Minute), "grant-ana",
		oauth.Grant{User: 9, Gen: 1, Created: n, Expires: n.Add(24 * time.Hour), Approved: n, Account: anaAcc}, n, 10, 20); err != nil {
		t.Fatal(err)
	}
	if err := db.Keys().Insert(context.Background(), agenttoken.Issued{Nonce: "n-ana", Repo: "acme/app", By: "ana-gh",
		Issued: n, Expires: n.Add(24 * time.Hour), MakerID: 9}, n); err != nil {
		t.Fatal(err)
	}
	if list := identities(t, db, anaAcc); len(list) != 2 {
		t.Fatalf("identities: %+v", list)
	} else if _, err := db.UnlinkIdentity(ctx, anaAcc, list[1].ID, list[0].Identity, n); err != nil {
		t.Fatal(err)
	}

	c, _ := signIn(t, site, "good")
	acc := sessionOf(t, site, db, c).User.AccountID
	_, start, _ := linkPost(t, c, site.URL, linkCompanyPath, url.Values{"org": {"fabrikam"}}, site.URL)
	if resp := comeBack(t, c, site.URL, start, companyCallbackPath, "the-code"); resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != auth.LinkPath {
		t.Fatalf("the company sign-in: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	code, page := get(t, c, site.URL+auth.LinkPath)
	if code != http.StatusConflict || !strings.Contains(page, "Sign in with that GitHub account once, so they stay with it, then link this sign-in again.") ||
		strings.Contains(page, "Move it here") {
		t.Fatalf("the refused link: %d\n%s", code, page)
	}
	if len(identities(t, db, anaAcc)) != 1 || len(identities(t, db, acc)) != 1 {
		t.Fatal("the refused link moved the sign-in")
	}
}
