package web

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/docconnect"
	"github.com/mergepace/mergepace/internal/levels"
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
