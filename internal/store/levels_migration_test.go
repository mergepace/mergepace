package store

import (
	"context"
	"fmt"
	"github.com/mergepace/mergepace/internal/levels"
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"
)

// The levels migration applies on a fresh database and on one migrated up
// to the release before, keeping what was there; running it again changes
// nothing.
func TestLevelsMigration(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	t.Run("fresh", func(t *testing.T) {
		db := testDB(t)
		checkLevelsTables(t, db)
	})
	t.Run("migrated", func(t *testing.T) {
		db := emptyDB(t)
		before := fstest.MapFS{}
		names, _ := fs.Glob(migrations, "migrations/*.sql")
		found := false
		for _, n := range names {
			// 0158 moves what the levels tables hold: it comes with them,
			// and 0197 (which renames what 0158 makes) and 0212 and 0214 (whose rows
			// hang on it) with it, 0218 (which checks what they hold)
			// 0228 (a trigger on the accounts' names) and 0229 (whose
			// off switch hangs on a workspace).
			if strings.HasSuffix(n, "_levels.sql") || strings.HasSuffix(n, "_orgs_made_in_mergepace.sql") || n == workspacesMigration ||
				strings.Contains(n, "_host_connection") || n == dropProjectMigration || strings.Contains(n, "_account_rows_") ||
				strings.HasSuffix(n, "_weak_spots.sql") {
				found = true
				continue
			}
			b, _ := fs.ReadFile(migrations, n)
			before[n] = &fstest.MapFile{Data: b}
		}
		if !found {
			t.Fatal("no *_levels.sql migration")
		}
		if err := db.migrateFrom(ctx, before); err != nil {
			t.Fatal(err)
		}
		if _, err := db.pool.Exec(ctx, `INSERT INTO repo_settings (repo, settings, updated_at) VALUES ('fabrikam/app', '{"label":"ready"}', now())`); err != nil {
			t.Fatal(err)
		}
		if err := db.migrateFrom(ctx, migrations); err != nil {
			t.Fatal(err)
		}
		checkLevelsTables(t, db)
		var label string
		if err := db.pool.QueryRow(ctx, `SELECT settings->>'label' FROM repo_settings WHERE repo = 'fabrikam/app'`).Scan(&label); err != nil || label != "ready" {
			t.Fatalf("repo_settings row = %q, %v; want it kept", label, err)
		}
		if err := db.migrateFrom(ctx, migrations); err != nil {
			t.Fatalf("again: %v", err)
		}
		if v, _ := db.SettingsVersion(ctx); v != 0 {
			t.Fatalf("settings version = %d after running again, want 0", v)
		}
	})
}

