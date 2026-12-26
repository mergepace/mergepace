package store

import (
	"context"
	"io/fs"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/workspaces"
)

// peopleKeysMigration is migration 0229's file name.
const peopleKeysMigration = "migrations/0229_people_on_the_workspace.sql"

// peopleKeys is every key a role, invite or stop is kept under.
func peopleKeys(t *testing.T, db *DB) []string {
	t.Helper()
	return rolesRows(t, db, `SELECT DISTINCT level_id FROM (SELECT level_id FROM grants UNION SELECT level_id FROM invites UNION SELECT level_id FROM grant_stops) k ORDER BY 1`)
}

// workspaceHolding is the ID of the workspace the account 100 or 200 is in.
func workspaceHolding(t *testing.T, db *DB, owner string) string {
	t.Helper()
	w, ok, err := db.WorkspaceOfAccount(context.Background(), "github.com", owner)
	if err != nil || !ok {
		t.Fatalf("workspace of %s: %v, %v", owner, ok, err)
	}
	return w.ID
}

// roleOf is account's role on the level key, "" for none.
func roleOf(t *testing.T, db *DB, account int64, key string) string {
	t.Helper()
	list, err := db.AccountGrants(context.Background(), account, []levels.Ref{{Kind: levels.Org, ID: key}})
	if err != nil {
		t.Fatal(err)
	}
	if len(list) == 0 {
		return ""
	}
	return list[0].Role
}

// A role, an invite and a stop belong to the workspace, whichever of its
// accounts they were given through.
func TestPeopleAreKeptOnTheWorkspace(t *testing.T) {
	t.Parallel()
	db := inviteDB(t)
	ctx, now := context.Background(), time.Now().UTC()
	a, b := twoAccounts(t, db)
	ws := workspaceHolding(t, db, "100")
	keepGrant(t, db, testGrant(b, 8, "4343", GrantViewer, now)) // from before
	if _, err := db.AddGrant(ctx, testGrant(a, 7, "4242", GrantAdmin, now), GrantOwner); err != nil {
		t.Fatal(err)
	}
	if _, err := db.AddGrant(ctx, testGrant(a, 8, "4343", GrantMember, now), GrantOwner); err != nil {
		t.Fatal(err)
	}
	inv, token, err := db.MakeInvite(ctx, levels.Org, b, GrantMember, inviteOwner, now)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.StopGrants(ctx, testStop(a, 7, now)); err != nil {
		t.Fatal(err)
	}
	if got := peopleKeys(t, db); !slices.Equal(got, []string{ws}) {
		t.Fatalf("kept under %v, want only the workspace %s", got, ws)
	}
	if _, _, err := db.AcceptInvite(ctx, token, testAccept(9, "4444", now)); err != nil {
		t.Fatalf("accept %d: %v", inv.ID, err)
	}
	if got := roleOf(t, db, 9, a); got != GrantMember {
		t.Errorf("the invited person is %q", got)
	}
}

// Disconnecting an account takes no one's role, and gives none where the
// account goes next.
func TestDisconnectKeepsPeople(t *testing.T) {
	t.Parallel()
	for name, from := range map[string]string{"given now": "", "kept from before": "old"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db := testDB(t)
			ctx, now := context.Background(), time.Now().UTC()
			a, b := twoAccounts(t, db)
			ws := workspaceHolding(t, db, "100")
			g := testGrant(b, 7, "4242", GrantAdmin, now)
			if from == "old" {
				keepGrant(t, db, g)
			} else if _, err := db.AddGrant(ctx, g, GrantOwner); err != nil {
				t.Fatal(err)
			}
			who := workspaces.Person{ID: "1", Login: "owner"}
			acct := workspaces.Account{Host: "github.com", OwnerID: "200"}
			if err := db.UnlinkWorkspaceSource(ctx, ws, acct, who); err != nil {
				t.Fatal(err)
			}
			if got := roleOf(t, db, 7, a); got != GrantAdmin {
				t.Errorf("in the workspace they were invited to: %q, want admin", got)
			}
			next, err := db.MakeWorkspace(ctx, "Next", "next", who)
			if err != nil {
				t.Fatal(err)
			}
			if err := db.LinkWorkspaceSource(ctx, next.ID, acct, who); err != nil {
				t.Fatal(err)
			}
			for _, key := range []string{b, next.ID} {
				if got := roleOf(t, db, 7, key); got != "" {
					t.Errorf("in the account's next workspace (%s): %q, want no role", key, got)
				}
			}
		})
	}
}

