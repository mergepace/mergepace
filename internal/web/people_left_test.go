package web

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/access"
	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/docconnect"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/scim"
	"github.com/mergepace/mergepace/internal/store"
)

// In a workspace that gives a company group a role, a signer whose role
// is removed keeps the connection when no groups are kept for them (#1639:
// "can't tell" never stops one), and the server's log says why, naming no
// group.
func TestConnectionStaysWhenGroupsCantBeTold(t *testing.T) {
	t.Parallel()
	var app *Server
	var logs lockedBuffer
	workspace := store.OrgKey("github.com", "50") // the levels the site's fake keeps
	ps := newPeopleSite(t, func(a *Server) {
		app = a
		app.Connections = app.People.(peopleHooked).PeopleStore.(*store.DB)
		app.Log = slog.New(slog.NewTextHandler(&logs, nil))
	})
	ctx := context.Background()
	if code, out := ps.call("owner", http.MethodPost, "/api/v1/levels/people?"+peopleOrg, `{"login":"ana","role":"admin"}`); code != 200 {
		t.Fatalf("grant ana: %d %v", code, out)
	}
	group := store.Grant{Level: levels.Org, LevelID: workspace, GranteeKind: store.GranteeGroup, Grantee: "g-secret-team",
		ProviderConfig: "p-company", Tenant: "t1", Role: store.GrantMember, By: store.Who{ID: "1", Login: "owner"}, At: time.Now().UTC()}
	if _, err := ps.db.AddGrant(ctx, group, store.GrantOwner); err != nil {
		t.Fatal(err)
	}
	if err := ps.db.AddConnection(ctx, signedInConn(t, "c-ana-g", workspace, "ana", peopleUsers["ana"])); err != nil {
		t.Fatal(err)
	}
	anaID, _ := ps.person(peopleOrg, "ana")["account"].(string)
	if code, out := ps.call("owner", http.MethodDelete, "/api/v1/levels/people?"+peopleOrg+"&account="+anaID, ""); code != 200 {
		t.Fatalf("remove ana: %d %v", code, out)
	}
	settleBackground(t, app)
	c, ok, err := ps.db.LevelConnection(ctx, docconnect.Level, workspace, "googledocs")
	if err != nil || !ok || c.Left() || c.SealedSecret == nil {
		t.Fatalf("stopped on can't tell: %+v %v %v", c, ok, err)
	}
	got := logs.String()
	if !strings.Contains(got, "no groups are kept for the person who signed in") || strings.Contains(got, "g-secret-team") {
		t.Errorf("log: %q", got)
	}
}

// A person the company's sign-in turns off stops, in the background, the
// document connection they signed in for (#1681): found by the code host
// account linked to their company sign-in. The company's call is answered
// as before; a change that leaves them on stops nothing, and the log names
// neither their email nor their groups.
func TestConnectionStopsWhenCompanyTurnsThePersonOff(t *testing.T) {
	t.Parallel()
	var app *Server
	var logs lockedBuffer
	ps, orgID := companySetupSite(t, false, func(a *Server) {
		app = a
		a.MoreSignIns.CompanySync = true
		a.Connections = a.People.(peopleHooked).PeopleStore.(*store.DB)
		a.Log = slog.New(slog.NewTextHandler(&logs, nil))
	})
	ctx := context.Background()
	workspace := store.OrgKey("github.com", "50")
	if code, body := ps.page("owner", "POST", "/w/acme/people", companyForm("company-save", "https://login.example.com/fabrikam", "secret:client_secret", "s3cret-client")); code != 200 {
		t.Fatalf("save: %d %s", code, body)
	}
	_, body := ps.page("owner", "POST", "/w/acme/people", url.Values{"act": {"company-sync"}})
	_, key, _ := strings.Cut(body, `id="sync-key" value="`)
	key, _, _ = strings.Cut(key, `"`)
	call := func(method, path, send string) (int, string) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, ps.site.URL+scim.Path+path, strings.NewReader(send))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+key)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, string(b)
	}
	code, out := call("POST", "/Users", `{"userName":"ana@example.com","externalId":"ana-sub","displayName":"Ana","active":true}`)
	var person struct{ ID string }
	if err := json.Unmarshal([]byte(out), &person); err != nil || code != http.StatusCreated {
		t.Fatalf("add ana: %d %s", code, out)
	}
	if code, out := call("POST", "/Groups", `{"displayName":"Engineering","members":[{"value":"`+person.ID+`"}]}`); code != http.StatusCreated {
		t.Fatalf("add a group: %d %s", code, out)
	}

	// ana signed in with the company, and linked her code host account,
	// which signed in for the workspace's Google Docs.
	c, _, err := ps.db.CompanySignInOf(ctx, orgID)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	account, err := ps.db.SaveSignIn(ctx, auth.SavedSession{ID: "ana-session", Created: now, Expires: now.Add(time.Hour),
		Identity: auth.Identity{Provider: c.Provider, Issuer: "https://login.example.com/fabrikam", Subject: "ana-sub", Display: "Ana"},
		SignIns:  []access.SignIn{{Provider: c.Provider, Org: access.Org(orgID, "FABRIKAM"), Tenant: "https://login.example.com/fabrikam", At: now}}}, 20)
	if err != nil {
		t.Fatal(err)
	}
	gh := auth.Identity{Provider: auth.ProviderGitHub, Issuer: "https://github.com", Subject: strconv.FormatInt(peopleUsers["ana"], 10), Display: "ana"}
	if _, err := ps.db.LinkIdentity(ctx, store.LinkRequest{Account: account, Identity: gh, CompanyOrg: orgID, Now: now}); err != nil {
		t.Fatal(err)
	}
	if err := ps.db.AddConnection(ctx, signedInConn(t, "c-ana", workspace, "ana", peopleUsers["ana"])); err != nil {
		t.Fatal(err)
	}
	if known, err := ps.db.NameHostOwner(ctx, "github.com", "50", "acme", store.OrgKind("Organization")); err != nil || !known {
		t.Fatal(known, err)
	}
	read := func() store.Connection {
		t.Helper()
		c, ok, err := ps.db.LevelConnection(ctx, docconnect.Level, workspace, "googledocs")
		if err != nil || !ok {
			t.Fatal(ok, err)
		}
		return c
	}

	if code, out := call("PATCH", "/Users/"+person.ID, `{"Operations":[{"op":"replace","path":"displayName","value":"Ana L"}]}`); code != 200 {
		t.Fatalf("rename ana: %d %s", code, out)
	}
	settleBackground(t, app)
	if c := read(); c.Left() || c.SealedSecret == nil {
		t.Fatalf("stopped on a change that leaves her on: %+v", c)
	}
	if code, out := call("PATCH", "/Users/"+person.ID, `{"Operations":[{"op":"replace","value":{"active":false}}]}`); code != 200 || !strings.Contains(out, `"active":false`) {
		t.Fatalf("turn ana off: %d %s", code, out)
	}
	settleBackground(t, app)
	if c := read(); !c.Left() || c.SealedSecret != nil || c.SignerLeft != "ana" {
		t.Fatalf("not stopped: %+v\n%s", c, logs.String())
	}
	if got := logs.String(); strings.Contains(got, "ana@example.com") || strings.Contains(got, "Engineering") {
		t.Errorf("the log names her email or groups: %s", got)
	}
}
