package store

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/workspaces"
)

// orgsHistoryMigration is migration 0159's file name.
const orgsHistoryMigration = "migrations/0159_orgs_history_accounts.sql"

// A code account known only from settings history (#5275) gets an
// organization and link, named as store.freeName names one (a 70
// character host configuration ID included), and its history shows under
// it; an account already moved is untouched, and running the migration
// again changes nothing.
func TestOrgsHistoryAccountsMigration(t *testing.T) {
	t.Parallel()
	db := emptyDB(t)
	ctx := context.Background()
	// Up to the rename to workspaces (migration 0197): 0159 runs on the
	// tables as they were named then.
	if err := db.migrateFrom(ctx, migrationsBefore(workspacesMigration)); err != nil {
		t.Fatal(err)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	longHost := strings.Repeat("h", 66) + ".com" // 70 characters
	longKey := OrgKey(longHost, "1")
	// Already moved: fabrikam, with its history under its organization.
	exec(`INSERT INTO orgs (id, name, slug) VALUES
		('01900000-0000-7000-8000-0000000000a1', 'fabrikam', 'fabrikam'),
		('01900000-0000-7000-8000-0000000000a2', $1, 'taken')`, longKey[:60])
	exec(`INSERT INTO org_links (host, owner_id, org_id) VALUES ('github.com', '100', '01900000-0000-7000-8000-0000000000a1')`)
	// Known only from history: github.com:700 (a setting since removed),
	// and an account on a 70 character host whose name base is taken.
	exec(`INSERT INTO level_settings_history (level_kind, level_key, setting, version, value_before, by_login, summary) VALUES
		('org', '01900000-0000-7000-8000-0000000000a1', 'label', 2, '"todo"', 'alice', 'Task label: todo.'),
		('org', 'github.com:700', 'label', 1, NULL, 'bob', 'Task label: ready.'),
		('org', 'github.com:700', 'label', 2, '"ready"', 'bob', 'Task label removed.'),
		('org', $1, 'label', 1, NULL, 'carol', 'Task label: ready.')`, longKey)

	sql, err := fs.ReadFile(migrations, orgsHistoryMigration)
	if err != nil {
		t.Fatal(err)
	}
	exec(string(sql))

	type made struct{ host, owner, id, name, slug string }
	snapshot := func() string {
		t.Helper()
		rows, err := db.pool.Query(ctx, `SELECT l.host, l.owner_id, o.id::text, o.name, o.slug FROM org_links l JOIN orgs o ON o.id = l.org_id ORDER BY l.host, l.owner_id`)
		if err != nil {
			t.Fatal(err)
		}
		var got []made
		for rows.Next() {
			var m made
			if err := rows.Scan(&m.host, &m.owner, &m.id, &m.name, &m.slug); err != nil {
				t.Fatal(err)
			}
			got = append(got, m)
		}
		var keys []string
		hrows, err := db.pool.Query(ctx, `SELECT level_key || '/' || version FROM level_settings_history WHERE level_kind = 'org' ORDER BY 1`)
		if err != nil {
			t.Fatal(err)
		}
		for hrows.Next() {
			var k string
			if err := hrows.Scan(&k); err != nil {
				t.Fatal(err)
			}
			keys = append(keys, k)
		}
		var n int
		if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM orgs`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return fmt.Sprint(got, keys, n)
	}
	first := snapshot()
	// Again: nothing changes.
	exec(string(sql))
	if again := snapshot(); again != first {
		t.Fatalf("running it again changed:\n%s\nto\n%s", first, again)
	}
	// Then the rest of the migrations: the rename keeps all of it.
	if err := db.migrateFrom(ctx, migrations); err != nil {
		t.Fatal(err)
	}

	o700, ok, err := db.WorkspaceOfAccount(ctx, "github.com", "700")
	if err != nil || !ok {
		t.Fatalf("github.com:700 has no organization: %v, %v", ok, err)
	}
	if o700.Name != "github.com 700" || o700.Slug != "github-com-700" {
		t.Fatalf("github.com:700's organization = %+v; want github.com 700, github-com-700", o700)
	}
	h, err := db.History(ctx, levels.Ref{Kind: levels.Org, ID: OrgKey("github.com", "700")}, levels.Label)
	if err != nil || len(h) != 2 || h[0].Version != 2 || h[0].By.Login != "bob" {
		t.Fatalf("github.com:700's history = %+v, %v; want its 2 rows", h, err)
	}
	long, ok, err := db.WorkspaceOfAccount(ctx, longHost, "1")
	if err != nil || !ok {
		t.Fatalf("the long host's account has no organization: %v, %v", ok, err)
	}
	// What freeName names the long host's organization, with it not made
	// yet (deleted in a transaction that is rolled back).
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM workspaces WHERE id = $1`, long.ID); err != nil {
		t.Fatal(err)
	}
	wantLong, err := freeName(ctx, tx, longKey[:60], longHost)
	tx.Rollback(ctx) //nolint:errcheck
	if err != nil {
		t.Fatal(err)
	}
	if wantLong == longKey[:60] || len([]rune(wantLong)) > 60 {
		t.Fatalf("freeName gave %q; the test needs a suffixed name", wantLong)
	}
	if long.Name != wantLong {
		t.Fatalf("the long host's organization is named %q; freeName names it %q", long.Name, wantLong)
	}
	if h, err := db.History(ctx, levels.Ref{Kind: levels.Org, ID: longKey}, levels.Label); err != nil || len(h) != 1 {
		t.Fatalf("the long host's history = %+v, %v; want its row", h, err)
	}
	// fabrikam is untouched.
	fabrikam, ok, err := db.WorkspaceOfAccount(ctx, "github.com", "100")
	if err != nil || !ok || fabrikam.ID != "01900000-0000-7000-8000-0000000000a1" || fabrikam.Name != "fabrikam" {
		t.Fatalf("fabrikam's organization = %+v, %v, %v; want it unchanged", fabrikam, ok, err)
	}
	if h, err := db.History(ctx, levels.Ref{Kind: levels.Org, ID: OrgKey("github.com", "100")}, levels.Label); err != nil || len(h) != 1 {
		t.Fatalf("fabrikam's history = %+v, %v; want its row", h, err)
	}
	var left int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM level_settings_history WHERE level_kind = 'org' AND level_key LIKE '%:%'`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("%d history rows still keyed by a code account, %v", left, err)
	}

}

// moveSite is workspace FABRIKAM with accounts acme (1001) and beta (1002),
// and Northwind with zed (2001).
func moveSite(t *testing.T) (db *DB, from, to workspaces.Workspace, acme workspaces.Account) {
	t.Helper()
	db = testDB(t)
	from = testLinkedOrg(t, db, "FABRIKAM", 1001, "acme", "beta")
	to = testLinkedOrg(t, db, "Northwind", 2001, "zed")
	return db, from, to, workspaces.Account{Host: "github.com", OwnerID: "1001", Login: "acme"}
}

// #1199: a connected account moves to another workspace in one step: its
// repositories keep their own changes, leave the old workspace's projects and
// take the new one's rules; the other account stays as it was.
func TestMoveWorkspaceSource(t *testing.T) {
	t.Parallel()
	db, from, to, acme := moveSite(t)
	ctx := context.Background()
	by := workspaces.Person{ID: alice.ID, Login: alice.Login}
	app := Repository{Host: "github.com", OwnerID: "1001", RepoID: "1", OwnerLogin: "acme", Name: "acme/app"}
	api := Repository{Host: "github.com", OwnerID: "1002", RepoID: "2", OwnerLogin: "beta", Name: "beta/api"}
	p, err := db.MakeProject(ctx, "github.com", "1001", "acme", "Web", alice)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AddRepo(ctx, p.ID, app, alice); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO project_repos (host, repo_id, project_id, repo_name) VALUES ('github.com', '2', $1, 'beta/api')`, p.ID); err != nil {
		t.Fatal(err)
	}
	for owner, label := range map[string]string{"1001": "fabrikam-ready", "2001": "northwind-ready"} {
		if _, err := db.SetSetting(ctx, levels.Ref{Kind: levels.Org, ID: OrgKey("github.com", owner)}, alice, levels.Label, label, 0, "Task label."); err != nil {
			t.Fatal(err)
		}
	}
	own := levels.AgentRange{Fewest: 1, Most: 3}
	if _, err := db.SaveRepo(ctx, app, alice, []Change{{Setting: levels.Agents, Op: SetValue, Value: own}}); err != nil {
		t.Fatal(err)
	}
	chain := func(r Repository) (label, project string, agents any) {
		t.Helper()
		c, err := db.ReadChain(ctx, r)
		if err != nil {
			t.Fatal(err)
		}
		if c.Project != nil {
			project = c.Project.Name
		}
		label, _ = c.Org.Level.Settings[levels.Label].Value.(string)
		return label, project, c.Repo.Level.Settings[levels.Agents].Value
	}
	if l, pr, _ := chain(app); l != "fabrikam-ready" || pr != "Web" {
		t.Fatalf("before: label %q, project %q", l, pr)
	}
	version, _ := db.SettingsVersion(ctx)

	// Refused moves change nothing.
	for name, c := range map[string]struct {
		from, to string
		a        workspaces.Account
		want     error
	}{
		"an account that isn't in it": {from.ID, to.ID, workspaces.Account{Host: "github.com", OwnerID: "2001"}, workspaces.ErrNotLinked},
		"to itself":                   {from.ID, from.ID, acme, workspaces.ErrLinkedElsewhere},
		"to one that is gone":         {from.ID, "0192f0a0-0000-7000-8000-000000000999", acme, workspaces.ErrNotFound},
		"no workspace at all":         {from.ID, "", acme, workspaces.ErrNotFound},
		"no account":                  {from.ID, to.ID, workspaces.Account{}, workspaces.ErrNoAccount},
	} {
		if _, err := db.MoveWorkspaceSource(ctx, c.from, c.to, c.a, by); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
	}
	if v, _ := db.SettingsVersion(ctx); v != version {
		t.Error("a refused move changed the settings version")
	}
	if l, pr, _ := chain(app); l != "fabrikam-ready" || pr != "Web" {
		t.Errorf("after refused moves: label %q, project %q", l, pr)
	}

	got, err := db.MoveWorkspaceSource(ctx, from.ID, to.ID, acme, by)
	if err != nil || got.ID != to.ID {
		t.Fatalf("moved to %+v, %v", got, err)
	}
	if in, ok, err := db.WorkspaceOfAccount(ctx, acme.Host, acme.OwnerID); err != nil || !ok || in.ID != to.ID {
		t.Errorf("the account is in %+v (%v, %v)", in, ok, err)
	}
	if l, pr, a := chain(app); l != "northwind-ready" || pr != "" || a != any(own) {
		t.Errorf("its repository: label %q, project %q, own %v", l, pr, a)
	}
	// Its new workspace counts it among the repositories that changed a
	// value, asked by its other account; the one it left doesn't.
	for owner, want := range map[string]string{"2001": "map[agents:[acme/app]]", "1002": "map[]"} {
		if c, err := db.ChangedBelow(ctx, levels.Ref{Kind: levels.Org, ID: OrgKey("github.com", owner)}); err != nil || fmt.Sprint(c) != want {
			t.Errorf("changed below %s's workspace: %v, %v; want %s", owner, c, err, want)
		}
	}
	if l, pr, _ := chain(api); l != "fabrikam-ready" || pr != "Web" {
		t.Errorf("the other account's repository: label %q, project %q", l, pr)
	}
	if v, _ := db.SettingsVersion(ctx); v == version {
		t.Error("the settings version didn't move: its repositories keep the rules they had")
	}
	if _, err := db.MoveWorkspaceSource(ctx, from.ID, to.ID, acme, by); !errors.Is(err, workspaces.ErrNotLinked) {
		t.Errorf("a second time: %v", err)
	}
	// Each workspace's history says it, and neither names the other.
	for id, other := range map[string]string{from.ID: "Northwind", to.ID: "FABRIKAM"} {
		list, err := db.AuditFor(ctx, levels.Ref{Kind: levels.Org, ID: id}, 5)
		if err != nil || len(list) == 0 || !strings.Contains(list[0].Summary, "another workspace") || strings.Contains(list[0].Summary, other) {
			t.Errorf("history of %s: %+v, %v", id, list, err)
		}
	}
}

