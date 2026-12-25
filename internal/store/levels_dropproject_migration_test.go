package store

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// dropProjectChecks counts 0218's four checks on db.
const dropProjectChecks = `SELECT count(*) FROM pg_constraint WHERE conname IN
	('level_settings_level', 'usage_buckets_no_project', 'launchers_no_project', 'connections_no_project')`

// Migration 0218 on a database with no project value left runs, and runs
// again, without an error, and leaves its four checks in place.
func TestDropProjectMigrationRunsTwice(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	for run := 1; run <= 2; run++ {
		if _, err := db.pool.Exec(context.Background(), dropProjectSQL(t)); err != nil {
			t.Fatalf("run %d: %v", run, err)
		}
		if n := countRows(t, db, dropProjectChecks); n != 4 {
			t.Fatalf("run %d: %d of its checks in place, want 4", run, n)
		}
	}
}

// With a project value left unmoved, migration 0218 refuses: its error
// names each table with how many rows, and nothing changes (the rows stay,
// the leftover usage buckets too, no check is added). Usage buckets left at
// a project are counted by no budget, so they are never a reason to refuse.
func TestDropProjectMigrationRefusesLeftovers(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	mustAllowProjectRows(t, db)
	const p = "0190d1a2-0000-7000-8000-000000000001"
	insertProjectBuckets(t, db, p)
	if _, err := db.pool.Exec(ctx, `INSERT INTO level_settings (level_kind, level_key, setting, value, version) VALUES ('project', '`+p+`', 'label', '"mobile"', 1)`); err != nil {
		t.Fatal(err)
	}
	_, err := db.pool.Exec(ctx, dropProjectSQL(t))
	if err == nil {
		t.Fatal("migration 0218 ran with project values left")
	}
	for _, want := range []string{"1 in level_settings", "Nothing was changed."} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal %q doesn't say %q", err, want)
		}
	}
	for _, other := range []string{"usage_buckets", "launchers", "connections", "grants", "invites", "level_pause_periods", "level_rechecks"} {
		if strings.Contains(err.Error(), " in "+other) {
			t.Errorf("the refusal %q names %s, which holds no unmoved project value", err, other)
		}
	}
	if n := countRows(t, db, `SELECT count(*) FROM level_settings WHERE level_kind = 'project'`); n != 1 {
		t.Errorf("%d project values after the refusal, want 1 kept", n)
	}
	if n := countRows(t, db, `SELECT count(*) FROM usage_buckets WHERE level_kind = 'project'`); n != 2 {
		t.Errorf("%d project buckets after the refusal, want 2 kept", n)
	}
	if n := countRows(t, db, dropProjectChecks); n != 0 {
		t.Errorf("%d of its checks added by the refusal, want none", n)
	}
	// Once the value is moved, it runs.
	if _, err := db.pool.Exec(ctx, `DELETE FROM level_settings WHERE level_kind = 'project'`); err != nil {
		t.Fatal(err)
	}
	runDropProject(t, db)
	if n := countRows(t, db, `SELECT count(*) FROM usage_buckets WHERE level_kind = 'project'`); n != 0 {
		t.Errorf("%d project buckets after the run, want none", n)
	}
}

// Usage buckets left at a project (its budget removed, or the project
// deleted, before 0212 moved the budgets) don't stop migration 0218: it
// deletes them and goes on, and keeps every other bucket.
func TestDropProjectMigrationDeletesLeftoverBuckets(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	mustAllowProjectRows(t, db)
	insertProjectBuckets(t, db, "0190d1a2-0000-7000-8000-000000000003")
	if _, err := db.pool.Exec(ctx, `INSERT INTO usage_buckets (level_kind, level_key, tier, bucket, reported) VALUES ('repo', 'github.com:300', '', now(), 5)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, dropProjectSQL(t)); err != nil {
		t.Fatalf("migration 0218 refused on leftover project buckets: %v", err)
	}
	if n := countRows(t, db, `SELECT count(*) FROM usage_buckets WHERE level_kind = 'project'`); n != 0 {
		t.Errorf("%d project buckets after the run, want none", n)
	}
	if n := countRows(t, db, `SELECT count(*) FROM usage_buckets WHERE level_kind = 'repo' AND level_key = 'github.com:300'`); n != 1 {
		t.Errorf("%d repository buckets after the run, want 1 kept", n)
	}
	if n := countRows(t, db, dropProjectChecks); n != 4 {
		t.Errorf("%d of its checks in place, want 4", n)
	}
}

// insertProjectBuckets saves two usage buckets at project p, as a project
// whose budget no longer counts them leaves behind.
func insertProjectBuckets(t *testing.T, db *DB, p string) {
	t.Helper()
	for _, q := range []string{
		`INSERT INTO usage_buckets (level_kind, level_key, tier, bucket, reported) VALUES ('project', '` + p + `', '', now(), 7)`,
		`INSERT INTO usage_buckets (level_kind, level_key, tier, bucket, reported) VALUES ('project', '` + p + `', 'strong', now(), 3)`,
	} {
		if _, err := db.pool.Exec(context.Background(), q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
}

// After migration 0218 no project value can be written again: a value, a
// usage bucket, a launcher or a connection at a project is refused by its
// table's check, while the same row at a repository is saved.
func TestDropProjectMigrationRefusesNewProjectRows(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	runDropProject(t, db)
	const p = "0190d1a2-0000-7000-8000-000000000002"
	for _, c := range []struct {
		check, q string
		repo     []any
	}{
		{"level_settings_level", `INSERT INTO level_settings (level_kind, level_key, setting, value, version) VALUES ($1, $2, 'label', '"x"', 1)`,
			[]any{"repo", "github.com:200"}},
		{"usage_buckets_no_project", `INSERT INTO usage_buckets (level_kind, level_key, tier, bucket, reported) VALUES ($1, $2, '', now(), 1)`,
			[]any{"repo", "github.com:200"}},
		{"launchers_no_project", `INSERT INTO launchers (id, repo, kind, role, url, secret, created, created_by, level_kind, level_key)
			VALUES ('l-' || $1, 'acme/app', 'webhook', 'builder', 'https://x.example', '\x01', now(), 'octo', $1, $2)`,
			[]any{"repo", ""}},
		{"connections_no_project", `INSERT INTO connections (id, level, level_id, integration, added_by, added_by_id, at, changed)
			VALUES ('c-' || $1, $1, $2, 'tracker', 'octo', 1, now(), now())`,
			[]any{"repo", "github.com:200"}},
	} {
		if _, err := db.pool.Exec(ctx, c.q, c.repo...); err != nil {
			t.Errorf("%s: at a repository: %v; want saved", c.check, err)
		}
		_, err := db.pool.Exec(ctx, c.q, "project", p)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "23514" || pgErr.ConstraintName != c.check {
			t.Errorf("%s: at a project: %v; want refused by the check", c.check, err)
		}
	}
	if n := countRows(t, db, `SELECT (SELECT count(*) FROM level_settings WHERE level_kind = 'project') + (SELECT count(*) FROM usage_buckets WHERE level_kind = 'project')
		+ (SELECT count(*) FROM launchers WHERE level_kind = 'project') + (SELECT count(*) FROM connections WHERE level = 'project')`); n != 0 {
		t.Errorf("%d project rows saved, want none", n)
	}
}
