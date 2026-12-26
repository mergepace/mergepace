package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agentrules/sources"
	"github.com/mergepace/mergepace/internal/docconnect"
	"github.com/mergepace/mergepace/internal/docsignin"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/store"
)

// signedInConn is a Google Docs connection of workspace, signed in by the
// code host account uid (login), added by owner.
func signedInConn(t *testing.T, id, workspace, login string, uid int64) store.Connection {
	t.Helper()
	sealer, err := secret.NewSealer(testKey)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)
	return store.Connection{ID: id, Level: docconnect.Level, LevelID: workspace, Integration: "googledocs",
		Scope: map[string]string{sources.GoogleDocsScope: "1AbCdEfGhIjKlMnOpQrStUvWxYz0123456789"}, Audience: store.ConnectionAudienceAdmins,
		MayServe: []string{"acme/app"}, SealedSecret: sealer.Seal(id, `{"google_sign_in":"t"}`), AddedBy: "owner", AddedByID: 1, At: now,
		SecretsSet: map[string]store.SecretSet{sources.GoogleDocsSignIn: {At: now, By: docconnect.SignedBy(login, login+"@example.com"), ByID: uid}}}
}

// A document connection made by signing in stops when the person who
// signed in has no role left in the workspace, on the events that say so:
// their role removed in Mergepace, or their membership removed on the code
// host. Their sign-in is deleted and Today asks an admin to connect again.
// Someone whose role only changed keeps it; the owner, who has no grant,
// keeps theirs on another's removal.
func TestConnectionStopsWhenTheSignerLeaves(t *testing.T) {
	t.Parallel()
	var workspace string
	var app *Server
	ps := newPeopleSite(t, func(a *Server) {
		app = a
		app.Connections = app.People.(peopleHooked).PeopleStore.(*store.DB)
		app.WebhookSecret = "s3cret"
		workspace = store.OrgKey("github.com", "50") // the levels the site's fake keeps
	})
	ctx := context.Background()
	grant := func(login, role string) {
		t.Helper()
		if code, out := ps.call("owner", http.MethodPost, "/api/v1/levels/people?"+peopleOrg, `{"login":"`+login+`","role":"`+role+`"}`); code != 200 {
			t.Fatalf("grant %s: %d %v", login, code, out)
		}
	}
	grant("ana", "admin")
	grant("bob", "admin")
	for _, c := range []store.Connection{
		signedInConn(t, "c-ana", workspace, "ana", peopleUsers["ana"]),
	} {
		if err := ps.db.AddConnection(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	read := func(workspace string) store.Connection {
		t.Helper()
		c, ok, err := ps.db.LevelConnection(ctx, docconnect.Level, workspace, "googledocs")
		if err != nil || !ok {
			t.Fatal(ok, err)
		}
		return c
	}

	// A role that only changes keeps it; removing someone else's keeps it.
	grant("ana", "member")
	bob, _ := ps.person(peopleOrg, "bob")["account"].(string)
	if code, out := ps.call("owner", http.MethodDelete, "/api/v1/levels/people?"+peopleOrg+"&account="+bob, ""); code != 200 {
		t.Fatalf("remove bob: %d %v", code, out)
	}
	settleBackground(t, app)
	if c := read(workspace); c.Left() || c.SealedSecret == nil {
		t.Fatalf("stopped on a role change or another's removal: %+v", c)
	}

	// Removing ana's role in Mergepace (she is a member, not an owner, on
	// the code host) stops it.
	anaID, _ := ps.person(peopleOrg, "ana")["account"].(string)
	if code, out := ps.call("owner", http.MethodDelete, "/api/v1/levels/people?"+peopleOrg+"&account="+anaID, ""); code != 200 {
		t.Fatalf("remove ana: %d %v", code, out)
	}
	settleBackground(t, app)
	c := read(workspace)
	if !c.Left() || c.SealedSecret != nil || c.SignerLeft != "ana" {
		t.Fatalf("not stopped: %+v", c)
	}
	needs := docconnect.RefusedFor(ctx, ps.db, workspace)
	if len(needs) != 1 || needs[0].Text() != "Google Docs stopped: ana left the workspace" {
		t.Fatalf("needs you: %+v", needs)
	}

	// Connecting again clears it.
	sealer, _ := secret.NewSealer(testKey)
	again := signedInConn(t, c.ID, workspace, "ana", peopleUsers["ana"])
	if ok, err := ps.db.SetConnectionSecret(ctx, c.ID, nil, sealer.Seal(c.ID, `{"google_sign_in":"t2"}`), again.SecretsSet, "ana", time.Now()); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if c := read(workspace); c.Left() || len(docconnect.RefusedFor(ctx, ps.db, workspace)) != 0 {
		t.Fatalf("connected again: %+v", c)
	}

	// The code host's word that she left the organization stops the
	// connection she signed in for there. (The site's fake keeps its
	// levels under github.com; the code host's event names its own.)
	there := store.OrgKey(app.GitHub.Host(), "50")
	if err := ps.db.AddConnection(ctx, signedInConn(t, "c-ana-2", there, "ana", peopleUsers["ana"])); err != nil {
		t.Fatal(err)
	}
	body := `{"action":"member_removed","organization":{"login":"acme","id":50},"membership":{"user":{"login":"ana","id":2}}}`
	if code := deliver(t, ps.site.URL, "organization", body, sign("s3cret", body)); code/100 != 2 {
		t.Fatalf("delivery: %d", code)
	}
	settleBackground(t, app)
	if c := read(there); !c.Left() || c.SealedSecret != nil {
		t.Fatalf("not stopped on the code host's event: %+v", c)
	}
}

// The ownership check never answers "left" when it can't tell: a login
// saved with the sign-in that the code host now gives another account
// (renamed) is "can't tell", not "no role".
func TestSignerOwnsRenamedLogin(t *testing.T) {
	t.Parallel()
	var workspace string
	var app *Server
	ps := newPeopleSite(t, func(a *Server) { app, workspace = a, store.OrgKey("github.com", "50") })
	_ = ps
	ctx := context.Background()
	if yes, err := signerOwns(ctx, app, workspace, "acme", docconnect.Signer{ID: 1, Login: "owner"}, true); !yes || err != nil {
		t.Errorf("the owner: %v %v", yes, err)
	}
	if yes, err := signerOwns(ctx, app, workspace, "acme", docconnect.Signer{ID: 2, Login: "ana"}, true); yes || err != nil {
		t.Errorf("a member: %v %v", yes, err)
	}
	// "bob" is account 3 now: a sign-in saved by account 9 under that login
	// can't be told.
	if yes, err := signerOwns(ctx, app, workspace, "acme", docconnect.Signer{ID: 9, Login: "bob"}, true); yes || err == nil {
		t.Errorf("a renamed login: %v %v", yes, err)
	}
	if yes, err := signerOwns(ctx, app, workspace, "nobody", docconnect.Signer{ID: 2, Login: "ana"}, true); yes || err == nil {
		t.Errorf("no repository of the account to ask through: %v %v", yes, err)
	}
}

// Connect with Google saves whose account the sign-in reads with, by the
// code host account ID of the person who signed in: the connection stops
// when they leave, whoever added it.
func TestSignInSavesWhoSignedIn(t *testing.T) {
	t.Parallel()
	app, _, _, _, _, signedIn := orgsAPISite(t)
	db := &fakeConnections{}
	app.Connectables = &integration.Registry[integration.Connectable]{}
	integration.RegisterConnectableIn(app.Connectables, &sources.GoogleDocs{})
	app.Connections = db
	sealer, err := secret.NewSealer("integrations test key: at least thirty-two characters")
	if err != nil {
		t.Fatal(err)
	}
	app.Launch.Sealer = sealer
	req := signedIn(httptest.NewRequest(http.MethodGet, "/auth/docs/googledocs", nil))
	u := app.Auth.Current(req)
	if u == nil || u.ID <= 0 {
		t.Fatal("nobody signed in")
	}
	got := docsSignInSave(app, req.Context(), req, docsignin.Picked{Source: "googledocs", Workspace: "fabrikam",
		Entries: []string{"abcdefghijklmnopqrstuvwxyz"}, Tokens: integration.SignedInTokens{Access: "ACCESS"}, Account: "a@example.com"})
	if got != docsignin.Saved {
		t.Fatalf("sign-in: %v", got)
	}
	c, _ := db.find("org", apiOrg.ID, "googledocs")
	s, ok := docconnect.SignerOf((&sources.GoogleDocs{}).Spec(), c)
	if !ok || s.ID != u.ID || s.Login != u.Login {
		t.Errorf("signer %+v %v, want %d %s", s, ok, u.ID, u.Login)
	}
}
