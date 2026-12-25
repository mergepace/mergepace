package store

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/workspaces"
)

// orgsMigration is migration 0158's file name.
const orgsMigration = "migrations/0158_orgs_made_in_mergepace.sql"

// The move of today's data (orgs design, "Moving today's data"): one
// organization for each code account, named after its login, linked to
// it, its projects, settings (versions and history) and keys moved to it;
// every secret still opens; running it again changes nothing.
// oldOrgKeys are the organizations' keys as they were found before
// migration 0158: by login alone.
type oldOrgKeys struct{ db *DB }

func (k oldOrgKeys) OrgKey(ctx context.Context, org string) (string, []byte, bool, error) {
	var id string
	var w []byte
	err := k.db.pool.QueryRow(ctx, `SELECT id, wrapped FROM org_keys WHERE org = $1`, org).Scan(&id, &w)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil, false, nil
	}
	return id, w, err == nil, err
}

func (k oldOrgKeys) OrgKeyByID(ctx context.Context, id string) ([]byte, bool, error) {
	return k.db.OrgKeyByID(ctx, id)
}

func (k oldOrgKeys) AddOrgKey(ctx context.Context, org, id string, w []byte) (string, []byte, error) {
	if _, err := k.db.pool.Exec(ctx, `INSERT INTO org_keys (id, org, wrapped) VALUES ($1, $2, $3)`, id, org, w); err != nil {
		return "", nil, err
	}
	return id, w, nil
}

