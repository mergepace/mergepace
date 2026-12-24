package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/orglimits"
	"github.com/mergepace/mergepace/internal/workspaces"
)

// autoWorkspace is the workspace Mergepace makes by itself for the code
// account (github.com, ownerID) seen as login.
func autoWorkspace(t *testing.T, db *DB, ownerID, login string) (workspaces.Account, workspaces.Workspace) {
	t.Helper()
	ctx := context.Background()
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := ensureWorkspace(ctx, tx, "github.com", ownerID, login); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	a := workspaces.Account{Host: "github.com", OwnerID: ownerID, Login: login}
	o, ok, err := db.WorkspaceOfAccount(ctx, a.Host, a.OwnerID)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	return a, o
}

// A workspace Mergepace made by itself becomes a person's new one: same
// workspace, their name on it, its old address redirecting, and the
// settings kept elsewhere are read again. It is taken once (#681).
func TestTakeNewWorkspace(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Now()
	by := workspaces.Person{ID: alice.ID, Login: alice.Login}
	a, was := autoWorkspace(t, db, "100", "fabrikam")
	if _, err := db.MakeWorkspace(ctx, "Taken", "taken", by); err != nil {
		t.Fatal(err)
	}
	version := func() (v int64) {
		if err := db.pool.QueryRow(ctx, `SELECT version FROM settings_version`).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	if yes, err := db.WorkspaceNotSetUp(ctx, was.ID); err != nil || !yes {
		t.Fatalf("not set up: %v, %v", yes, err)
	}
	if _, err := db.TakeNewWorkspace(ctx, a, "TAKEN", "taken", by, now); !errors.Is(err, workspaces.ErrNameTaken) {
		t.Errorf("a name in use: %v", err)
	}
	if _, err := db.TakeNewWorkspace(ctx, workspaces.Account{Host: "github.com", OwnerID: "999"}, "X", "x", by, now); !errors.Is(err, workspaces.ErrNotLinked) {
		t.Errorf("an account in no workspace: %v", err)
	}
	before := version()
	o, err := db.TakeNewWorkspace(ctx, a, "Northwind", "northwind", by, now)
	if err != nil {
		t.Fatal(err)
	}
	if o.ID != was.ID || o.Name != "Northwind" || o.Slug != "northwind" || o.MadeBy != by {
		t.Errorf("taken: %+v", o)
	}
	if version() == before {
		t.Error("kept settings still have the old name")
	}
	if got, moved, err := db.WorkspaceBySlug(ctx, "fabrikam", now); err != nil || !moved || got.ID != was.ID {
		t.Errorf("the old address: %+v, %v, %v", got, moved, err)
	}
	if _, err := db.TakeNewWorkspace(ctx, a, "Again", "again", by, now); !errors.Is(err, workspaces.ErrLinkedElsewhere) {
		t.Errorf("a second time: %v", err)
	}
}

// One that somebody set up is never taken: whatever they set keeps it.
func TestTakeNewWorkspaceSetUp(t *testing.T) {
	t.Parallel()
	db := inviteDB(t)
	ctx := context.Background()
	now := time.Now()
	for name, setUp := range map[string]func(a workspaces.Account, o workspaces.Workspace) error{
		"a setting": func(a workspaces.Account, o workspaces.Workspace) error {
			_, err := db.SetSetting(ctx, levels.Ref{Kind: levels.Org, ID: OrgKey(a.Host, a.OwnerID), Name: a.Login}, alice, levels.Label, "ready", 0, "Task label: ready.")
			return err
		},
		"a project": func(a workspaces.Account, o workspaces.Workspace) error {
			_, err := db.MakeProject(ctx, a.Host, a.OwnerID, a.Login, "Mobile", alice)
			return err
		},
		"an invite": func(a workspaces.Account, o workspaces.Workspace) error {
			_, _, err := db.MakeInvite(ctx, levels.Org, OrgKey(a.Host, a.OwnerID), GrantViewer, inviteOwner, now)
			return err
		},
		"a role": func(a workspaces.Account, o workspaces.Workspace) error {
			_, err := db.AddGrant(ctx, Grant{Level: levels.Org, LevelID: OrgKey(a.Host, a.OwnerID), GranteeKind: GranteeAccount, Grantee: "5",
				CodeHost: a.Host, CodeHostUserID: "5", Role: GrantViewer, By: inviteOwner, At: now}, GrantOwner)
			return err
		},
		"another code account": func(a workspaces.Account, o workspaces.Workspace) error {
			return db.LinkWorkspaceSource(ctx, o.ID, workspaces.Account{Host: a.Host, OwnerID: "9" + a.OwnerID}, workspaces.Person{})
		},
	} {
		id := map[string]string{"a setting": "201", "a project": "202", "an invite": "203", "a role": "204", "another code account": "205"}[name]
		a, o := autoWorkspace(t, db, id, "team"+id)
		if yes, err := db.WorkspaceNotSetUp(ctx, o.ID); err != nil || !yes {
			t.Fatalf("%s: before: %v, %v", name, yes, err)
		}
		if err := setUp(a, o); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if yes, err := db.WorkspaceNotSetUp(ctx, o.ID); err != nil || yes {
			t.Errorf("%s: still counts as not set up (%v)", name, err)
		}
		if _, err := db.TakeNewWorkspace(ctx, a, "New "+id, "new-"+id, workspaces.Person{ID: alice.ID, Login: alice.Login}, now); !errors.Is(err, workspaces.ErrLinkedElsewhere) {
			t.Errorf("%s: taken anyway: %v", name, err)
		}
	}
}

// It counts for how many workspaces one person may make.
func TestTakeNewWorkspaceCap(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	by := workspaces.Person{ID: alice.ID, Login: alice.Login}
	c := db.limits().OrgsPerAccount()
	if c <= 0 {
		t.Skip("no cap")
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO workspaces (id, name, slug, made_by_id)
		SELECT gen_random_uuid(), 'w' || n, 'w' || n, $1 FROM generate_series(1, $2::int) n`, by.ID, c); err != nil {
		t.Fatal(err)
	}
	a, _ := autoWorkspace(t, db, "100", "fabrikam")
	var full *orglimits.FullError
	if _, err := db.TakeNewWorkspace(ctx, a, "One more", "one-more", by, time.Now()); !errors.As(err, &full) {
		t.Errorf("past the cap: %v", err)
	}
}