// A role given on an account in no workspace doesn't come along when the
// account joins one: connecting never gives a role. The history says so.
func TestConnectGivesNoRole(t *testing.T) {
	t.Parallel()
	db := inviteDB(t)
	ctx, now := context.Background(), time.Now().UTC()
	a, _ := twoAccounts(t, db)
	loose := OrgKey("github.com", "900")
	if _, err := db.AddGrant(ctx, testGrant(loose, 7, "4242", GrantOwner, now), GrantOwner); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.MakeInvite(ctx, levels.Org, loose, GrantMember, inviteOwner, now); err != nil {
		t.Fatal(err)
	}
	ws := workspaceHolding(t, db, "100")
	if err := db.LinkWorkspaceSource(ctx, ws, workspaces.Account{Host: "github.com", OwnerID: "900"}, workspaces.Person{ID: "1", Login: "owner"}); err != nil {
		t.Fatal(err)
	}
	if got := roleOf(t, db, 7, a); got != "" {
		t.Errorf("connecting gave %q", got)
	}
	if got := peopleKeys(t, db); len(got) != 0 {
		t.Errorf("still kept: %v", got)
	}
	said := false
	for _, e := range auditOf(t, db, levels.Ref{Kind: levels.Org, ID: ws, Name: "FABRIKAM"}) {
		said = said || strings.Contains(e, "1 role and 1 open invite")
	}
	if !said {
		t.Error("the workspace's history doesn't say the roles went")
	}
}

