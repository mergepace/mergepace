package store

import (
	"context"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/levels"
)

// workspaceRolesMigration is migration 0214's file name.
const workspaceRolesMigration = "migrations/0214_workspace_roles.sql"

// The fixed data of the moved roles tests: the workspace FABRIKAM with the
// code accounts acme (github.com:1001) and beta (github.com:1002); project
// One under acme and Two under beta, both in FABRIKAM; Old under acme,
// deleted before; the code account solo (github.com:3000) in a workspace
// of its own, with project Solo. The grants, by account:
//
//	11 Admin on One, nothing on the workspace
//	12 Member on One, Admin on the workspace (at beta's key)
//	13 Viewer on One, nothing on the workspace
//	14 Owner on One and Viewer on Two, Viewer on the workspace (its ID)
//	15 a role Mergepace doesn't know ("boss") on One
//	16 Member on Old, the deleted project
//	17 Admin on Solo
//	18 Member on One, Member on the workspace (at acme's key)
//
// and the company sign-in group g-eng, Admin on Two. The invites: an open
// Admin one of One emailed (its address sealed for One), an open Viewer one
// of Two, a used Member one of One, and an open one of Old.
type rolesFixture struct {
	workspace, one, two, old, solo string
	sealer                         *secret.Sealer
	emailed                        []byte
}

const (
	rolesAcme = "github.com:1001"
	rolesBeta = "github.com:1002"
	rolesSolo = "github.com:3000"
)