func TestOrgsMigration(t *testing.T) {
	t.Parallel()
	db := emptyDB(t)
	ctx := context.Background()
	before := fstest.MapFS{}
	names, _ := fs.Glob(migrations, "migrations/*.sql")
	for _, n := range names {
		if n >= orgsMigration {
			continue
		}
		b, _ := fs.ReadFile(migrations, n)
		before[n] = &fstest.MapFile{Data: b}
	}
	if err := db.migrateFrom(ctx, before); err != nil {
		t.Fatal(err)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	// Today's data: code accounts in the old orgs table (two hosts'
	// accounts share a login, one has no login yet), a project of fabrikam's
	// and one of an account known only from it, settings at fabrikam's level
	// (version 3, with history) and at an account known only from them.
	exec(`INSERT INTO orgs (host, owner_id, owner_login, kind) VALUES
		('github.com', '100', 'fabrikam', 'organization'), ('github.com', '300', 'Acme', 'organization'),
		('gitlab.example.com', '9', 'acme', 'organization'), ('github.com', '400', '', 'account')`)
	exec(`INSERT INTO projects (id, host, owner_id, name) VALUES
		('01900000-0000-7000-8000-000000000001', 'github.com', '100', 'Web'),
		('01900000-0000-7000-8000-000000000002', 'github.com', '500', 'Mobile')`)
	exec(`INSERT INTO project_repos (host, repo_id, project_id, repo_name) VALUES ('github.com', '200', '01900000-0000-7000-8000-000000000001', 'fabrikam/app')`)
	exec(`INSERT INTO level_settings (level_kind, level_key, setting, value, lock, version) VALUES
		('org', 'github.com:100', 'label', '"ready"', 'locked', 3),
		('org', 'github.com:600', 'claim_minutes', '45', 'open', 1),
		('project', '01900000-0000-7000-8000-000000000001', 'label', '"web"', 'open', 1),
		('repo', 'github.com:200', 'label', '"app"', 'open', 2)`)
	exec(`INSERT INTO level_settings_history (level_kind, level_key, setting, version, value_before, by_login, summary) VALUES
		('org', 'github.com:100', 'label', 2, '"todo"', 'alice', 'Task label: todo.'),
		('org', 'github.com:100', 'label', 3, '"doing"', 'alice', 'Task label: doing.')`)
	exec(`INSERT INTO levels_migration (one, done_at, rows_copied) VALUES (true, now(), 4)`)
	exec(`INSERT INTO org_repos (repo, org, taken) VALUES ('fabrikam/app', 'fabrikam', now()), ('acme/api', 'acme', now())`)
	// A secret sealed with fabrikam's key before the move.
	// The keys are found by login alone before it (oldOrgKeys): the
	// organizations they are found through now don't exist yet.
	old, err := secret.NewSealer(orgKeysTestKey)
	if err != nil {
		t.Fatal(err)
	}
	old.UseOrgKeys(oldOrgKeys{db}, true)
	sealed, err := old.SealOrg(ctx, "fabrikam", "l-app", "s3cret")
	if err != nil {
		t.Fatal(err)
	}

	// Up to the move (and no further: the rename to workspaces comes later,
	// migration 0197, and running 0158 again only makes sense before it).
	if err := db.migrateFrom(ctx, migrationsBefore(workspacesMigration)); err != nil {
		t.Fatal(err)
	}

	// Running it again changes nothing.
	snapshot := func() string {
		t.Helper()
		var b strings.Builder
		for _, q := range []string{
			`SELECT id::text || name || slug FROM orgs ORDER BY id`,
			`SELECT host || owner_id || org_id::text FROM org_links ORDER BY host, owner_id`,
			`SELECT id::text || coalesce(org_id::text, '-') FROM projects ORDER BY id`,
			`SELECT level_kind || level_key || setting || version FROM level_settings ORDER BY 1`,
			`SELECT level_kind || level_key || setting || version FROM level_settings_history ORDER BY 1`,
			`SELECT org || coalesce(org_id::text, '-') FROM org_keys ORDER BY org`,
			`SELECT repo || coalesce(org_id::text, '-') FROM org_repos ORDER BY repo`,
			`SELECT orgs_moved_at::text FROM levels_migration`,
		} {
			rows, err := db.pool.Query(ctx, q)
			if err != nil {
				t.Fatal(err)
			}
			for rows.Next() {
				var s string
				if err := rows.Scan(&s); err != nil {
					t.Fatal(err)
				}
				b.WriteString(s + "\n")
			}
			b.WriteString("--\n")
		}
		return b.String()
	}
	was := snapshot()
	sql, err := fs.ReadFile(migrations, orgsMigration)
	if err != nil {
		t.Fatal(err)
	}
	exec(string(sql))
	if now := snapshot(); now != was {
		t.Fatalf("running the move again changed:\n%s\nto\n%s", was, now)
	}

	// Then the rest: the rename to workspaces keeps everything below.
	if err := db.migrateFrom(ctx, migrations); err != nil {
		t.Fatal(err)
	}

	type made struct{ host, owner, name, slug string }
	want := []made{
		{"github.com", "100", "fabrikam", "fabrikam"},
		{"github.com", "300", "Acme", "acme"},
		{"github.com", "400", "github.com 400", "github-com-400"},
		{"github.com", "500", "github.com 500", "github-com-500"},
		{"github.com", "600", "github.com 600", "github-com-600"},
		// Another host's account with the same login: its host after it.
		{"gitlab.example.com", "9", "acme (gitlab.example.com 2)", "acme-2"},
	}
	rows, err := db.pool.Query(ctx, `SELECT l.host, l.owner_id, o.name, o.slug FROM workspace_sources l JOIN workspaces o ON o.id = l.org_id ORDER BY l.host, l.owner_id`)
	if err != nil {
		t.Fatal(err)
	}
	var got []made
	for rows.Next() {
		var m made
		if err := rows.Scan(&m.host, &m.owner, &m.name, &m.slug); err != nil {
			t.Fatal(err)
		}
		got = append(got, m)
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("organizations made:\n got %v\nwant %v", got, want)
	}
	var n int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM workspaces`).Scan(&n); err != nil || n != len(want) {
		t.Fatalf("%d organizations, %v; want one per code account", n, err)
	}
	fabrikam, ok, err := db.WorkspaceOfAccount(ctx, "github.com", "100")
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	// /w/fabrikam keeps working.
	if o, moved, err := db.WorkspaceBySlug(ctx, "fabrikam", time.Now()); err != nil || moved || o.ID != fabrikam.ID {
		t.Fatalf("/w/fabrikam = %+v, %v, %v", o, moved, err)
	}
	// Today's code account rows are kept, renamed.
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM host_owners`).Scan(&n); err != nil || n != 4 {
		t.Fatalf("host_owners has %d rows, %v; want the 4 orgs rows", n, err)
	}
	// Projects are in their code account's organization.
	var pOrg string
	if err := db.pool.QueryRow(ctx, `SELECT org_id::text FROM projects WHERE id = '01900000-0000-7000-8000-000000000001'`).Scan(&pOrg); err != nil || pOrg != fabrikam.ID {
		t.Fatalf("project Web is in %q, %v; want %s", pOrg, err, fabrikam.ID)
	}
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM projects WHERE org_id IS NULL`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("%d projects in no organization, %v", n, err)
	}
	// Settings and their versions and history are kept, under the
	// organization's ID, and read as before.
	c, err := db.ReadChain(ctx, appRepo)
	if err != nil {
		t.Fatal(err)
	}
	if e := c.Org.Level.Settings[levels.Label]; e.Value != "ready" || e.Lock != levels.Locked || c.Org.Version(levels.Label) != 3 {
		t.Fatalf("fabrikam's label after the move = %+v version %d; want ready, locked, 3", e, c.Org.Version(levels.Label))
	}
	// The project's label is set by the workspace on its repository now
	// (migration 0216, #326), next to the repository's own.
	if e := c.Repo.Level.Settings[levels.Label].Workspace; e == nil || e.Value != "web" || e.CopiedFrom == nil || e.CopiedFrom.ID != c.Project.ID {
		t.Fatalf("project label on the repository = %+v", e)
	}
	if n := countRows(t, db, `SELECT count(*) FROM level_settings WHERE level_kind = 'project'`); n != 0 {
		t.Fatalf("projects still hold %d values", n)
	}
	// Its own value stays; its version moves on once, with the copy.
	if e := c.Repo.Level.Settings[levels.Label]; e.Value != "app" || c.Repo.Version(levels.Label) != 3 {
		t.Fatalf("repository label = %+v", e)
	}
	h, err := db.History(ctx, orgRef(appRepo), levels.Label)
	if err != nil || len(h) != 2 || h[0].Version != 3 || h[0].ValueBefore != "doing" {
		t.Fatalf("history = %+v, %v; want both entries kept", h, err)
	}
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM level_settings WHERE level_kind = 'org' AND level_key LIKE '%:%'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("%d organization rows still keyed by a code account, %v", n, err)
	}
	oc, err := db.ReadOrgChain(ctx, "github.com", "600", "")
	if err != nil || oc.Org.Level.Settings[levels.ClaimMinutes].Value != 45 {
		t.Fatalf("settings of an account known only from them = %+v, %v", oc.Org, err)
	}
	// The moved settings keep their version: a save over it needs it.
	if _, err := db.SetSetting(ctx, orgRef(appRepo), alice, levels.Label, "go", 2, "Task label: go."); !errors.As(err, new(*ConflictError)) {
		t.Fatalf("save over an old version: %v, want a conflict", err)
	}
	if _, err := db.SetSetting(ctx, orgRef(appRepo), alice, levels.Label, "go", 3, "Task label: go."); err != nil {
		t.Fatal(err)
	}
	// Keys and places carry their organization; a login two hosts share
	// gets none (which one it is can't be told).
	var keyOrg, appOrg string
	var acmeOrg *string
	if err := db.pool.QueryRow(ctx, `SELECT coalesce(org_id::text, '') FROM org_keys WHERE org = 'fabrikam'`).Scan(&keyOrg); err != nil || keyOrg != fabrikam.ID {
		t.Fatalf("fabrikam's key is marked %q, %v", keyOrg, err)
	}
	if err := db.pool.QueryRow(ctx, `SELECT coalesce(org_id::text, '') FROM org_repos WHERE repo = 'fabrikam/app'`).Scan(&appOrg); err != nil || appOrg != fabrikam.ID {
		t.Fatalf("fabrikam/app's place is marked %q, %v", appOrg, err)
	}
	if err := db.pool.QueryRow(ctx, `SELECT org_id::text FROM org_repos WHERE repo = 'acme/api'`).Scan(&acmeOrg); err != nil || acmeOrg != nil {
		t.Fatalf("a place of a login two hosts share is marked %v, %v", acmeOrg, err)
	}
	// A place taken after the move gets its organization too.
	exec(`INSERT INTO org_repos (repo, org, taken) VALUES ('fabrikam/web', 'fabrikam', now())`)
	if err := db.pool.QueryRow(ctx, `SELECT coalesce(org_id::text, '') FROM org_repos WHERE repo = 'fabrikam/web'`).Scan(&appOrg); err != nil || appOrg != fabrikam.ID {
		t.Fatalf("a new place is marked %q, %v", appOrg, err)
	}
	// Every secret still opens, with a sealer that has nothing cached.
	if plain, err := hostedTestSealer(t, orgKeysTestKey, db).OpenContext(ctx, "l-app", sealed); err != nil || plain != "s3cret" {
		t.Fatalf("secret after the move = %q, %v", plain, err)
	}
	var moved bool
	if err := db.pool.QueryRow(ctx, `SELECT orgs_moved_at IS NOT NULL FROM levels_migration`).Scan(&moved); err != nil || !moved {
		t.Fatalf("move recorded: %v, %v", moved, err)
	}

}

// A code account is linked to at most one organization: the database
// refuses a second link, whatever writes it.
func TestOrgLinkOnePerAccount(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	a, err := db.MakeWorkspace(ctx, "FABRIKAM", "fabrikam", workspaces.Person{ID: alice.ID, Login: alice.Login})
	if err != nil {
		t.Fatal(err)
	}
	b, err := db.MakeWorkspace(ctx, "Acme", "acme", workspaces.Person{ID: alice.ID, Login: alice.Login})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO workspace_sources (host, owner_id, org_id) VALUES ('github.com', '100', $1)`, a.ID); err != nil {
		t.Fatal(err)
	}
	_, err = db.pool.Exec(ctx, `INSERT INTO workspace_sources (host, owner_id, org_id) VALUES ('github.com', '100', $1)`, b.ID)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23505" {
		t.Fatalf("a second link of one code account: %v, want a unique violation", err)
	}
	if err := db.LinkWorkspaceSource(ctx, b.ID, workspaces.Account{Host: "github.com", OwnerID: "100"}, workspaces.Person{}); !errors.Is(err, workspaces.ErrLinkedElsewhere) {
		t.Fatalf("LinkWorkspaceSource to a second organization: %v", err)
	}
}

