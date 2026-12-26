package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/workspaces"
)

// twoAccounts makes a workspace with two connected accounts in db, and gives
// the key each keeps roles under.
func twoAccounts(t *testing.T, db *DB) (a, b string) {
	t.Helper()
	ctx, who := context.Background(), workspaces.Person{ID: "1", Login: "owner"}
	w, err := db.MakeWorkspace(ctx, "FABRIKAM", "fabrikam", who)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"100", "200"} {
		if err := db.LinkWorkspaceSource(ctx, w.ID, workspaces.Account{Host: "github.com", OwnerID: id}, who); err != nil {
			t.Fatal(err)
		}
	}
	return OrgKey("github.com", "100"), OrgKey("github.com", "200")
}

// rolesAt is each grantee's role in the list read through key, and in the
// access check's own read for account 7.
func rolesAt(t *testing.T, db *DB, key string) (list map[string]string, checked string) {
	t.Helper()
	grants, err := db.LevelGrants(context.Background(), levels.Org, key)
	if err != nil {
		t.Fatal(err)
	}
	list = map[string]string{}
	for _, g := range grants {
		if _, twice := list[g.Grantee]; twice || g.LevelID != key {
			t.Errorf("list through %s: %+v, want one row per person, under the key asked", key, g)
		}
		list[g.Grantee] = g.Role
	}
	got, err := db.AccountGrants(context.Background(), 7, []levels.Ref{{Kind: levels.Org, ID: key}})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) > 0 {
		checked = got[0].Role
	}
	return list, checked
}

// A workspace has one list of people however many accounts are connected: a
// role given through one account is listed, changed and removed through any
// other, and what the list says is what the access check uses.
func TestWorkspaceRolesAreOneList(t *testing.T) {
	t.Parallel()
	ctx, t0 := context.Background(), time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)
	owner := Who{ID: "1", Login: "owner"}
	give := func(t *testing.T, db *DB, key, role string) {
		t.Helper()
		if _, err := db.AddGrant(ctx, testGrant(key, 7, "4242", role, t0), GrantOwner); err != nil {
			t.Fatal(err)
		}
	}
	want := func(t *testing.T, db *DB, role string, keys ...string) {
		t.Helper()
		for _, key := range keys {
			list, checked := rolesAt(t, db, key)
			if list["7"] != role || checked != role {
				t.Errorf("through %s: the list says %q and the access check %q, want %q", key, list["7"], checked, role)
			}
		}
	}

	t.Run("list and remove through the other account", func(t *testing.T) {
		t.Parallel()
		db := testDB(t)
		a, b := twoAccounts(t, db)
		give(t, db, b, GrantAdmin)
		want(t, db, GrantAdmin, a, b)
		ch, ok, err := db.RemoveGrant(ctx, levels.Org, a, GranteeAccount, "7", owner, t0, GrantOwner)
		if err != nil || !ok || ch.OldRole != GrantAdmin {
			t.Fatalf("remove: %+v, %v, %v", ch, ok, err)
		}
		want(t, db, "", a, b)
	})
	t.Run("lower through the other account", func(t *testing.T) {
		t.Parallel()
		db := testDB(t)
		a, b := twoAccounts(t, db)
		give(t, db, b, GrantAdmin)
		ch, err := db.AddGrant(ctx, testGrant(a, 7, "4242", GrantViewer, t0), GrantOwner)
		if err != nil || ch.OldRole != GrantAdmin || ch.NewRole != GrantViewer {
			t.Fatalf("lower: %+v, %v", ch, err)
		}
		want(t, db, GrantViewer, a, b)
	})
	t.Run("two roles kept from before", func(t *testing.T) {
		t.Parallel()
		db := testDB(t)
		a, b := twoAccounts(t, db)
		keepGrant(t, db, testGrant(a, 7, "4242", GrantViewer, t0))
		keepGrant(t, db, testGrant(b, 7, "4242", GrantAdmin, t0))
		want(t, db, GrantAdmin, a, b)
		give(t, db, a, GrantMember)
		want(t, db, GrantMember, a, b)
	})
	t.Run("two roles kept from before, removed at once", func(t *testing.T) {
		t.Parallel()
		db := testDB(t)
		a, b := twoAccounts(t, db)
		keepGrant(t, db, testGrant(a, 7, "4242", GrantViewer, t0))
		keepGrant(t, db, testGrant(b, 7, "4242", GrantAdmin, t0))
		if _, ok, err := db.RemoveGrant(ctx, levels.Org, a, GranteeAccount, "7", owner, t0, GrantOwner); err != nil || !ok {
			t.Fatalf("remove: %v, %v", ok, err)
		}
		want(t, db, "", a, b)
	})
	t.Run("an Admin can't touch an Owner through the other account", func(t *testing.T) {
		t.Parallel()
		db := testDB(t)
		a, b := twoAccounts(t, db)
		give(t, db, b, GrantOwner)
		if _, _, err := db.RemoveGrant(ctx, levels.Org, a, GranteeAccount, "7", owner, t0, GrantMember); !errors.Is(err, ErrGrantAbove) {
			t.Errorf("remove: %v, want ErrGrantAbove", err)
		}
		if _, err := db.AddGrant(ctx, testGrant(a, 7, "4242", GrantViewer, t0), GrantMember); !errors.Is(err, ErrGrantAbove) {
			t.Errorf("lower: %v, want ErrGrantAbove", err)
		}
		want(t, db, GrantOwner, a, b)
	})
	t.Run("another workspace's role is left alone", func(t *testing.T) {
		t.Parallel()
		db := testDB(t)
		a, _ := twoAccounts(t, db)
		other := OrgKey("github.com", "300")
		give(t, db, other, GrantAdmin)
		if _, ok, err := db.RemoveGrant(ctx, levels.Org, a, GranteeAccount, "7", owner, t0, GrantOwner); err != nil || ok {
			t.Errorf("remove: %v, %v, want none found", ok, err)
		}
		want(t, db, "", a)
		want(t, db, GrantAdmin, other)
	})
}