// The app removed from a workspace's only account and installed again finds
// the workspace as it was, with its people.
func TestInstalledAgainFindsItsWorkspace(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx, now := context.Background(), time.Now().UTC()
	o := testLinkedOrg(t, db, "FABRIKAM", 1001, "acme")
	key := OrgKey("github.com", "1001")
	if _, err := db.AddGrant(ctx, testGrant(key, 7, "4242", GrantAdmin, now), GrantOwner); err != nil {
		t.Fatal(err)
	}
	acme := workspaces.Account{Host: "github.com", OwnerID: "1001", Login: "acme"}
	if _, ok, err := db.UnlinkAccountGone(ctx, acme, "GitHub organization acme", "the app was removed", now); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if got := roleOf(t, db, 7, key); got != "" {
		t.Errorf("while the app is removed, the account's own key gives %q", got)
	}
	if _, err := db.InstallHostOrg(ctx, "github.com", "1001", "acme", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := db.MakeProject(ctx, "github.com", "1001", "acme", "Web", alice); err != nil {
		t.Fatal(err)
	}
	if got := workspaceHolding(t, db, "1001"); got != o.ID {
		t.Errorf("in workspace %s, want its own again, %s", got, o.ID)
	}
	if got := roleOf(t, db, 7, key); got != GrantAdmin {
		t.Errorf("their role is %q, want admin", got)
	}
}

// One a person disconnected isn't taken back by itself.
func TestDisconnectedByHandStaysOut(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	o := testLinkedOrg(t, db, "FABRIKAM", 1001, "acme")
	acme := workspaces.Account{Host: "github.com", OwnerID: "1001", Login: "acme"}
	if err := db.UnlinkWorkspaceSource(ctx, o.ID, acme, workspaces.Person{ID: "1", Login: "owner"}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.MakeProject(ctx, "github.com", "1001", "acme", "Web", alice); err != nil {
		t.Fatal(err)
	}
	if got := workspaceHolding(t, db, "1001"); got == o.ID {
		t.Error("the account is back in the workspace a person took it out of")
	}
}

// Migration 0229: roles, invites and stops kept under an account's key move
// to its workspace, the highest role and the newest stop kept, an emailed
// address still opens, and an account in no workspace keeps its own. Running
// it again changes nothing.
func TestPeopleKeysMigration(t *testing.T) {
	t.Parallel()
	db := emptyDB(t)
	ctx := context.Background()
	if err := db.migrateFrom(ctx, migrationsBefore(peopleKeysMigration)); err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)
	o := testLinkedOrg(t, db, "FABRIKAM", 1001, "acme", "beta")
	acme, beta, loose := "github.com:1001", "github.com:1002", "github.com:3000"
	for _, g := range []Grant{
		testGrant(acme, 7, "4242", GrantViewer, t0), testGrant(beta, 7, "4242", GrantAdmin, t0), testGrant(o.ID, 7, "4242", GrantMember, t0),
		testGrant(beta, 8, "4343", GrantMember, t0), testGrant(loose, 9, "4444", GrantMember, t0),
	} {
		keepGrant(t, db, g)
	}
	for _, q := range []string{
		`INSERT INTO grant_stops (level, level_id, account_id, by, at) VALUES ('org', '` + acme + `', 7, '1', '2026-12-01Z'), ('org', '` + beta + `', 7, '2', '2026-12-05Z')`,
		`INSERT INTO invites (level, level_id, role, token_hash, by, created, expires, address) VALUES
			('org', '` + acme + `', 'member', 'h1', '1', now(), now() + interval '7 days', '\x01'), ('org', '` + beta + `', 'viewer', 'h2', '1', now(), now() + interval '7 days', NULL)`,
	} {
		if _, err := db.pool.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	sql, err := fs.ReadFile(migrations, peopleKeysMigration)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{o.ID + " 7 admin", o.ID + " 8 member", loose + " 9 member"}
	slices.Sort(want)
	for run := 1; run <= 2; run++ {
		if _, err := db.pool.Exec(ctx, string(sql)); err != nil {
			t.Fatalf("run %d: %v", run, err)
		}
		if got := rolesRows(t, db, `SELECT level_id || ' ' || grantee || ' ' || role FROM grants ORDER BY 1`); !slices.Equal(got, want) {
			t.Errorf("run %d: roles %v, want %v", run, got, want)
		}
		if got := rolesRows(t, db, `SELECT level_id || ' ' || by FROM grant_stops`); !slices.Equal(got, []string{o.ID + " 2"}) {
			t.Errorf("run %d: stops %v", run, got)
		}
		if got := rolesRows(t, db, `SELECT token_hash || ' ' || level_id || ' ' || address_seal FROM invites ORDER BY 1`); !slices.Equal(got,
			[]string{"h1 " + o.ID + " " + InviteAddressSealID(levels.Org, acme), "h2 " + o.ID + " "}) {
			t.Errorf("run %d: invites %v", run, got)
		}
	}
}

// Deleting an account's data takes the people of the workspace it was the
// only account of, and leaves those of a workspace others are in.
func TestDeletedAccountsPeople(t *testing.T) {
	t.Parallel()
	for name, logins := range map[string][]string{"alone": {"acme"}, "shared": {"acme", "beta"}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db := testDB(t)
			ctx, now := context.Background(), time.Now().UTC()
			o := testLinkedOrg(t, db, "FABRIKAM", 1001, logins...)
			if _, err := db.AddGrant(ctx, testGrant(o.ID, 7, "4242", GrantAdmin, now), GrantOwner); err != nil {
				t.Fatal(err)
			}
			acme := workspaces.Account{Host: "github.com", OwnerID: "1001", Login: "acme"}
			if _, _, err := db.UnlinkAccountGone(ctx, acme, "GitHub organization acme", "the app was removed", now); err != nil {
				t.Fatal(err)
			}
			deleteAccountData(t, db, "acme")
			want := ""
			if len(logins) > 1 {
				want = GrantAdmin
			}
			if got := roleOf(t, db, 7, o.ID); got != want {
				t.Errorf("their role is %q, want %q", got, want)
			}
		})
	}
}

// todaysPeople adds, to a database an older migration is tested on, the
// tables of roles, invites and stops as today's code reads them: the setup
// of those tests runs today's code. Each is safe to run again.
func todaysPeople(t *testing.T, db *DB) {
	t.Helper()
	exec := func(q string) {
		t.Helper()
		if _, err := db.pool.Exec(context.Background(), q); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"0139_grants", "0140_invites", "0219_grant_stops", "0229_people_on_the_workspace"} {
		if name == "0219_grant_stops" {
			exec(`ALTER TABLE invites ADD COLUMN IF NOT EXISTS address bytea; ALTER TABLE invites ADD COLUMN IF NOT EXISTS address_seal text NOT NULL DEFAULT ''`)
		}
		sql, err := fs.ReadFile(migrations, "migrations/"+name+".sql")
		if err != nil {
			t.Fatal(err)
		}
		exec(string(sql))
	}
}