// A workspace that is full takes no more, and the account stays.
func TestMoveWorkspaceSourceFull(t *testing.T) {
	t.Parallel()
	db, from, to, acme := moveSite(t)
	ctx := context.Background()
	if _, err := db.pool.Exec(ctx, `INSERT INTO workspace_sources (host, owner_id, org_id, linked_by_id, linked_by_login)
		SELECT 'github.com', (9000 + n)::text, $1, '', '' FROM generate_series(1, $2) n`, to.ID, workspaces.MaxAccounts); err != nil {
		t.Fatal(err)
	}
	if _, err := db.MoveWorkspaceSource(ctx, from.ID, to.ID, acme, workspaces.Person{}); !errors.Is(err, workspaces.ErrTooManyAccounts) {
		t.Errorf("into a full workspace: %v", err)
	}
	if in, _, _ := db.WorkspaceOfAccount(ctx, acme.Host, acme.OwnerID); in.ID != from.ID {
		t.Errorf("it moved to %+v", in)
	}
}

// Nobody of the old workspace gets into the new one with the account: a role,
// an open invite and a stop kept under the account's key stay with the
// workspace they were given on (#1199).
func TestMoveWorkspaceSourceKeepsRoles(t *testing.T) {
	t.Parallel()
	db, from, to, acme := moveSite(t)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)
	acmeKey, betaKey, zedKey := OrgKey("github.com", "1001"), OrgKey("github.com", "1002"), OrgKey("github.com", "2001")
	for _, g := range []Grant{
		testGrant(acmeKey, 7, "4242", GrantAdmin, t0),
		testGrant(betaKey, 7, "4242", GrantViewer, t0), // the higher one is kept
		testGrant(acmeKey, 8, "4343", GrantViewer, t0),
		testGrant(betaKey, 8, "4343", GrantMember, t0),
		testGrant(zedKey, 9, "4444", GrantMember, t0),
	} {
		if _, err := db.AddGrant(ctx, g, GrantOwner); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO grant_stops (level, level_id, account_id, by, at) VALUES ('org', $1, 7, '1', now())`, acmeKey); err != nil {
		t.Fatal(err)
	}
	var invite int64
	if err := db.pool.QueryRow(ctx, `INSERT INTO invites (level, level_id, role, token_hash, by, created, expires, address)
		VALUES ('org', $1, 'member', 'h', '1', now(), now() + interval '7 days', '\x01'::bytea) RETURNING id`, acmeKey).Scan(&invite); err != nil {
		t.Fatal(err)
	}
	if _, err := db.MoveWorkspaceSource(ctx, from.ID, to.ID, acme, workspaces.Person{ID: alice.ID, Login: alice.Login}); err != nil {
		t.Fatal(err)
	}
	role := func(account int64, key string) string {
		t.Helper()
		list, err := db.AccountGrants(ctx, account, []levels.Ref{{Kind: levels.Org, ID: key}})
		if err != nil {
			t.Fatal(err)
		}
		if len(list) == 0 {
			return ""
		}
		return list[0].Role
	}
	for _, c := range []struct {
		account  int64
		old, new string
	}{{7, GrantAdmin, ""}, {8, GrantMember, ""}, {9, "", GrantMember}} {
		if got := role(c.account, betaKey); got != c.old {
			t.Errorf("person %d in the old workspace: %q, want %q", c.account, got, c.old)
		}
		for _, key := range []string{acmeKey, zedKey, to.ID} {
			if got := role(c.account, key); got != c.new {
				t.Errorf("person %d in the new workspace (%s): %q, want %q", c.account, key, got, c.new)
			}
		}
	}
	var stops, level, seal string
	if err := db.pool.QueryRow(ctx, `SELECT string_agg(level_id, ',') FROM grant_stops`).Scan(&stops); err != nil || stops != betaKey {
		t.Errorf("the stop is under %q, %v; want %q", stops, err, betaKey)
	}
	if err := db.pool.QueryRow(ctx, `SELECT level_id, address_seal FROM invites WHERE id = $1`, invite).Scan(&level, &seal); err != nil || level != betaKey || seal != InviteAddressSealID(levels.Org, acmeKey) {
		t.Errorf("the invite is under %q, sealed for %q (%v)", level, seal, err)
	}
	// Its last account moved: the roles stay with the workspace itself.
	beta := workspaces.Account{Host: "github.com", OwnerID: "1002", Login: "beta"}
	if _, err := db.MoveWorkspaceSource(ctx, from.ID, to.ID, beta, workspaces.Person{}); err != nil {
		t.Fatal(err)
	}
	if role(7, betaKey) != "" || role(7, from.ID) != GrantAdmin {
		t.Errorf("after the last account: %q in the new workspace, %q in the old one", role(7, betaKey), role(7, from.ID))
	}
	if _, err := db.WorkspaceByID(ctx, from.ID); err != nil {
		t.Errorf("a workspace people set up: %v, want it kept", err)
	}
}

// The account's key goes with it, so its secrets still open, and what the
// other accounts sealed with that key is listed to be sealed again.
func TestMoveWorkspaceSourceKey(t *testing.T) {
	t.Parallel()
	db, from, to, acme := moveSite(t)
	ctx := context.Background()
	s := hostedTestSealer(t, orgKeysTestKey, db)
	sealed, err := s.SealOrg(ctx, "acme", "l-a", "a")
	if err != nil {
		t.Fatal(err)
	}
	other, err := s.SealOrg(ctx, "beta", "c-b", "b")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO connections (id, level, level_id, integration, repo, sealed_secret, added_by, at, changed) VALUES ('c-b', 'repo', 'beta/app', 'webhook', 'beta/app', $1, 'alice', now(), now())`, other); err != nil {
		t.Fatal(err)
	}
	if _, err := db.MoveWorkspaceSource(ctx, from.ID, to.ID, acme, workspaces.Person{}); err != nil {
		t.Fatal(err)
	}
	if got, err := hostedTestSealer(t, orgKeysTestKey, db).OpenContext(ctx, "l-a", sealed); err != nil || got != "a" {
		t.Errorf("its secret opens as %q, %v", got, err)
	}
	var mark string
	if err := db.pool.QueryRow(ctx, `SELECT org_id::text FROM org_keys WHERE id = $1`, hexKeyID(sealed)).Scan(&mark); err != nil || mark != to.ID {
		t.Errorf("its key is marked %q, %v; want %s", mark, err, to.ID)
	}
	if list, err := db.ServerSealedOrgSecrets(ctx, ServerSealedConnections, "", 10); err != nil || len(list) != 1 || list[0].ID != "c-b" {
		t.Errorf("to seal again: %+v, %v", list, err)
	}
}

// One Mergepace made by itself, which nobody set up, goes with its account:
// nobody could ever open it again.
func TestMoveWorkspaceSourceFromNewOne(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	to := testLinkedOrg(t, db, "Northwind", 2001, "zed")
	a, was := autoWorkspace(t, db, "100", "fabrikam-ios")
	if _, err := db.MoveWorkspaceSource(context.Background(), was.ID, to.ID, a, workspaces.Person{}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.WorkspaceByID(context.Background(), was.ID); !errors.Is(err, workspaces.ErrNotFound) {
		t.Errorf("the workspace it left: %v, want it gone", err)
	}
}
