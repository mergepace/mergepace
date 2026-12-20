package main

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/workspaces"
)

// #5557: once the database opens, the start applies the server file's
// orgs: (the organization made, the unseen code account kept pending),
// and a file the database refuses changes nothing and says why in the
// log.
func TestConnectAppliesServerOrgs(t *testing.T) {
	url := freshDB(t)
	p, _, app := newPersister(t, url)
	var logs bytes.Buffer
	p.log = slog.New(slog.NewTextHandler(&logs, nil))
	app.Config.Orgs = []config.OrgEntry{{Name: "FABRIKAM", Accounts: []config.OrgAccountEntry{{Owner: "acme"}}}}
	p.db.Close()
	p.db, p.url = nil, url
	ctx := context.Background()
	p.connectLocked(ctx)
	if p.db == nil {
		t.Fatal("not connected")
	}
	t.Cleanup(p.db.Close)
	o, _, err := p.db.WorkspaceBySlug(ctx, "fabrikam", time.Now())
	if err != nil || o.Name != "FABRIKAM" {
		t.Fatalf("the file's organization: %+v %v", o, err)
	}
	pending, err := p.db.OrgPendingLinks(ctx, o.ID)
	if err != nil || len(pending) != 1 || pending[0] != (workspaces.FileAccount{Host: "github.com", Owner: "acme"}) {
		t.Fatalf("pending: %+v %v", pending, err)
	}

	// Another organization has the name the file gives the one at slug
	// fabrikam: refused, logged, nothing changes.
	if _, err := p.db.MakeWorkspace(ctx, "Taken", "taken", workspaces.Person{ID: "7", Login: "alice"}); err != nil {
		t.Fatal(err)
	}
	app.Config.Orgs = []config.OrgEntry{{Name: "Taken", Slug: "fabrikam"}}
	p.applyServerOrgs(ctx, p.db)
	if !strings.Contains(logs.String(), "orgs: not applied, nothing changed. Change the file and restart: orgs: Taken: another organization on this server, at /w/taken, has that name") {
		t.Fatalf("log: %s", logs.String())
	}
	if pending, err := p.db.OrgPendingLinks(ctx, o.ID); err != nil || len(pending) != 1 {
		t.Fatalf("pending after a refused file: %+v %v", pending, err)
	}
}