func seedProjectRoles(t *testing.T, db *DB) rolesFixture {
	t.Helper()
	ctx := context.Background()
	o := testLinkedOrg(t, db, "FABRIKAM", 1001, "acme", "beta")
	f := rolesFixture{workspace: o.ID}
	mk := func(ownerID, login, name string) string {
		t.Helper()
		p, err := db.MakeProject(ctx, "github.com", ownerID, login, name, alice)
		if err != nil {
			t.Fatal(err)
		}
		return p.ID
	}
	f.one, f.two, f.old, f.solo = mk("1001", "acme", "One"), mk("1002", "beta", "Two"), mk("1001", "acme", "Old"), mk("3000", "solo", "Solo")
	if _, err := db.pool.Exec(ctx, `UPDATE projects SET org_id = $1 WHERE id IN ($2, $3)`, o.ID, f.one, f.two); err != nil {
		t.Fatal(err)
	}
	// Deleted as before migration 0216, whose column DeleteProject reads.
	if _, err := db.pool.Exec(ctx, `WITH gone AS (DELETE FROM projects WHERE id = $1 RETURNING *)
		INSERT INTO deleted_projects (id, host, owner_id, name, made_by_id, made_by_login, made_at, deleted_by_id, deleted_by_login, org_id)
		SELECT id, host, owner_id, name, made_by_id, made_by_login, made_at, $2, $3, org_id FROM gone`, f.old, alice.ID, alice.Login); err != nil {
		t.Fatal(err)
	}
	s, err := secret.NewSealer("0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	f.sealer = s
	f.emailed = s.Seal(InviteAddressSealID(levels.Group, f.one), "ana@example.com")
	// A role the grants table doesn't take today, saved by an older
	// version: the check goes for the fixed data only.
	if _, err := db.pool.Exec(ctx, `ALTER TABLE grants DROP CONSTRAINT grants_role_check`); err != nil {
		t.Fatal(err)
	}
	grant := func(level, id, account, role string) string {
		return fmt.Sprintf(`INSERT INTO grants (level, level_id, grantee_kind, grantee, code_host, code_host_user_id, role, by, by_login, at)
			VALUES ('%s', '%s', 'account', '%s', 'github.com', 'u%s', '%s', '7', 'owner', '2026-12-01T00:00:00Z')`, level, id, account, account, role)
	}
	invite := func(id, role, hash string, used bool) string {
		usedBy, usedAt := "NULL", "NULL"
		if used {
			usedBy, usedAt = "'11'", "now()"
		}
		return fmt.Sprintf(`INSERT INTO invites (level, level_id, role, token_hash, by, by_login, created, expires, used_by, used_at)
			VALUES ('project', '%s', '%s', '%s', '7', 'owner', now(), now() + interval '7 days', %s, %s)`, id, role, hash, usedBy, usedAt)
	}
	for _, q := range []string{
		grant("project", f.one, "11", "admin"),
		grant("project", f.one, "12", "member"), grant("org", rolesBeta, "12", "admin"),
		grant("project", f.one, "13", "viewer"),
		grant("project", f.one, "14", "owner"), grant("project", f.two, "14", "viewer"), grant("org", o.ID, "14", "viewer"),
		grant("project", f.one, "15", "boss"),
		grant("project", f.old, "16", "member"),
		grant("project", f.solo, "17", "admin"),
		grant("project", f.one, "18", "member"), grant("org", rolesAcme, "18", "member"),
		`INSERT INTO grants (level, level_id, grantee_kind, grantee, provider_config, tenant, role, by, by_login, at)
			VALUES ('project', '` + f.two + `', 'group', 'g-eng', 'p-fabrikam', 't1', 'admin', '7', 'owner', '2026-12-01T00:00:00Z')`,
		invite(f.one, "admin", "h-emailed", false),
		invite(f.two, "viewer", "h-two", false),
		invite(f.one, "member", "h-used", true),
		invite(f.old, "member", "h-old", false),
	} {
		if _, err := db.pool.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if _, err := db.pool.Exec(ctx, `UPDATE invites SET address = $1 WHERE token_hash = 'h-emailed'`, f.emailed); err != nil {
		t.Fatal(err)
	}
	return f
}

// rows is q's rows, each one text, in order.
func rolesRows(t *testing.T, db *DB, q string, args ...any) []string {
	t.Helper()
	rows, err := db.pool.Query(context.Background(), q, args...)
	if err != nil {
		t.Fatal(err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// Migration 0214 on fixed data: each role given on a project becomes a
// role on its workspace, at most Member; someone with a higher role on the
// workspace keeps it; a group grant and an open invite are capped the same
// way; a role Mergepace doesn't know counts as Viewer; a deleted project's
// go; every moved value writes one history entry; and running it again
// changes nothing.
func TestWorkspaceRolesMigration(t *testing.T) {
	t.Parallel()
	db := emptyDB(t)
	ctx := context.Background()
	if err := db.migrateFrom(ctx, migrationsBefore(workspaceRolesMigration)); err != nil {
		t.Fatal(err)
	}
	todaysPeople(t, db)
	f := seedProjectRoles(t, db)
	sql, err := fs.ReadFile(migrations, workspaceRolesMigration)
	if err != nil {
		t.Fatal(err)
	}
	wantGrants := []string{
		"github.com:1001 account 11 member",  // a project Admin becomes a Member
		"github.com:1001 account 13 viewer",  // Viewers stay Viewers
		"github.com:1001 account 14 member",  // the highest of One (Owner, capped) and Two (Viewer)
		"github.com:1001 account 15 viewer",  // an unknown role counts as Viewer
		"github.com:1001 account 18 member",  // already Member: unchanged
		"github.com:1002 account 12 admin",   // a higher workspace role is kept
		"github.com:1002 group g-eng member", // a group grant is capped the same way
		"github.com:3000 account 17 member",  // another workspace
		f.workspace + " account 14 viewer",   // kept as it was
	}
	slices.Sort(wantGrants)
	const grantsQ = `SELECT level_id || ' ' || grantee_kind || ' ' || grantee || ' ' || role FROM grants ORDER BY 1`
	const invitesQ = `SELECT token_hash || ' ' || level || ' ' || level_id || ' ' || role || ' ' || (address IS NOT NULL) || ' ' || address_seal FROM invites ORDER BY 1`
	wantInvites := []string{
		"h-emailed org " + rolesAcme + " member true invite-address:project:" + f.one,
		"h-two org " + rolesBeta + " viewer false ",
		"h-used org " + rolesAcme + " member false ",
	}
	for run := 1; run <= 2; run++ {
		if _, err := db.pool.Exec(ctx, string(sql)); err != nil {
			t.Fatalf("run %d: %v", run, err)
		}
		if got := rolesRows(t, db, grantsQ); !slices.Equal(got, wantGrants) {
			t.Errorf("run %d: grants\n%s\nwant\n%s", run, strings.Join(got, "\n"), strings.Join(wantGrants, "\n"))
		}
		if got := rolesRows(t, db, invitesQ); !slices.Equal(got, wantInvites) {
			t.Errorf("run %d: invites\n%s\nwant\n%s", run, strings.Join(got, "\n"), strings.Join(wantInvites, "\n"))
		}
		// One history entry for each project grant (10) and open invite (3).
		if n := countRows(t, db, `SELECT count(*) FROM audit WHERE by_login = 'server' AND level_kind = 'project'`); n != 13 {
			t.Errorf("run %d: %d history entries, want 13", run, n)
		}
		notices := rolesRows(t, db, `SELECT key || ' ' || sees_more || ' ' || capped FROM workspace_roles_moved ORDER BY 1`)
		// Solo's code account got a workspace of its own when its
		// project was made.
		solo := rolesRows(t, db, `SELECT org_id::text FROM projects WHERE id = $1`, f.solo)
		want := []string{f.workspace + " 4 3", solo[0] + " 1 1"}
		slices.Sort(want)
		if !slices.Equal(notices, want) {
			t.Errorf("run %d: notices %v, want %v", run, notices, want)
		}
	}
	for _, want := range []string{
		"role moved: Moved account 11's Admin role on this project to the workspace as Member when projects became groups: a role given on a project is at most Member on the workspace.",
		"role moved: Removed account 12's Member role on this project when projects became groups: they keep the Admin role they have on the workspace.",
		"role moved: Moved account 15's Boss role on this project to the workspace as Viewer when projects became groups: a role given on a project is at most Member on the workspace.",
		"invite moved: Moved an open invite link for the Admin role to the workspace as Member when projects became groups: a role given on a project is at most Member on the workspace.",
	} {
		what, summary, _ := strings.Cut(want, ": ")
		if n := countRows(t, db, `SELECT count(*) FROM audit WHERE level_kind = 'project' AND level_key = $1 AND what = $2 AND summary = $3`, f.one, what, summary); n != 1 {
			t.Errorf("history of One: %d entries %q", n, want)
		}
	}
	if n := countRows(t, db, `SELECT count(*) FROM audit WHERE level_key = $1 AND what = 'role removed'`, f.old); n != 1 {
		t.Errorf("history of Old: %d removals, want 1", n)
	}
	// It leaves nothing migration 0218 refuses.
	runDropProject(t, db)
	// A project takes no new role or invite.
	if _, err := db.pool.Exec(ctx, `INSERT INTO grants (level, level_id, grantee_kind, grantee, code_host, code_host_user_id, role, by, at)
		VALUES ('project', $1, 'account', '19', 'github.com', 'u19', 'viewer', '7', now())`, f.one); err == nil {
		t.Error("a grant at a project was saved after the move")
	}
}

// After the move, nobody loses sight of anything they could see: a role
// moved from a project counts on every repository of its workspace, an
// emailed invite still says who it is for and gives the capped role when
// accepted, and each Owner sees once what changed.
func TestWorkspaceRolesAfterTheMove(t *testing.T) {
	t.Parallel()
	db := emptyDB(t)
	ctx := context.Background()
	if err := db.migrateFrom(ctx, migrationsBefore(workspaceRolesMigration)); err != nil {
		t.Fatal(err)
	}
	todaysPeople(t, db)
	f := seedProjectRoles(t, db)
	if err := db.migrateFrom(ctx, migrations); err != nil {
		t.Fatal(err)
	}
	// Account 11's role from One (acme) counts at beta too: one workspace.
	for _, key := range []string{rolesAcme, rolesBeta, f.workspace} {
		got, err := db.AccountGrants(ctx, 11, []levels.Ref{{Kind: levels.Org, ID: key}})
		if err != nil || len(got) != 1 || got[0].Role != GrantMember {
			t.Errorf("account 11 at %s: %+v %v, want Member", key, got, err)
		}
	}
	// The solo account's role stays there.
	if got, err := db.AccountGrants(ctx, 17, []levels.Ref{{Kind: levels.Org, ID: rolesAcme}}); err != nil || len(got) != 0 {
		t.Errorf("account 17 at acme: %+v %v, want none", got, err)
	}

	open, err := db.OpenInvites(ctx, levels.Org, rolesAcme, time.Now())
	if err != nil || len(open) != 2 || open[0].LevelID != f.workspace || open[1].LevelID != f.workspace {
		t.Fatalf("open invites of acme's workspace: %+v %v, want both, on the workspace", open, err)
	}
	if to, err := f.sealer.Open(open[0].AddressSealID(), open[0].SealedAddress); err != nil || to != "ana@example.com" {
		t.Errorf("the emailed invite's address: %q %v", to, err)
	}

	// Each Owner sees it once; another Owner sees it too; any key of the
	// workspace finds it.
	for i, c := range []struct {
		key     string
		account int64
		ok      bool
	}{{rolesBeta, 1, true}, {rolesAcme, 1, false}, {f.workspace, 2, true}, {rolesSolo, 1, true}, {"github.com:9", 1, false}} {
		m, ok, err := db.RolesMovedNotice(ctx, c.key, c.account, time.Now())
		if err != nil || ok != c.ok {
			t.Fatalf("notice %d (%s, account %d): %+v %v %v, want %v", i, c.key, c.account, m, ok, err, c.ok)
		}
		if ok && c.key != rolesSolo && (m.SeesMore != 4 || m.Capped != 3) {
			t.Errorf("notice %d: %+v, want 4 see more and 3 capped", i, m)
		}
	}
}

// Migration 0214 runs in one transaction: when it fails, every project
// grant and invite is as it was, it isn't recorded as run, and the error
// names it.
func TestWorkspaceRolesMigrationFails(t *testing.T) {
	t.Parallel()
	db := emptyDB(t)
	ctx := context.Background()
	files := migrationsBefore(workspaceRolesMigration)
	if err := db.migrateFrom(ctx, files); err != nil {
		t.Fatal(err)
	}
	todaysPeople(t, db)
	seedProjectRoles(t, db)
	sql, err := fs.ReadFile(migrations, workspaceRolesMigration)
	if err != nil {
		t.Fatal(err)
	}
	files[workspaceRolesMigration] = &fstest.MapFile{Data: append(sql, "\nSELECT 1 / 0;\n"...)}
	err = db.migrateFrom(ctx, files)
	if err == nil || !strings.Contains(err.Error(), workspaceRolesMigration) {
		t.Fatalf("a failing migration: %v; want an error naming %s", err, workspaceRolesMigration)
	}
	var table *string
	var grants, invites, recorded int
	if err := db.pool.QueryRow(ctx, `SELECT to_regclass('workspace_roles_moved')::text,
		(SELECT count(*) FROM grants WHERE level = 'project'),
		(SELECT count(*) FROM invites WHERE level = 'project'),
		(SELECT count(*) FROM schema_migrations WHERE name = $1)`, workspaceRolesMigration).Scan(&table, &grants, &invites, &recorded); err != nil {
		t.Fatal(err)
	}
	if table != nil || grants != 10 || invites != 4 || recorded != 0 {
		t.Fatalf("after the failure: table %v, %d project grants, %d project invites, recorded %d; want none, 10, 4, 0",
			table, grants, invites, recorded)
	}
}
