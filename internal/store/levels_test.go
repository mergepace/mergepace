package store

import (
	"context"
	"fmt"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/mergepace/mergepace/internal/levels"
	"io/fs"
	neturl "net/url"
	"os"
	"regexp"
	"testing"
	"time"
)

var (
	alice   = Who{ID: "1001", Login: "alice"}
	bob     = Who{ID: "1002", Login: "bob"}
	appRepo = Repository{Host: "github.com", OwnerID: "100", RepoID: "200", OwnerLogin: "fabrikam", Name: "fabrikam/app"}
	webRepo = Repository{Host: "github.com", OwnerID: "100", RepoID: "201", OwnerLogin: "fabrikam", Name: "fabrikam/web"}
)

func repoRef(r Repository) levels.Ref {
	return levels.Ref{Kind: levels.Repo, ID: RepoKey(r.Host, r.RepoID), Name: r.Name}
}

func orgRef(r Repository) levels.Ref {
	return levels.Ref{Kind: levels.Org, ID: OrgKey(r.Host, r.OwnerID), Name: r.OwnerLogin}
}

// rowKey is the key level's settings rows are kept under
// (orgSettingsKey): an organization's ID for an organization named by
// its code account.
func rowKey(t *testing.T, db *DB, level levels.Ref) string {
	t.Helper()
	key, err := orgSettingsKey(context.Background(), db.pool, level)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

// madeRowKey is rowKey for writing rows straight into level_settings: an
// organization named by its code account is made first when it has none
// (orgSettingsKeyMaking).
func madeRowKey(t *testing.T, db *DB, level levels.Ref) string {
	t.Helper()
	var key string
	err := pgx.BeginFunc(context.Background(), db.pool, func(tx pgx.Tx) error {
		var err error
		key, err = orgSettingsKeyMaking(context.Background(), tx, level)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return key
}

// oldMigration is an old migration's SQL as it runs on today's schema,
// for the tests that run one again: the code accounts' table it calls
// orgs is host_owners since migration 0158.
func oldMigration(name string) ([]byte, error) {
	b, err := fs.ReadFile(migrations, name)
	return regexp.MustCompile(`\borgs\b`).ReplaceAll(b, []byte("host_owners")), err
}

// emptyDB makes a fresh database with no migrations applied, or skips.
func emptyDB(t *testing.T) *DB {
	t.Helper()
	url := os.Getenv("MERGEPACE_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("MERGEPACE_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(ctx)
	name := fmt.Sprintf("mp_test_lv_%d", time.Now().UnixNano())
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	u, _ := neturl.Parse(url)
	u.Path = "/" + name
	pool, err := pgxpool.New(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		pool.Close()
		c, err := pgx.Connect(context.Background(), url)
		if err == nil {
			c.Exec(context.Background(), "DROP DATABASE "+name+" WITH (FORCE)")
			c.Close(context.Background())
		}
	})
	return &DB{pool: poolRef{p: pool}}
}

var levelsTables = []string{"workspaces", "projects", "project_repos", "level_settings", "level_settings_history", "settings_version", "audit", "levels_migration", "deleted_projects", "deleted_project_repos"}

func checkLevelsTables(t *testing.T, db *DB) {
	t.Helper()
	ctx := context.Background()
	for _, table := range levelsTables {
		var ok bool
		db.pool.QueryRow(ctx, "SELECT to_regclass($1) IS NOT NULL", table).Scan(&ok)
		if !ok {
			t.Errorf("table %s is missing", table)
		}
	}
	if v, err := db.SettingsVersion(ctx); err != nil || v != 0 {
		t.Errorf("settings version = %d, %v; want 0", v, err)
	}
}

func TestNewUUIDv7(t *testing.T) {
	t.Parallel()

	at := time.UnixMilli(0x0192f0a01234)
	id, err := newUUIDv7(at)
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`^0192f0a0-1234-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`).MatchString(id) || !isUUID(id) {
		t.Fatalf("id = %s", id)
	}
	later, _ := newUUIDv7(at.Add(time.Millisecond))
	if later <= id {
		t.Fatalf("%s doesn't sort after %s", later, id)
	}
	for _, s := range []string{"", "0192f0a0-1234-7000-8000-00000000000", "0192f0a0x1234-7000-8000-000000000000", "0192f0a0-1234-7000-8000-00000000000g"} {
		if isUUID(s) {
			t.Errorf("isUUID(%q)", s)
		}
	}
}

func (c *atomicCount) add() { c.mu.Lock(); c.n++; c.mu.Unlock() }

func (c *atomicCount) take() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := c.n
	c.n = 0
	return n
}

// Saved "may merge" results: one per pull request, replaced by a newer
// one, forgotten on its head or any, and listed by repository or page by
// page across them; a new handle (a restart) reads the same.
func TestMergeYes(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	for _, y := range []MergeYes{
		{Repo: "Acme/App", PR: 1, Head: "a1", Settings: "s1"},
		{Repo: "acme/app", PR: 2, Head: "b1", Settings: "s1"},
		{Repo: "acme/app", PR: 2, Head: "b2", Settings: "s2"}, // a newer head replaces it
		{Repo: "acme/web", PR: 7, Head: "c1"},
	} {
		if err := db.SaveMergeYes(ctx, y.Repo, y.PR, y.Head, y.Settings); err != nil {
			t.Fatal(err)
		}
	}
	got, err := db.MergeYesIn(ctx, "ACME/app", 10)
	if err != nil || len(got) != 2 || got[0].Repo != "Acme/App" || got[0].Head != "a1" || got[1].Head != "b2" || got[1].Settings != "s2" {
		t.Fatalf("in acme/app: %+v, %v", got, err)
	}
	// Forgetting another head leaves it; forgetting its head removes it.
	if err := db.ForgetMergeYes(ctx, "acme/app", 2, "b1", time.Time{}); err != nil {
		t.Fatal(err)
	}
	if got, _ := db.MergeYesIn(ctx, "acme/app", 10); len(got) != 2 {
		t.Fatalf("an older head forgot the newer one: %+v", got)
	}
	// Saved again after the hold began (upTo before it): kept.
	if err := db.ForgetMergeYes(ctx, "acme/app", 2, "b2", got[1].Posted.Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	if got, _ := db.MergeYesIn(ctx, "acme/app", 10); len(got) != 2 {
		t.Fatalf("a result saved after the hold began was forgotten: %+v", got)
	}
	if err := db.ForgetMergeYes(ctx, "acme/app", 2, "b2", got[1].Posted); err != nil {
		t.Fatal(err)
	}
	if got, _ := db.MergeYesIn(ctx, "acme/app", 10); len(got) != 1 || got[0].PR != 1 {
		t.Fatalf("after forgetting #2: %+v", got)
	}
	// Page by page across repositories, after a restart.
	restarted, err := Open(ctx, db.pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	first, err := restarted.MergeYesAfter(ctx, "", 0, 1)
	if err != nil || len(first) != 1 || first[0].PR != 1 {
		t.Fatalf("first page: %+v, %v", first, err)
	}
	next, err := restarted.MergeYesAfter(ctx, "acme/app", 1, 10)
	if err != nil || len(next) != 1 || next[0].Repo != "acme/web" {
		t.Fatalf("next page: %+v, %v", next, err)
	}
	// Pull requests no longer open are forgotten, but not one saved while
	// the listing ran; any head of one, too.
	if err := restarted.ForgetMergeYesExcept(ctx, "acme/web", nil); err != nil {
		t.Fatal(err)
	}
	if got, _ := restarted.MergeYesIn(ctx, "acme/web", 10); len(got) != 1 {
		t.Fatalf("one saved just now was forgotten: %+v", got)
	}
	if _, err := db.pool.Exec(ctx, `UPDATE merge_check_yes SET posted_at = now() - interval '1 hour'`); err != nil {
		t.Fatal(err)
	}
	if err := restarted.ForgetMergeYesExcept(ctx, "acme/web", nil); err != nil {
		t.Fatal(err)
	}
	if err := restarted.ForgetMergeYes(ctx, "acme/app", 1, "", time.Time{}); err != nil {
		t.Fatal(err)
	}
	if all, _ := restarted.MergeYesAfter(ctx, "", 0, 10); len(all) != 0 {
		t.Fatalf("left: %+v", all)
	}
}