// Open invite links are one list too: made through one account, listed,
// counted, withdrawn and compared with a role held through the other.
func TestWorkspaceInvitesAreOneList(t *testing.T) {
	t.Parallel()
	db := inviteDB(t)
	ctx, t0 := context.Background(), time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)
	a, b := twoAccounts(t, db)
	inv, _, err := db.MakeInvite(ctx, levels.Org, b, GrantAdmin, inviteOwner, t0)
	if err != nil {
		t.Fatal(err)
	}
	if open, err := db.OpenInvites(ctx, levels.Org, a, t0); err != nil || len(open) != 1 || open[0].ID != inv.ID {
		t.Errorf("open through the other account: %+v, %v", open, err)
	}
	if _, ok, err := db.WithdrawInvite(ctx, levels.Org, a, inv.ID, inviteOwner, t0); err != nil || !ok {
		t.Errorf("withdraw through the other account: %v, %v", ok, err)
	}
	for i := range MaxOpenInvites {
		if _, _, err := db.MakeInvite(ctx, levels.Org, []string{a, b}[i%2], GrantViewer, inviteOwner, t0); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := db.MakeInvite(ctx, levels.Org, a, GrantViewer, inviteOwner, t0); !errors.Is(err, ErrInvitesFull) {
		t.Errorf("one more than fits the workspace: %v, want ErrInvitesFull", err)
	}
	if _, err := db.AddGrant(ctx, testGrant(b, 7, "4242", GrantAdmin, t0), GrantOwner); err != nil {
		t.Fatal(err)
	}
	later := t0.Add(8 * 24 * time.Hour)
	_, token, err := db.MakeInvite(ctx, levels.Org, a, GrantViewer, inviteOwner, later)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.AcceptInvite(ctx, token, testAccept(7, "4242", later)); !errors.Is(err, ErrInviteHigherRole) {
		t.Errorf("accept a lower role: %v, want ErrInviteHigherRole", err)
	}
}
