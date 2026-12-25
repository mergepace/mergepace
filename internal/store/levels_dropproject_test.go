package store

import (
	"context"
	"io/fs"
	"testing"

	"github.com/mergepace/mergepace/internal/levels"
)

// dropProjectMigration is migration 0218's file name: projects hold no
// settings (#327).
const dropProjectMigration = "migrations/0218_workspace_drop_project.sql"

// allowProjectRows takes migration 0218's checks off db (this test's own
// database) and puts level_settings' check back to what it was before it
// (org, project, repo), so a test can write a project's value as one was
// saved before projects became groups: the data migrations 0212 to 0216
// move, or a row 0218 has to refuse. Safe to call more than once, and on a
// database migrated only up to an earlier migration.
func allowProjectRows(ctx context.Context, db *DB) error {
	_, err := db.pool.Exec(ctx, `
		ALTER TABLE level_settings DROP CONSTRAINT IF EXISTS level_settings_level;
		ALTER TABLE level_settings DROP CONSTRAINT IF EXISTS level_settings_level_kind_check;
		ALTER TABLE level_settings ADD CONSTRAINT level_settings_level_kind_check CHECK (level_kind IN ('org', 'project', 'repo'));
		ALTER TABLE usage_buckets DROP CONSTRAINT IF EXISTS usage_buckets_no_project;
		ALTER TABLE launchers DROP CONSTRAINT IF EXISTS launchers_no_project;
		ALTER TABLE connections DROP CONSTRAINT IF EXISTS connections_no_project;`)
	return err
}

// mustAllowProjectRows is allowProjectRows for a test.
func mustAllowProjectRows(t *testing.T, db *DB) {
	t.Helper()
	if err := allowProjectRows(context.Background(), db); err != nil {
		t.Fatal(err)
	}
}

// dropProjectSQL is migration 0218 as embedded.
func dropProjectSQL(t *testing.T) string {
	t.Helper()
	b, err := fs.ReadFile(migrations, dropProjectMigration)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// runDropProject runs migration 0218 on db and fails the test when it
// refuses: what an earlier migration left must be nothing 0218 refuses.
func runDropProject(t *testing.T, db *DB) {
	t.Helper()
	if _, err := db.pool.Exec(context.Background(), dropProjectSQL(t)); err != nil {
		t.Fatalf("migration 0218 after the move: %v", err)
	}
}

// historyBeforeTheMove writes one history entry of project p's setting s,
// as a save wrote it before projects held no settings (#327): the value
// itself was moved to the project's repositories by migration 0216 and no
// row of it is left at the project (migration 0218), but its history stays
// readable under the project.
func historyBeforeTheMove(t *testing.T, db *DB, p levels.Ref, s levels.Setting, summary string) {
	t.Helper()
	if _, err := db.pool.Exec(context.Background(), `INSERT INTO level_settings_history (level_kind, level_key, setting, version, value_before, lock_before, by_id, by_login, summary)
		SELECT 'project', lower($1), $2, coalesce(max(version), 0) + 1, NULL, 'open', $3, $4, $5
		FROM level_settings_history WHERE level_kind = 'project' AND level_key = lower($1) AND setting = $2`,
		p.ID, string(s), alice.ID, alice.Login, summary); err != nil {
		t.Fatal(err)
	}
}
