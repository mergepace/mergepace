package store

import (
	"context"
	"errors"
	"testing"

	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/workspaces"
)

// After installing, a code account leaves the workspace Mergepace made for
// it, which nobody set up, for the one its installer picked (#756): it is
// in that one at once, the one it left is gone, and its repositories read
// their rules again. One somebody set up is never emptied this way.
func TestJoinWorkspace(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	by := workspaces.Person{ID: alice.ID, Login: alice.Login}
	to, err := db.MakeWorkspace(ctx, "Fabrikam", "fabrikam", by)
	if err != nil {
		t.Fatal(err)
	}
	a, was := autoWorkspace(t, db, "100", "fabrikam-ios")
	version := func() (v int64) {
		if err := db.pool.QueryRow(ctx, `SELECT version FROM settings_version`).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}

	if _, err := db.JoinWorkspace(ctx, workspaces.Account{Host: "github.com", OwnerID: "999"}, to.ID, by); !errors.Is(err, workspaces.ErrNotLinked) {
		t.Errorf("an account in no workspace: %v", err)
	}
	if _, err := db.JoinWorkspace(ctx, a, "0192f0a0-0000-7000-8000-000000000999", by); !errors.Is(err, workspaces.ErrNotFound) {
		t.Errorf("a workspace that isn't there: %v", err)
	}
	if _, err := db.JoinWorkspace(ctx, a, was.ID, by); !errors.Is(err, workspaces.ErrLinkedElsewhere) {
		t.Errorf("into the workspace it is in: %v", err)
	}

	before := version()
	got, err := db.JoinWorkspace(ctx, a, to.ID, by)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != to.ID {
		t.Errorf("joined %+v, want %s", got, to.ID)
	}
	if in, ok, err := db.WorkspaceOfAccount(ctx, a.Host, a.OwnerID); err != nil || !ok || in.ID != to.ID {
		t.Errorf("the account is in %+v (%v, %v), want Fabrikam", in, ok, err)
	}
	if _, err := db.WorkspaceByID(ctx, was.ID); !errors.Is(err, workspaces.ErrNotFound) {
		t.Errorf("the workspace it left: %v, want it gone", err)
	}
	if version() == before {
		t.Error("the settings version didn't move: its repositories keep the rules they had")
	}
	if _, err := db.JoinWorkspace(ctx, a, to.ID, by); !errors.Is(err, workspaces.ErrLinkedElsewhere) {
		t.Errorf("a second time: %v", err)
	}

	// Set up meanwhile (a setting of its own): it stays where it is.
	b, kept := autoWorkspace(t, db, "200", "northwind")
	if _, err := db.SetSetting(ctx, levels.Ref{Kind: levels.Org, ID: OrgKey(b.Host, b.OwnerID), Name: b.Login}, alice, levels.Label, "ready", 0, "Task label: ready."); err != nil {
		t.Fatal(err)
	}
	if _, err := db.JoinWorkspace(ctx, b, to.ID, by); !errors.Is(err, workspaces.ErrLinkedElsewhere) {
		t.Errorf("one somebody set up: %v", err)
	}
	if in, _, _ := db.WorkspaceOfAccount(ctx, b.Host, b.OwnerID); in.ID != kept.ID {
		t.Errorf("one somebody set up moved to %+v", in)
	}
}
