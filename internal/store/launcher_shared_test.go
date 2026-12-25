package store

import (
	"context"
	"errors"
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/launcher"
)

// workspaceLaunchersMigration is migration 0213's file name.
const workspaceLaunchersMigration = "migrations/0213_workspace_launchers.sql"

// The fixed data of the shared launcher tests: the code account acme
// (github.com:1) with project One holding acme/app (7), acme/web (8) and
// acme/api (9). One has two launchers, l-one-run and l-one-paused (paused
// at its level), a locked launcher list and a connection (c-one); acme/web
// paused l-one-run for itself; acme/app has a launcher of its own. Project
// Two was deleted before: its launcher l-two-gone stayed, paused and
// without a secret, for "Undo the delete".
var (
	sharedLApp = LauncherRepo{Name: "acme/app", Host: "github.com", RepoID: "7"}
	sharedLWeb = LauncherRepo{Name: "acme/web", Host: "github.com", RepoID: "8"}
	sharedLAPI = LauncherRepo{Name: "acme/api", Host: "github.com", RepoID: "9"}
	sharedLNew = LauncherRepo{Name: "acme/new", Host: "github.com", RepoID: "10"}
)

// sharedConnSealed is c-one's sealed secret, bound to its ID.
func sharedConnSealed(t *testing.T) []byte {
	t.Helper()
	s, err := secret.NewSealer("0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	return s.Seal("c-one", `{"token":"x"}`)
}

// seedSharedLaunchers saves the fixed data before migration 0213.
func seedSharedLaunchers(t *testing.T, db *DB) {
	t.Helper()
	ctx := context.Background()
	for _, l := range []launcher.Launcher{
		testLauncher(t, "l-one-run", "acme"), testLauncher(t, "l-one-paused", "acme"), testLauncher(t, "l-two-gone", "acme"),
	} {
		l.Host, l.Level, l.LevelKey = "github.com", launcher.LevelOrg, "github.com:1"
		if err := db.AddLauncher(ctx, l); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.AddLauncher(ctx, testLauncher(t, "l-app-own", "acme/app")); err != nil {
		t.Fatal(err)
	}
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO host_owners (host, owner_id, owner_login) VALUES ('github.com', '1', 'acme')`, nil},
		{`INSERT INTO projects (id, host, owner_id, name) VALUES ($1, 'github.com', '1', 'One')`, []any{projectOne}},
		{`INSERT INTO deleted_projects (id, host, owner_id, name, made_at, deleted_at) VALUES ($1, 'github.com', '1', 'Two', now(), now())`, []any{projectTwo}},
		{`INSERT INTO project_repos (host, repo_id, project_id, repo_name) VALUES
			('github.com', '7', $1, 'acme/app'), ('github.com', '8', $1, 'acme/web'), ('github.com', '9', $1, 'acme/api')`, []any{projectOne}},
		{`UPDATE launchers SET level_kind = 'project', level_key = $1 WHERE id IN ('l-one-run', 'l-one-paused')`, []any{projectOne}},
		{`UPDATE launchers SET paused = true WHERE id = 'l-one-paused'`, nil},
		{`UPDATE launchers SET level_kind = 'project', level_key = $1, paused = true WHERE id = 'l-two-gone'`, []any{projectTwo}},
		{`DELETE FROM connections WHERE launcher_id = 'l-two-gone'`, nil},
		{`INSERT INTO launcher_paused_here (repo_key, launcher_id, paused_by) VALUES ('github.com:8', 'l-one-run', 'octo')`, nil},
		{`INSERT INTO level_settings (level_kind, level_key, setting, lock, version) VALUES ('project', $1, 'launchers', 'locked', 2)`, []any{projectOne}},
		{`INSERT INTO connections (id, level, level_id, integration, sealed_secret, added_by, at, changed)
			VALUES ('c-one', 'project', $1, 'tracker', $2, 'octo', now(), now())`, []any{projectOne, sharedConnSealed(t)}},
	} {
		if _, err := db.pool.Exec(ctx, q.sql, q.args...); err != nil {
			t.Fatalf("%s: %v", q.sql, err)
		}
	}
}

// migratedSharedLaunchers is a database with the fixed data, migrated.
func migratedSharedLaunchers(t *testing.T) *DB {
	t.Helper()
	db := emptyDB(t)
	ctx := context.Background()
	if err := db.migrateFrom(ctx, migrationsBefore(workspaceLaunchersMigration)); err != nil {
		t.Fatal(err)
	}
	seedSharedLaunchers(t, db)
	if err := db.migrateFrom(ctx, migrations); err != nil {
		t.Fatal(err)
	}
	return db
}

// sealedOf is the sealed secret saved for the connection id, as bytes.
func sealedOf(t *testing.T, db *DB, q string) string {
	t.Helper()
	var b []byte
	if err := db.pool.QueryRow(context.Background(), q).Scan(&b); err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Migration 0213 on fixed data: project One's launchers become one record
// each, shared by its three repositories, with their secrets as they were;
// its lock goes to each repository; its connection becomes one shared by
// them; the deleted project's launcher goes; each moved value writes one
// history entry; and running it again changes nothing.
func TestWorkspaceLaunchersMigration(t *testing.T) {
	t.Parallel()
	db := emptyDB(t)
	ctx := context.Background()
	if err := db.migrateFrom(ctx, migrationsBefore(workspaceLaunchersMigration)); err != nil {
		t.Fatal(err)
	}
	seedSharedLaunchers(t, db)
	const launcherSecret = `SELECT sealed_secret FROM connections WHERE launcher_id = 'l-one-run'`
	const connSecret = `SELECT sealed_secret FROM connections WHERE id = 'c-one'`
	runSecret, oneSecret := sealedOf(t, db, launcherSecret), sealedOf(t, db, connSecret)
	sql, err := fs.ReadFile(migrations, workspaceLaunchersMigration)
	if err != nil {
		t.Fatal(err)
	}
	version0, err := db.SettingsVersion(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for run := 1; run <= 2; run++ {
		if _, err := db.pool.Exec(ctx, string(sql)); err != nil {
			t.Fatalf("run %d: %v", run, err)
		}
		for _, c := range []struct{ what, q, want string }{
			{"launchers", `SELECT id || '=' || level_kind || ':' || level_key || ':' || paused FROM launchers ORDER BY 1`,
				"l-app-own=repo::false l-one-paused=shared:github.com:1:true l-one-run=shared:github.com:1:false"},
			{"shared with", `SELECT launcher_id || '=' || repo_id || ':' || repo_name FROM launcher_repos ORDER BY 1`,
				"l-one-paused=7:acme/app l-one-paused=8:acme/web l-one-paused=9:acme/api l-one-run=7:acme/app l-one-run=8:acme/web l-one-run=9:acme/api"},
			{"paused here", `SELECT repo_key || '=' || launcher_id FROM launcher_paused_here`, "github.com:8=l-one-run"},
			{"connection", `SELECT id || '=' || level || ':' || level_id FROM connections WHERE launcher_id IS NULL`, "c-one=shared:" + projectOne},
			{"connection shared with", `SELECT connection_id || '=' || repo_id FROM connection_repos ORDER BY 1`, "c-one=7 c-one=8 c-one=9"},
			{"locks", `SELECT level_kind || ':' || level_key || '=' || lock || ':' || repo_name FROM level_settings WHERE setting = 'launchers' ORDER BY 1`,
				"repo:github.com:7=locked:acme/app repo:github.com:8=locked:acme/web repo:github.com:9=locked:acme/api"},
			{"history", `SELECT level_key || '@' || version || ':' || lock_before || ':' || summary FROM level_settings_history ORDER BY 1`,
				projectOne + "@3:locked:Moved to each of the project's repositories with its connections when projects became groups"},
			{"audit", `SELECT level_key || ':' || what || ':' || summary FROM audit ORDER BY what, summary`,
				projectOne + ":connection moved:Moved the tracker integration to the project's 3 repositories when projects became groups: one integration shared by them, its secrets kept as they were. " +
					projectOne + ":launcher moved:Moved the connection l-one-paused to the project's 3 repositories when projects became groups: one connection shared by them, its secret kept as it was. " +
					projectOne + ":launcher moved:Moved the connection l-one-run to the project's 3 repositories when projects became groups: one connection shared by them, its secret kept as it was. " +
					projectTwo + ":launcher removed:Removed the connection l-two-gone of this deleted project when projects became groups: it started agents for no repository."},
		} {
			if got := joinedRows(t, db, c.q); got != c.want {
				t.Errorf("run %d: %s = %q; want %q", run, c.what, got, c.want)
			}
		}
		// The secrets are the same sealed bytes: nothing was opened.
		if sealedOf(t, db, launcherSecret) != runSecret || sealedOf(t, db, connSecret) != oneSecret {
			t.Errorf("run %d: a secret's sealed bytes changed", run)
		}
		if v, err := db.SettingsVersion(ctx); err != nil || v != version0+1 {
			t.Errorf("run %d: settings version %d, %v; want %d (moved on once)", run, v, err, version0+1)
		}
	}
	// It leaves nothing migration 0218 refuses.
	runDropProject(t, db)
}

// After the move: the shared launchers start agents for each of the three
// repositories, the paused one stays paused, "Pause here" stays, and the
// project's lock still keeps a repository's own launcher from serving it
// (nothing gets looser). A repository added to the project afterwards
// gets none of them.
func TestSharedLaunchersInForce(t *testing.T) {
	t.Parallel()
	db := migratedSharedLaunchers(t)
	ctx := context.Background()
	if _, err := db.pool.Exec(ctx, `INSERT INTO project_repos (host, repo_id, project_id, repo_name) VALUES ('github.com', '10', $1, 'acme/new')`, projectOne); err != nil {
		t.Fatal(err)
	}
	if err := db.AddLauncher(ctx, testLauncher(t, "l-new-own", "acme/new")); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		r    LauncherRepo
		want string
	}{
		{sharedLApp, "l-one-paused:paused,l-one-run"},
		{sharedLWeb, "l-one-paused:paused,l-one-run:paused"},
		{sharedLAPI, "l-one-paused:paused,l-one-run"},
		{sharedLNew, "l-new-own"},
	} {
		ls, err := db.LaunchersInForce(ctx, c.r)
		if err != nil {
			t.Fatalf("%s: %v", c.r.Name, err)
		}
		var got []string
		for _, l := range ls {
			s := l.ID
			if l.Paused {
				s += ":paused"
			}
			got = append(got, s)
		}
		if strings.Join(got, ",") != c.want {
			t.Errorf("%s: in force %q; want %q", c.r.Name, strings.Join(got, ","), c.want)
		}
	}
	// One record: the launcher is read from one row for every repository.
	if got := joinedRows(t, db, `SELECT count(*)::text FROM launchers WHERE id = 'l-one-run'`); got != "1" {
		t.Errorf("l-one-run rows = %s; want 1", got)
	}
	// Its secret is never returned unsealed: the launchers in force carry
	// only the sealed bytes.
	ls, err := db.LaunchersInForce(ctx, sharedLApp)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range ls {
		if len(l.Sealed) == 0 || strings.Contains(string(l.Sealed), "s3cret-token-value") {
			t.Errorf("%s: sealed secret %q", l.ID, l.Sealed)
		}
	}
	// Without the lock, a repository's own launcher would serve it: the
	// lock moved, not dropped.
	if _, err := db.pool.Exec(ctx, `DELETE FROM level_settings WHERE level_kind = 'repo' AND level_key = 'github.com:7' AND setting = 'launchers'`); err != nil {
		t.Fatal(err)
	}
	if ls, err := db.LaunchersInForce(ctx, sharedLApp); err != nil || launcherIDs(ls) != "l-app-own" {
		t.Errorf("acme/app without the lock: %q, %v; want its own", launcherIDs(ls), err)
	}
}

// A repository's lock on its shared launchers counts even while its
// organization isn't known by name, and while its ID can't be read the
// answer is refused (fail closed), never its own launchers.
func TestSharedLauncherLockFailsClosed(t *testing.T) {
	t.Parallel()
	db := migratedSharedLaunchers(t)
	ctx := context.Background()
	if _, err := db.LaunchersInForce(ctx, LauncherRepo{Name: "acme/app"}); !errors.Is(err, ErrLauncherLevelsUnknown) {
		t.Fatalf("no ID: %v; want ErrLauncherLevelsUnknown", err)
	}
	if _, err := db.pool.Exec(ctx, `DELETE FROM host_owners`); err != nil {
		t.Fatal(err)
	}
	if ls, err := db.LaunchersInForce(ctx, sharedLApp); err != nil || len(ls) != 0 {
		t.Fatalf("organization unknown, under the lock: %q, %v; want none", launcherIDs(ls), err)
	}
}

// Removing a shared launcher from one repository leaves the others; once
// the last is gone, the launcher and its secret go.
func TestRemoveSharedLauncher(t *testing.T) {
	t.Parallel()
	db := migratedSharedLaunchers(t)
	ctx := context.Background()
	last, err := db.RemoveSharedLauncher(ctx, sharedLWeb, "l-one-run")
	if err != nil || last {
		t.Fatalf("remove from acme/web: last %v, %v", last, err)
	}
	if ls, err := db.LaunchersInForce(ctx, sharedLWeb); err != nil || launcherIDs(ls) != "l-one-paused" {
		t.Fatalf("acme/web after the remove: %q, %v", launcherIDs(ls), err)
	}
	for _, r := range []LauncherRepo{sharedLApp, sharedLAPI} {
		if ls, err := db.LaunchersInForce(ctx, r); err != nil || launcherIDs(ls) != "l-one-paused,l-one-run" {
			t.Fatalf("%s after the remove from acme/web: %q, %v; want both", r.Name, launcherIDs(ls), err)
		}
	}
	if got := joinedRows(t, db, `SELECT count(*)::text FROM launcher_paused_here`); got != "0" {
		t.Errorf("acme/web's pause here left: %s", got)
	}
	for name, tc := range map[string]struct {
		r    LauncherRepo
		id   string
		want error
	}{
		"not shared with it":     {sharedLNew, "l-one-run", ErrNotSharedHere},
		"removed from it":        {sharedLWeb, "l-one-run", ErrNotSharedHere},
		"its own launcher":       {sharedLApp, "l-app-own", ErrNotSharedHere},
		"no such launcher":       {sharedLApp, "l-nothing", ErrNotSharedHere},
		"its ID can't be read":   {LauncherRepo{Name: "acme/app"}, "l-one-run", ErrLauncherLevelsUnknown},
		"its repository is gone": {LauncherRepo{Name: "acme/app", Host: "github.com", RepoID: launcher.RepoIDGone}, "l-one-run", ErrLauncherLevelsUnknown},
	} {
		if last, err := db.RemoveSharedLauncher(ctx, tc.r, tc.id); !errors.Is(err, tc.want) || last {
			t.Errorf("%s: last %v, %v; want %v", name, last, err, tc.want)
		}
	}
	if last, err := db.RemoveSharedLauncher(ctx, sharedLApp, "l-one-run"); err != nil || last {
		t.Fatalf("remove from acme/app: last %v, %v", last, err)
	}
	if last, err := db.RemoveSharedLauncher(ctx, sharedLAPI, "l-one-run"); err != nil || !last {
		t.Fatalf("remove from acme/api: last %v, %v; want the last", last, err)
	}
	if got := joinedRows(t, db, `SELECT count(*)::text FROM launchers l FULL JOIN connections c ON c.launcher_id = l.id WHERE l.id = 'l-one-run' OR c.launcher_id = 'l-one-run'`); got != "0" {
		t.Errorf("l-one-run or its secret left: %s rows", got)
	}
}

// Migration 0213 runs in one transaction: when it fails, the project's
// launchers, lock and connection are as they were, it isn't recorded as
// run, and the error names it.
func TestWorkspaceLaunchersMigrationFails(t *testing.T) {
	t.Parallel()
	db := emptyDB(t)
	ctx := context.Background()
	files := migrationsBefore(workspaceLaunchersMigration)
	if err := db.migrateFrom(ctx, files); err != nil {
		t.Fatal(err)
	}
	seedSharedLaunchers(t, db)
	sql, err := fs.ReadFile(migrations, workspaceLaunchersMigration)
	if err != nil {
		t.Fatal(err)
	}
	files[workspaceLaunchersMigration] = &fstest.MapFile{Data: append(sql, "\nSELECT 1 / 0;\n"...)}
	err = db.migrateFrom(ctx, files)
	if err == nil || !strings.Contains(err.Error(), workspaceLaunchersMigration) {
		t.Fatalf("a failing migration: %v; want an error naming %s", err, workspaceLaunchersMigration)
	}
	var table *string
	var launchers, locks, conns, recorded int
	if err := db.pool.QueryRow(ctx, `SELECT to_regclass('launcher_repos')::text,
		(SELECT count(*) FROM launchers WHERE level_kind = 'project'),
		(SELECT count(*) FROM level_settings WHERE level_kind = 'project'),
		(SELECT count(*) FROM connections WHERE level = 'project'),
		(SELECT count(*) FROM schema_migrations WHERE name = $1)`, workspaceLaunchersMigration).Scan(&table, &launchers, &locks, &conns, &recorded); err != nil {
		t.Fatal(err)
	}
	if table != nil || launchers != 3 || locks != 1 || conns != 1 || recorded != 0 {
		t.Fatalf("after the failure: table %v, %d project launchers, %d locks, %d connections, recorded %d; want none, 3, 1, 1, 0",
			table, launchers, locks, conns, recorded)
	}
}

// Set up again of a shared launcher (#6272) gives the new one the same
// repositories, so none of them loses it and none gains it.
func TestSetUpAgainKeepsSharedRepos(t *testing.T) {
	t.Parallel()
	db := migratedSharedLaunchers(t)
	ctx := context.Background()
	if _, err := db.RemoveSharedLauncher(ctx, sharedLAPI, "l-one-run"); err != nil {
		t.Fatal(err)
	}
	l := testLauncher(t, "l-one-again", "acme")
	l.Host, l.Level, l.LevelKey = "github.com", launcher.LevelShared, "github.com:1"
	if err := db.AddLauncherChecked(ctx, l, "l-one-run"); err != nil {
		t.Fatal(err)
	}
	if got := joinedRows(t, db, `SELECT launcher_id || '=' || repo_id FROM launcher_repos WHERE launcher_id LIKE 'l-one-%' ORDER BY 1`); got != "l-one-again=7 l-one-again=8 l-one-paused=7 l-one-paused=8 l-one-paused=9" {
		t.Errorf("shared with: %s", got)
	}
}

// A shared launcher keeps its organization's login: renamed on the code
// host, the organization's launchers and its shared ones follow, and keep
// serving their repositories.
func TestRenameOrgMovesSharedLaunchers(t *testing.T) {
	t.Parallel()
	db := migratedSharedLaunchers(t)
	ctx := context.Background()
	if _, err := db.RenameHostOrg(ctx, "github.com", "1", "acme", "acme-co"); err != nil {
		t.Fatal(err)
	}
	if got := joinedRows(t, db, `SELECT id || '=' || repo FROM launchers WHERE level_kind = 'shared' ORDER BY 1`); got != "l-one-paused=acme-co l-one-run=acme-co" {
		t.Errorf("after the rename: %s", got)
	}
	ls, err := db.LaunchersInForce(ctx, LauncherRepo{Name: "acme-co/api", Host: "github.com", RepoID: "9"})
	if err != nil || launcherIDs(ls) != "l-one-paused,l-one-run" {
		t.Errorf("acme-co/api in force: %q, %v", launcherIDs(ls), err)
	}
}

// Removing the last shared launcher from a repository removes the lock that
// came with them, so its own launchers work again; the lock on the other
// repositories stays (#958).
func TestRemoveLastSharedLauncherDropsLock(t *testing.T) {
	t.Parallel()
	db := migratedSharedLaunchers(t)
	ctx := context.Background()
	const locks = `SELECT coalesce(string_agg(level_key, ' ' ORDER BY level_key), '') FROM level_settings WHERE setting = 'launchers' AND level_kind = 'repo'`
	if _, err := db.RemoveSharedLauncher(ctx, sharedLWeb, "l-one-run"); err != nil {
		t.Fatal(err)
	}
	if got := joinedRows(t, db, locks); got != "github.com:7 github.com:8 github.com:9" {
		t.Fatalf("locks while acme/web still has a shared launcher: %q", got)
	}
	if _, err := db.RemoveSharedLauncher(ctx, sharedLWeb, "l-one-paused"); err != nil {
		t.Fatal(err)
	}
	if got := joinedRows(t, db, locks); got != "github.com:7 github.com:9" {
		t.Errorf("locks after acme/web's last shared launcher went: %q, want acme/web's gone", got)
	}
}
