package store

import (
	"context"
	"errors"
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/mergepace/mergepace/internal/workspaces"
)

// workspacesMigration is migration 0197's file name: orgs becomes
// workspaces, org_links becomes workspace_sources.
const workspacesMigration = "migrations/0197_workspaces.sql"

// migrationsBefore is the embedded migrations that come before name, for
// a test of an older migration on the tables as they were named then.
func migrationsBefore(name string) fstest.MapFS {
	before := fstest.MapFS{}
	names, _ := fs.Glob(migrations, "migrations/*.sql")
	for _, n := range names {
		if n >= name {
			continue
		}
		b, _ := fs.ReadFile(migrations, n)
		before[n] = &fstest.MapFile{Data: b}
	}
	return before
}

// The rename (#231): organizations and their links made before it are the
// workspaces and connected sources after it, with their constraints,
// indexes and the login lookup working on the new names; running it again
// changes nothing.
func TestWorkspacesMigration(t *testing.T) {
	t.Parallel()
	db := emptyDB(t)
	ctx := context.Background()
	if err := db.migrateFrom(ctx, migrationsBefore(workspacesMigration)); err != nil {
		t.Fatal(err)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	const id = "01900000-0000-7000-8000-0000000000b1"
	exec(`INSERT INTO host_owners (host, owner_id, owner_login, kind) VALUES ('github.com', '100', 'fabrikam', 'organization')`)
	exec(`INSERT INTO orgs (id, name, slug, made_by_id, made_by_login) VALUES ($1, 'FABRIKAM', 'fabrikam', '42', 'alex')`, id)
	exec(`INSERT INTO org_links (host, owner_id, org_id) VALUES ('github.com', '100', $1)`, id)
	exec(`INSERT INTO projects (id, host, owner_id, name, org_id) VALUES ('01900000-0000-7000-8000-0000000000b2', 'github.com', '100', 'Web', $1)`, id)

	if err := db.migrateFrom(ctx, migrations); err != nil {
		t.Fatal(err)
	}
	snapshot := func() string {
		t.Helper()
		var b strings.Builder
		for _, q := range []string{
			`SELECT id::text || name || slug || made_by_login FROM workspaces ORDER BY id`,
			`SELECT host || owner_id || org_id::text FROM workspace_sources ORDER BY host, owner_id`,
			`SELECT id::text || coalesce(org_id::text, '-') FROM projects ORDER BY id`,
			`SELECT coalesce(org_id_of_login('fabrikam')::text, '-')`,
			// The old names are gone, and the constraints and indexes carry the new ones.
			`SELECT coalesce(to_regclass('orgs')::text, '-') || coalesce(to_regclass('org_links')::text, '-')`,
			`SELECT conname FROM pg_constraint WHERE conrelid IN ('workspaces'::regclass, 'workspace_sources'::regclass) ORDER BY 1`,
			`SELECT indexname FROM pg_indexes WHERE tablename IN ('workspaces', 'workspace_sources') ORDER BY 1`,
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
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
			b.WriteString("--\n")
		}
		return b.String()
	}
	want := id + "FABRIKAMfabrikamalex\n--\n" +
		"github.com100" + id + "\n--\n" +
		"01900000-0000-7000-8000-0000000000b2" + id + "\n--\n" +
		id + "\n--\n" +
		"--\n--\n" +
		"workspace_sources_org_id_fkey\nworkspace_sources_pkey\nworkspaces_name_check\nworkspaces_pkey\nworkspaces_slug_check\n--\n" +
		"workspace_sources_level_key\nworkspace_sources_pkey\nworkspace_sources_workspace\nworkspaces_name\nworkspaces_pkey\nworkspaces_slug\n--\n"
	first := snapshot()
	if first != want {
		t.Fatalf("after the rename:\n%s\nwant\n%s", first, want)
	}
	// The store reads the workspace through its new tables.
	o, ok, err := db.WorkspaceOfAccount(ctx, "github.com", "100")
	if err != nil || !ok || o.ID != id || o.Name != "FABRIKAM" || o.Slug != "fabrikam" {
		t.Fatalf("WorkspaceOfAccount = %+v, %v, %v", o, ok, err)
	}
	// A second workspace with the same name is still refused.
	if _, err := db.MakeWorkspace(ctx, "fabrikam", "fabrikam-2", workspaces.Person{}); !errors.Is(err, workspaces.ErrNameTaken) {
		t.Fatalf("a second FABRIKAM: %v, want ErrNameTaken", err)
	}

	// Running it again changes nothing.
	sql, err := fs.ReadFile(migrations, workspacesMigration)
	if err != nil {
		t.Fatal(err)
	}
	exec(string(sql))
	if again := snapshot(); again != first {
		t.Fatalf("running it again changed:\n%s\nto\n%s", first, again)
	}
}