// A save at a code account's level with no organization makes one, named
// after its login, and writes no code account row (only the code host
// does); reading before it finds nothing set.
func TestSaveMakesOrg(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	c, err := db.ReadChain(ctx, appRepo)
	if err != nil || len(c.Org.Level.Settings) != 0 {
		t.Fatalf("before any save: %+v, %v", c.Org, err)
	}
	if _, ok, _ := db.WorkspaceOfAccount(ctx, appRepo.Host, appRepo.OwnerID); ok {
		t.Fatal("reading made an organization")
	}
	if _, err := db.SetSetting(ctx, orgRef(appRepo), alice, levels.Label, "ready", 0, "Task label: ready."); err != nil {
		t.Fatal(err)
	}
	o, ok, err := db.WorkspaceOfAccount(ctx, appRepo.Host, appRepo.OwnerID)
	if err != nil || !ok || o.Name != "fabrikam" || o.Slug != "fabrikam" || o.MadeBy != (workspaces.Person{}) {
		t.Fatalf("organization made by the save = %+v, %v, %v", o, ok, err)
	}
	var n int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM host_owners`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("%d code account rows, %v; want none", n, err)
	}
	var key string
	if err := db.pool.QueryRow(ctx, `SELECT level_key FROM level_settings WHERE level_kind = 'org'`).Scan(&key); err != nil || key != o.ID {
		t.Fatalf("saved under %q, %v; want the organization's ID %s", key, err, o.ID)
	}
	c, err = db.ReadChain(ctx, appRepo)
	if err != nil || c.Org.Level.Settings[levels.Label].Value != "ready" || c.Org.Level.Ref.ID != OrgKey(appRepo.Host, appRepo.OwnerID) {
		t.Fatalf("after the save: %+v, %v", c.Org, err)
	}
	// A second code account with the same login (another host) gets an
	// organization of its own.
	other := levels.Ref{Kind: levels.Org, ID: OrgKey("gitlab.example.com", "9"), Name: "fabrikam"}
	if _, err := db.SetSetting(ctx, other, alice, levels.Label, "x", 0, "Task label: x."); err != nil {
		t.Fatal(err)
	}
	o2, _, err := db.WorkspaceOfAccount(ctx, "gitlab.example.com", "9")
	if err != nil || o2.ID == o.ID || o2.Name != "fabrikam (gitlab.example.com 2)" || o2.Slug != "fabrikam-2" {
		t.Fatalf("second organization = %+v, %v", o2, err)
	}
}

// An account with no usable login is named after its host and ID, cut by
// characters and trimmed, as migration 0159 names it: a 60th character
// that is a space is dropped, and a host that isn't ASCII isn't cut in
// the middle of a character.
func TestEnsureOrgFallbackName(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	for _, c := range []struct{ host, want string }{
		{strings.Repeat("h", 59), strings.Repeat("h", 59)},
		{"a" + strings.Repeat("é", 70), "a" + strings.Repeat("é", 59)},
	} {
		tx, err := db.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		id, err := ensureWorkspace(ctx, tx, c.host, "7", "")
		if err != nil {
			t.Fatalf("host %q: %v", c.host, err)
		}
		var name string
		if err := tx.QueryRow(ctx, `SELECT name FROM workspaces WHERE id = $1`, id).Scan(&name); err != nil {
			t.Fatal(err)
		}
		if name != c.want || !utf8.ValidString(name) {
			t.Errorf("host %q: name %q, want %q", c.host, name, c.want)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
}

// A name with spaces around it counts as taken when its trimmed name is
// (whatever the letter case).
func TestFreeNameTrimmed(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	if _, err := db.pool.Exec(ctx, `INSERT INTO workspaces (id, name, slug) VALUES (gen_random_uuid(), 'Acme', 'acme')`); err != nil {
		t.Fatal(err)
	}
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	got, err := freeName(ctx, tx, " acme ", "h.example")
	if err != nil || got != "acme (h.example 2)" {
		t.Fatalf("freeName = %q, %v; want the second name", got, err)
	}
}

// WorkspacesMadeWithNoAccount lists, by name, the organizations one person made
// that have no code account linked: not another person's, and one with
// a code account only once it is unlinked.
func TestOrgsMadeWithNoAccount(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	me := workspaces.Person{ID: alice.ID, Login: alice.Login}
	mk := func(name, slug string, by workspaces.Person) workspaces.Workspace {
		t.Helper()
		o, err := db.MakeWorkspace(ctx, name, slug, by)
		if err != nil {
			t.Fatal(err)
		}
		return o
	}
	mk("beta", "beta", me)
	mk("Alpha", "alpha", me)
	linked := mk("Linked", "linked", me)
	mk("Bob's", "bobs", workspaces.Person{ID: bob.ID, Login: bob.Login})
	acct := workspaces.Account{Host: "github.com", OwnerID: "100"}
	if err := db.LinkWorkspaceSource(ctx, linked.ID, acct, workspaces.Person{}); err != nil {
		t.Fatal(err)
	}
	names := func(limit int) string {
		t.Helper()
		list, err := db.WorkspacesMadeWithNoAccount(ctx, me.ID, limit)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, o := range list {
			out = append(out, o.Name)
		}
		return strings.Join(out, ", ")
	}
	if got := names(10); got != "Alpha, beta" {
		t.Errorf("listed %q, want Alpha, beta", got)
	}
	if got := names(1); got != "Alpha" {
		t.Errorf("limit 1: %q, want Alpha", got)
	}
	if err := db.UnlinkWorkspaceSource(ctx, linked.ID, acct, workspaces.Person{}); err != nil {
		t.Fatal(err)
	}
	if got := names(10); got != "Alpha, beta, Linked" {
		t.Errorf("after unlinking: %q, want Alpha, beta, Linked", got)
	}
	if list, err := db.WorkspacesMadeWithNoAccount(ctx, "", 10); err != nil || len(list) != 0 {
		t.Errorf("no maker: %v %v, want none", list, err)
	}
}