// Migration 0096 notes the owner and name on the rows of repositories
// saved before it: from their project, else from the one-time copy's row
// and the owner's login; a row it can't place stays ”.
func TestLevelSettingsRowsMigration(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	p, err := db.MakeProject(ctx, "github.com", "100", "fabrikam", "Mobile app", alice)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AddRepo(ctx, p.ID, appRepo, alice); err != nil {
		t.Fatal(err)
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.pool.Exec(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	exec(`INSERT INTO host_owners (host, owner_id, owner_login) VALUES ('github.com', '100', 'fabrikam') ON CONFLICT (host, owner_id) DO UPDATE SET owner_login = 'fabrikam'`)
	exec(`INSERT INTO levels_copy_tries (repo, host, repo_id, copied_at) VALUES ('fabrikam/web', 'github.com', '201', now())`)
	// The owner's login in another case still finds its organization.
	exec(`INSERT INTO levels_copy_tries (repo, host, repo_id, copied_at) VALUES ('FABRIKAM/Docs', 'github.com', '202', now())`)
	for _, k := range []string{"github.com:200", "github.com:201", "github.com:202", "github.com:999"} {
		exec(`INSERT INTO level_settings (level_kind, level_key, setting, value, version) VALUES ('repo', $1, 'label', '"x"', 1)`, k)
	}
	sql, err := oldMigration("migrations/0096_level_settings_rows_levels.sql")
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		exec(string(sql))
	}
	for k, want := range map[string]string{"github.com:200": "100 fabrikam/app", "github.com:201": "100 fabrikam/web", "github.com:202": "100 FABRIKAM/Docs", "github.com:999": " "} {
		var owner, name string
		if err := db.pool.QueryRow(ctx, `SELECT owner_id, repo_name FROM level_settings WHERE level_kind = 'repo' AND level_key = $1`, k).Scan(&owner, &name); err != nil {
			t.Fatal(err)
		}
		if got := owner + " " + name; got != want {
			t.Errorf("%s: %q, want %q", k, got, want)
		}
	}
}

// Migration 0099 notes the owner on the rows of repositories in no
// project saved before #3020 (#3030), so a lock at their organization
// lists them: from the owner the repository's other rows note, or the
// owner's login in a name Mergepace knows for it. A row it can't place,
// or that two owners claim, stays as it is; nothing else changes.
func TestLevelSettingsOwnerFillMigration(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.pool.Exec(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	exec(`INSERT INTO host_owners (host, owner_id, owner_login) VALUES ('github.com', '100', 'fabrikam'), ('github.com', '300', 'other'),
		('github.com', '400', 'dup'), ('github.com', '401', 'DUP')`)
	mode := []Change{{Setting: levels.Mode, Op: SetValue, Value: "watch_only"}}
	// Saved as before #3020: a repository in no project gets no owner.
	if _, err := db.SaveAsServer(ctx, repoRef(webRepo), mode); err != nil {
		t.Fatal(err)
	}
	// Saved with no name either; its saved settings know it.
	exec(`INSERT INTO repo_settings (repo, settings, updated_at, host, repo_id) VALUES ('fabrikam/api', '{}', now(), 'github.com', '210')`)
	// Another of its rows notes its owner.
	known := Repository{Host: "github.com", OwnerID: "100", RepoID: "211", OwnerLogin: "fabrikam", Name: "fabrikam/known"}
	if _, err := db.SaveRepoAsServer(ctx, known, mode); err != nil {
		t.Fatal(err)
	}
	// Unknown owner; two owners (its name's, and where it moved to); a
	// login two organizations share.
	exec(`INSERT INTO moved_repos (host, repo_id, owner) VALUES ('github.com', '212', 'other')`)
	for k, name := range map[string]string{"github.com:210": "", "github.com:211": "", "github.com:999": "nobody/x",
		"github.com:212": "fabrikam/old", "github.com:213": "dup/y"} {
		exec(`INSERT INTO level_settings (level_kind, level_key, setting, value, version, repo_name) VALUES ('repo', $1, 'label', '"x"', 1, $2)`, k, name)
	}
	// The organization's own row has no owner noted, and keeps none.
	if _, err := db.Save(ctx, orgRef(webRepo), alice, mode); err != nil {
		t.Fatal(err)
	}
	below := func() string {
		t.Helper()
		b, err := db.LevelsBelow(ctx, orgRef(webRepo), levels.Mode)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, v := range b.Values {
			got = append(got, v.Level.Name)
		}
		return fmt.Sprint(got)
	}
	if got := below(); got != "[fabrikam/known]" {
		t.Fatalf("below the organization before: %s, want only fabrikam/known", got)
	}
	rows := func() map[string]string {
		t.Helper()
		r, err := db.pool.Query(ctx, `SELECT level_kind || ' ' || level_key || ' ' || setting, (to_jsonb(l) - 'owner_id' - 'repo_name')::text, owner_id || ' ' || repo_name
			FROM level_settings l`)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		out := map[string]string{}
		for r.Next() {
			var k, rest, owner string
			if err := r.Scan(&k, &rest, &owner); err != nil {
				t.Fatal(err)
			}
			out[k] = rest + " | " + owner
		}
		return out
	}
	before := rows()
	sql, err := oldMigration("migrations/0099_level_settings_owner_fill_levels.sql")
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		exec(string(sql))
	}
	if got := below(); got != "[fabrikam/known fabrikam/web]" {
		t.Errorf("below the organization after: %s, want fabrikam/known and fabrikam/web", got)
	}
	filled := map[string]string{
		"repo github.com:201 mode":  "100 fabrikam/web",
		"repo github.com:210 label": "100 fabrikam/api",
		"repo github.com:211 label": "100 fabrikam/known",
	}
	after := rows()
	if len(after) != len(before) {
		t.Fatalf("%d rows after, %d before", len(after), len(before))
	}
	for k, was := range before {
		want := was
		if owner, ok := filled[k]; ok {
			want = was[:strings.LastIndex(was, " | ")] + " | " + owner
		}
		if after[k] != want {
			t.Errorf("%s:\n got %s\nwant %s", k, after[k], want)
		}
	}
	for k := range filled {
		if _, ok := before[k]; !ok {
			t.Errorf("no row %s", k)
		}
	}
}
