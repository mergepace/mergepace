package store

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/levels"
)

func TestMigrationsRunOnce(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	if err := db.migrate(context.Background()); err != nil {
		t.Fatalf("second run: %v", err)
	}
	var n int
	db.pool.QueryRow(context.Background(), "SELECT count(*) FROM schema_migrations").Scan(&n)
	files, _ := fs.Glob(migrations, "migrations/*.sql")
	if n != len(files) || n < 10 {
		t.Fatalf("%d migrations recorded, want one per file (%d)", n, len(files))
	}
	// The stats indexes on events exist and can be used.
	for _, name := range []string{"events_repo_pr", "events_repo_task"} {
		var valid bool
		err := db.pool.QueryRow(context.Background(),
			`SELECT i.indisvalid FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid WHERE c.relname = $1`, name).Scan(&valid)
		if err != nil || !valid {
			t.Errorf("index %s: valid %v, %v", name, valid, err)
		}
	}
	for _, table := range []string{"stats_pulls", "stats_tasks", "stats_daily", "stats_runs", "stats_files", "stats_blockers", "stats_breaks",
		"usage_reports", "usage_reservations", "usage_assumed", "usage_buckets"} {
		var ok bool
		db.pool.QueryRow(context.Background(), "SELECT to_regclass($1) IS NOT NULL", table).Scan(&ok)
		if !ok {
			t.Errorf("table %s is missing", table)
		}
	}
}

func TestSplitSQL(t *testing.T) {
	t.Parallel()

	got := splitSQL("-- mergepace: no transaction\n-- a comment; with a semicolon\nCREATE INDEX a ON t (x);\n" +
		"INSERT INTO t VALUES ('a;b', \"c;d\"); /* not; here */ SELECT 1 -- trailing; comment\n;\n-- only a comment\n")
	want := []string{"-- mergepace: no transaction\n-- a comment; with a semicolon\nCREATE INDEX a ON t (x)",
		"INSERT INTO t VALUES ('a;b', \"c;d\")", "/* not; here */ SELECT 1 -- trailing; comment"}
	if len(got) != len(want) {
		t.Fatalf("got %d statements %q, want %d", len(got), got, len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("statement %d: %q, want %q", i, got[i], want[i])
		}
	}
	// A part holding only /* */ comments (nested too) is dropped, as one
	// holding only -- comments is.
	got = splitSQL("SELECT 1; /* only a comment; here */ ; /* a /* nested; */ comment; */\n-- and a line\n; SELECT 2 /* x */")
	if len(got) != 2 || got[0] != "SELECT 1" || got[1] != "SELECT 2 /* x */" {
		t.Errorf("comment-only parts: %q", got)
	}
	if got := splitSQL("SELECT 'not closed;"); len(got) != 1 {
		t.Errorf("an unclosed quote: %q", got)
	}
}

// A no-transaction migration that fails half way isn't recorded, and runs
// again, whole, on the next start; an index build that failed is dropped
// and built again.
func TestNoTransactionMigrationRunsAgain(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	if _, err := db.pool.Exec(ctx, `CREATE TABLE notx (x integer); INSERT INTO notx VALUES (1), (1)`); err != nil {
		t.Fatal(err)
	}
	const name = "migrations/9001_notx.sql"
	files := fstest.MapFS{name: {Data: []byte(noTx + `
-- Builds a unique index; fails while x has a repeat.
CREATE TABLE IF NOT EXISTS notx_runs (at timestamptz NOT NULL DEFAULT now());
INSERT INTO notx_runs DEFAULT VALUES;
DROP INDEX CONCURRENTLY IF EXISTS notx_x;
CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS notx_x ON notx (x);
`)}}
	recorded := func() bool {
		var ok bool
		db.pool.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM schema_migrations WHERE name = $1)", name).Scan(&ok)
		return ok
	}
	valid := func() (exists, ok bool) {
		err := db.pool.QueryRow(ctx, `SELECT i.indisvalid FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid WHERE c.relname = 'notx_x'`).Scan(&ok)
		return err == nil, ok
	}
	runs := func() int {
		var n int
		db.pool.QueryRow(ctx, "SELECT count(*) FROM notx_runs").Scan(&n)
		return n
	}

	if err := db.migrateFrom(ctx, files); err == nil || !strings.Contains(err.Error(), name) {
		t.Fatalf("first run: %v, want an error naming the file", err)
	}
	if recorded() {
		t.Fatal("a failed migration was recorded")
	}
	// Statements before the failure stay (no transaction), and the failed
	// build left an invalid index.
	if runs() != 1 {
		t.Fatalf("%d runs recorded, want 1", runs())
	}
	if exists, ok := valid(); !exists || ok {
		t.Fatalf("after the failed build: index exists %v, valid %v; want an invalid one", exists, ok)
	}

	if _, err := db.pool.Exec(ctx, `DELETE FROM notx WHERE ctid = (SELECT max(ctid) FROM notx)`); err != nil {
		t.Fatal(err)
	}
	if err := db.migrateFrom(ctx, files); err != nil {
		t.Fatalf("second run: %v", err)
	}
	if !recorded() || runs() != 2 {
		t.Fatalf("second run: recorded %v, %d runs; want recorded and 2", recorded(), runs())
	}
	if exists, ok := valid(); !exists || !ok {
		t.Fatalf("after the second run: index exists %v, valid %v", exists, ok)
	}
	// Recorded: it never runs again.
	if err := db.migrateFrom(ctx, files); err != nil || runs() != 2 {
		t.Fatalf("third run: %v, %d runs", err, runs())
	}
}

// Two server copies starting at once both get through a migration that
// builds an index CONCURRENTLY: the one waiting for the migration lock must
// not hold a snapshot the index build waits for.
func TestNoTransactionMigrationTwoCopies(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	other, err := Open(ctx, db.pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if _, err := db.pool.Exec(ctx, `CREATE TABLE twocopies (x integer); INSERT INTO twocopies SELECT generate_series(1, 200000)`); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		name := fmt.Sprintf("migrations/900%d_two.sql", i+2)
		files := fstest.MapFS{name: {Data: []byte(fmt.Sprintf("%s\nDROP INDEX CONCURRENTLY IF EXISTS twocopies_%d;\nCREATE INDEX CONCURRENTLY IF NOT EXISTS twocopies_%d ON twocopies (x);\n", noTx, i, i))}}
		errs := make(chan error, 2)
		for _, d := range []*DB{db, other} {
			go func() { errs <- d.migrateFrom(ctx, files) }()
		}
		for range 2 {
			if err := <-errs; err != nil {
				t.Fatalf("run %d: %v", i, err)
			}
		}
	}
}

// After a migration fails, normal or not, the migration lock is free: a
// second connection pool gets it.
func TestMigrationLockFreeAfterFailure(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	other, err := pgxpool.New(ctx, db.pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	for name, body := range map[string]string{
		"normal":         "SELECT * FROM table_that_is_not_there;\n",
		"no transaction": noTx + "\nSELECT * FROM table_that_is_not_there;\n",
	} {
		files := fstest.MapFS{"migrations/9100_fail.sql": {Data: []byte(body)}}
		if err := db.migrateFrom(ctx, files); err == nil {
			t.Fatalf("%s: the failing migration worked", name)
		}
		// The pool the migration ran on may still hold its connection;
		// ask from another pool.
		conn, err := other.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var got bool
		if err := conn.QueryRow(ctx, "SELECT pg_try_advisory_lock($1)", 0x6d657267).Scan(&got); err != nil || !got {
			t.Errorf("%s: after a failure the lock is still held (got %v, %v)", name, got, err)
		}
		conn.Exec(ctx, "SELECT pg_advisory_unlock($1)", 0x6d657267) //nolint:errcheck
		conn.Release()
	}
}

func TestNoTransactionMigrationRefusesDollarQuotes(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	for _, body := range []string{
		"SELECT $$a;b$$;\n",
		"SELECT $tag$a$tag$;\n",
		"SELECT E'a\\';b';\n",
	} {
		const name = "migrations/9101_dollar.sql"
		err := db.migrateFrom(ctx, fstest.MapFS{name: {Data: []byte(noTx + "\n" + body)}})
		if err == nil || !strings.Contains(err.Error(), name) || !strings.Contains(err.Error(), "no-transaction migrations hold plain statements only") {
			t.Errorf("%q: error %v, want one naming the file", body, err)
		}
	}
	// Plain text that only looks like it is fine: a $ or an E inside quotes
	// or comments, an identifier ending in e before a quote.
	ok := noTx + "\n-- costs $5, E'x'\nSELECT 'it costs $5', 'a' || 'b' /* $$ */ AS \"price$\", true AS e;\n"
	if err := db.migrateFrom(ctx, fstest.MapFS{"migrations/9102_plain.sql": {Data: []byte(ok)}}); err != nil {
		t.Errorf("a plain migration was refused: %v", err)
	}
}

// A copy waiting for the migration lock, and a slow no-transaction
// statement, each log one line.
func TestSlowMigrationLogs(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	old, oldSlow := slog.Default(), slowMigration
	var mu sync.Mutex
	var buf strings.Builder
	waiting := &lineSignal{w: &lockedWriter{mu: &mu, w: &buf}, contains: "waiting for another copy", seen: make(chan struct{})}
	slog.SetDefault(slog.New(slog.NewTextHandler(waiting, nil)))
	slowMigration = 100 * time.Millisecond
	t.Cleanup(func() { slog.SetDefault(old); slowMigration = oldSlow })
	logged := func() string { mu.Lock(); defer mu.Unlock(); return buf.String() }

	// Another copy holds the lock.
	holder, err := db.pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := holder.Exec(ctx, "SELECT pg_advisory_lock($1)", 0x6d657267); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	files := fstest.MapFS{"migrations/9103_slow.sql": {Data: []byte(noTx + "\nSELECT pg_sleep(0.4);\nCREATE INDEX IF NOT EXISTS slow_idx ON schema_migrations (applied);\n")}}
	go func() { done <- db.migrateFrom(ctx, files) }()
	safety, stop := context.WithTimeout(ctx, waitSafety)
	defer stop()
	select {
	case <-waiting.seen:
	case <-safety.Done():
		t.Fatalf("no waiting line logged: %q", logged())
	}
	holder.Exec(ctx, "SELECT pg_advisory_unlock($1)", 0x6d657267) //nolint:errcheck
	holder.Release()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	out := logged()
	if strings.Count(out, "waiting for another copy") != 1 || !strings.Contains(out, "still running") {
		t.Errorf("log lines: %q", out)
	}
}

// A count of several statements ends by its one deadline, not each
// statement by its own timeout (#2260), and the batch's transaction stays
// usable after it.
func TestDeadlineTxBoundsEveryStatement(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	sp, err := tx.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	dt := deadlineTx{Tx: sp, deadline: time.Now().Add(countBudget)}
	// Each of these alone fits the budget as a statement timeout; together
	// they don't.
	if _, err := dt.Exec(ctx, `SELECT pg_sleep(0.6)`); err != nil {
		t.Fatalf("first statement: %v", err)
	}
	var pgErr *pgconn.PgError
	if _, err := dt.Exec(ctx, `SELECT pg_sleep(0.6)`); !errors.As(err, &pgErr) || pgErr.Code != "57014" {
		t.Fatalf("second statement past the deadline: %v, want a statement timeout", err)
	}
	// Past the deadline (a statement's timeout may end it a hair before the
	// deadline, so this one's deadline is already behind us): no new statement.
	dt.deadline = time.Now().Add(-time.Second)
	var n int
	if err := dt.QueryRow(ctx, `SELECT 1`).Scan(&n); !errors.Is(err, errCountSlow) {
		t.Fatalf("after the deadline: %v, want errCountSlow", err)
	}
	if _, err := dt.Query(ctx, `SELECT 1`); !errors.Is(err, errCountSlow) {
		t.Fatalf("after the deadline: %v, want errCountSlow", err)
	}
	if err := sp.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(ctx, `SELECT 1`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("the transaction after the count: %d, %v", n, err)
	}
}

// CleanupRaw keeps a row one day inside the limit and deletes one a day
// outside it, in every raw table, over more than one batch, and a second
// run (or another copy holding the lock) deletes nothing.
func TestCleanupRaw(t *testing.T) {
	db := testDB(t) // changes RawBatch, so not parallel
	ctx := context.Background()
	old := RawBatch
	RawBatch = 3
	t.Cleanup(func() { RawBatch = old })
	now := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	keep := 90 * 24 * time.Hour
	inside, outside := now.Add(-keep+24*time.Hour), now.Add(-keep-24*time.Hour)
	var evs []events.Event
	for i := range 8 { // more than two batches
		evs = append(evs, events.Event{At: outside, Repo: "acme/app", Kind: events.PROpened, PR: i + 1})
	}
	evs = append(evs, events.Event{At: inside, Repo: "acme/app", Kind: events.PROpened, PR: 99})
	if err := db.AddEvents(ctx, evs, now); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		id string
		at time.Time
	}{{"keep", inside}, {"gone", outside}} {
		rep := fullReport("acme/app", c.id)
		rep.StartedAt, rep.EndedAt = "", "" // received long ago: its times would be in the future
		if _, _, err := db.AddUsageReport(ctx, rep, UsageMeta{ReceivedAt: c.at}); err != nil {
			t.Fatal(err)
		}
	}
	for _, s := range []launcher.Start{
		{ID: "s-0000000001", Repo: "acme/app", LauncherID: "l-aaaaaaaaaaaa", Role: launcher.RoleBuilder, Rule: "new_work", At: inside, Result: launcher.ResultPending},
		{ID: "s-0000000002", Repo: "acme/app", LauncherID: "l-aaaaaaaaaaaa", Role: launcher.RoleBuilder, Rule: "new_work", At: outside, Result: launcher.ResultPending},
	} {
		if err := db.AddStart(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	count := func(table string) int {
		var n int
		if err := db.pool.QueryRow(ctx, "SELECT count(*) FROM "+table).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	// Another copy, of an older version (an advisory lock), holds the lock:
	// nothing is deleted.
	setBoth(t, db, true)
	other, err := db.pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := other.Exec(ctx, "SELECT pg_advisory_lock($1)", rawCleanupLock); err != nil {
		t.Fatal(err)
	}
	if r, err := db.CleanupRaw(ctx, now, keep); err != nil || !r.Busy || count("events") != 9 {
		t.Fatalf("while another copy runs: %+v %v, %d events", r, err, count("events"))
	}
	if _, err := other.Exec(ctx, "SELECT pg_advisory_unlock($1)", rawCleanupLock); err != nil {
		t.Fatal(err)
	}
	other.Release()

	r, err := db.CleanupRaw(ctx, now, keep)
	if err != nil || r.Busy || r.Events != 8 || r.Starts != 1 || r.Usage != 1 || r.EventsBytes <= 0 {
		t.Fatalf("cleanup: %+v %v; want 8 events, 1 start, 1 usage row", r, err)
	}
	if count("events") != 1 || count("launcher_starts") != 1 || count("usage_reports") != 1 {
		t.Fatalf("left: %d events, %d starts, %d reports; want 1 each", count("events"), count("launcher_starts"), count("usage_reports"))
	}
	if r, err := db.CleanupRaw(ctx, now, keep); err != nil || r.Events+r.Starts+r.Usage != 0 {
		t.Fatalf("second run: %+v %v", r, err)
	}
}

// Two stops of one start at once, with writes to the same start landing
// meanwhile, all find the start; exactly one is first (#2723).
func TestStopStartRacingWrites(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 18, 6, 0, 0, 0, time.UTC)
	s := launcher.Start{ID: "s-00000000f2", Repo: "acme/app", LauncherID: "l-aaaaaaaaaaaa", Role: launcher.RoleBuilder, Rule: "new_work",
		Reason: "Mergepace started you.", At: now.Add(-5 * time.Minute), Result: launcher.ResultSent}
	if err := db.AddStart(ctx, s); err != nil {
		t.Fatal(err)
	}
	const n = 8
	type answer struct {
		st  StartStop
		ok  bool
		err error
	}
	got := make(chan answer, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			// Every write moves the row, as an update does.
			if _, err := db.SetStartOutcome(ctx, "acme/app", "s-00000000f2", launcher.ResultSent, "run-1", "started"); err != nil {
				t.Error(err)
			}
		}()
		go func() {
			defer wg.Done()
			st, ok, err := db.StopStart(ctx, "acme/app", "s-00000000f2", now, "octo", 7)
			got <- answer{st, ok, err}
		}()
	}
	wg.Wait()
	close(got)
	firsts := 0
	for a := range got {
		if a.err != nil || !a.ok {
			t.Fatalf("a stop answered ok=%v err=%v: want the start found", a.ok, a.err)
		}
		if a.st.First {
			firsts++
		}
	}
	if firsts != 1 {
		t.Fatalf("%d stops were first, want exactly 1", firsts)
	}
	if stopped, err := db.StartStopped(ctx, "acme/app", "s-00000000f2"); err != nil || !stopped {
		t.Fatalf("after the stops: stopped=%v err=%v", stopped, err)
	}
}

// The files added to a claim (claim_paths_added, #2749) are saved with
// their event, as a claim's are; other kinds save none.
func TestEventPathsKeptForAddedFiles(t *testing.T) {
	t.Parallel()
	paths := events.ClaimPaths([]string{"web/a_test.go"})
	for kind, want := range map[string]int{events.ClaimGranted: 1, events.ClaimPathsAdded: 1, events.PROpened: 0} {
		if got := eventPaths(events.Event{Kind: kind, Paths: paths}); len(got) != want {
			t.Errorf("%s saves %v, want %d paths", kind, got, want)
		}
	}
}

// Deleting an organization's data takes its repositories' and projects'
// settings, which can change merge decisions: the batch that does it
// queues the organization's recheck in its own transaction and wakes this
// copy for it, so the "may merge" results posted there are held first
// (#2898). An organization with no such settings queues none.
func TestDeleteOrgQueuesRecheck(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC()
	var kicks atomicCount
	db.OnRechecks(kicks.add)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.pool.Exec(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	for _, r := range []Repository{appRepo, {Host: "github.com", OwnerID: "300", RepoID: "400", OwnerLogin: "quiet", Name: "quiet/app"}} {
		exec(`INSERT INTO repo_settings (repo, settings, host, repo_id, updated_at) VALUES ($1, '{}', $2, $3, now())`, r.Name, r.Host, r.RepoID)
	}
	if _, err := db.SetSetting(ctx, repoRef(appRepo), alice, levels.RiskyFiles, []string{"**/billing/**"}, 0, "Risky files: 1 pattern."); err != nil {
		t.Fatal(err)
	}
	exec(`DELETE FROM level_rechecks`)
	kicks.take()
	deleteAll := func(org, ownerID string) {
		t.Helper()
		if _, err := db.AskOrgDelete(ctx, OrgDelete{Org: org, Host: "github.com", OwnerID: ownerID, By: "octo"}, now); err != nil {
			t.Fatal(err)
		}
		for range 200 {
			d, ok, err := db.DeleteOrgBatch(ctx, now, 1000)
			if err != nil {
				t.Fatal(err)
			}
			if !ok || !d.Finished.IsZero() {
				return
			}
		}
		t.Fatalf("%s: not finished", org)
	}

	deleteAll("quiet", "300")
	if got := pendingRechecks(t, db); len(got) != 0 {
		t.Errorf("an organization with no settings queued %q", got)
	}
	if n := kicks.take(); n != 0 {
		t.Errorf("%d kicks with nothing queued", n)
	}

	deleteAll("fabrikam", "100")
	var left int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM level_settings WHERE level_key = $1`, RepoKey(appRepo.Host, appRepo.RepoID)).Scan(&left); err != nil || left != 0 {
		t.Fatalf("settings left: %d, %v", left, err)
	}
	v, err := db.SettingsVersion(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := pendingRechecks(t, db), []string{fmt.Sprintf("org github.com:100 fabrikam@%d", v)}; !reflect.DeepEqual(got, want) {
		t.Errorf("queued %q, want %q", got, want)
	}
	if n := kicks.take(); n == 0 {
		t.Error("this copy wasn't woken for the recheck")
	}
	got, err := db.TakeRechecks(ctx, 0, 10)
	if err != nil || len(got) != 1 || got[0].Kind != levels.Org || got[0].Name != "fabrikam" {
		t.Fatalf("the recheck isn't free to take at once: %+v, %v", got, err)
	}
}

// An organization whose ID isn't known gets a recheck key of its own,
// never another organization's.
func TestOrgRecheckKey(t *testing.T) {
	t.Parallel()
	if got := orgRecheckKey(OrgDelete{Org: "fabrikam", Host: "github.com", OwnerID: "100"}); got != "github.com:100" {
		t.Errorf("with its ID: %q", got)
	}
	a := orgRecheckKey(OrgDelete{Org: "a", Host: "github.com"})
	b := orgRecheckKey(OrgDelete{Org: "b", Host: "github.com"})
	if a == b || a == "github.com:" {
		t.Errorf("without IDs: %q and %q", a, b)
	}
}

// #3316: StatsStarts reads every start of the stats window, newest first,
// where RecentStarts stops at the pages' 1,000; past MaxStatsStarts it
// keeps the newest. Since and the repository (any case) still bound it.
func TestStatsStarts(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	// add puts n starts in repo, one every step back from now, in one
	// statement so the test stays fast.
	add := func(repo, prefix string, n int, step time.Duration) {
		t.Helper()
		if _, err := db.pool.Exec(ctx, `INSERT INTO launcher_starts (repo, id, launcher_id, role, rule, reason, task, pr, head, review_id, at, result)
			SELECT $1, $2 || lpad(i::text, 8, '0'), 'l-aaaaaaaaaaaa', 'builder', 'new_work', '', '', 0, '', '',
				$3::timestamptz - i * $4::interval, 'sent'
			FROM generate_series(1, $5::int) AS i`, repo, prefix, now, step, n); err != nil {
			t.Fatal(err)
		}
	}
	add("acme/app", "s-a", 1500, 40*time.Second)
	add("acme/other", "s-o", 10, time.Minute)
	add("acme/app", "s-z", 5, 60*time.Hour) // 60 hours and more ago: before the window
	since := now.Add(-51 * time.Hour)

	got, err := db.StatsStarts(ctx, "Acme/App", since)
	if err != nil || len(got) != 1500 {
		t.Fatalf("StatsStarts: %d starts, %v; want all 1,500 of the window", len(got), err)
	}
	if got[0].ID != "s-a00000001" || got[len(got)-1].ID != "s-a00001500" || got[0].Repo != "acme/app" {
		t.Errorf("StatsStarts: first %s, last %s; want newest first, s-a00000001 to s-a00001500", got[0].ID, got[len(got)-1].ID)
	}
	if recent, err := db.RecentStarts(ctx, "acme/app", since); err != nil || len(recent) != maxRecentStarts || recent[0].ID != "s-a00000001" {
		t.Fatalf("RecentStarts: %d starts, %v; want the pages' newest %d unchanged", len(recent), err, maxRecentStarts)
	}

	// Past the cap, the newest MaxStatsStarts are kept.
	add("acme/big", "s-b", MaxStatsStarts+3, time.Second)
	big, err := db.StatsStarts(ctx, "acme/big", now.Add(-24*time.Hour))
	if err != nil || len(big) != MaxStatsStarts || big[0].ID != "s-b00000001" || big[len(big)-1].ID != fmt.Sprintf("s-b%08d", MaxStatsStarts) {
		t.Fatalf("StatsStarts past the cap: %d starts, %v; want the newest %d", len(big), err, MaxStatsStarts)
	}
}

// orgKeepsRepoTable names tables with a repo column that "Delete this
// organization's data" leaves on purpose, and why. Any other table with a
// repo column must be in orgDeleteStages (#3402).
var orgKeepsRepoTable = map[string]string{
	"level_pending":     "bookkeeping of the one-time move of settings to levels: a repository's name and a stricter setting still waiting, removed once its level has it",
	"levels_copy_tries": "bookkeeping of the one-time move of settings to levels: a repository's name and its tries, kept apart from the settings people edit",
	"org_month_merges":  "the monthly merge cap's count (#90): deleting an organization's data mustn't start its month again; rows go after two months",
}

// Every table with a repo column is deleted with an organization's data or
// named as kept on purpose, so the next new table isn't left behind (#3402).
func TestDeleteOrgListsEveryRepoTable(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	listed := map[string]bool{}
	for _, st := range orgDeleteStages {
		listed[st.table] = true
	}
	rows, err := db.pool.Query(ctx, `SELECT DISTINCT c.table_name::text FROM information_schema.columns c
		JOIN information_schema.tables t USING (table_schema, table_name)
		WHERE c.table_schema = current_schema() AND c.column_name = 'repo' AND t.table_type = 'BASE TABLE'
		ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(tables, "own_tasks") {
		t.Fatalf("tables with a repo column %v: own_tasks missing", tables)
	}
	for _, table := range tables {
		if _, kept := orgKeepsRepoTable[table]; !listed[table] && !kept {
			t.Errorf("%s has a repo column but isn't in orgDeleteStages or orgKeepsRepoTable: add it to one", table)
		}
		if _, kept := orgKeepsRepoTable[table]; listed[table] && kept {
			t.Errorf("%s is both deleted and kept on purpose: remove it from orgKeepsRepoTable", table)
		}
	}
}

// "Delete this organization's data" takes its repositories' own task list,
// its change counter and its improvement proposals, and leaves other
// organizations' alone (#3402).
func TestDeleteOrgOwnTasksAndProposals(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC()
	for _, repo := range []string{"acme/app", "Acme/Web", "acme-two/app"} {
		for _, q := range []string{
			`INSERT INTO own_tasks (repo, ref, title, order_at, changed_at) VALUES ($1, 'own-1', 't', $2, $2)`,
			`INSERT INTO own_task_rate (repo, started, changes) VALUES ($1, $2, 1)`,
			`INSERT INTO proposals (repo, title, kind, change, change_key, created) VALUES ($1, 't', 'setting', '{}', 'k', $2)`,
			`INSERT INTO review_findings (repo, pr, review, pattern, at, saved) VALUES ($1, 1, 'r', 'p', $2, $2)`,
			`INSERT INTO review_findings_given (repo, pattern, start_id, start_at, saved) VALUES ($1, 'p', 's', $2, $2)`,
		} {
			if _, err := db.pool.Exec(ctx, q, repo, now); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := db.pool.Exec(ctx, `INSERT INTO merge_check_yes (repo_key, pr, repo, head) VALUES (lower($1), 1, $1, 'h')`, repo); err != nil {
			t.Fatal(err)
		}
		if _, err := db.pool.Exec(ctx, `INSERT INTO posted_checks (repo_key, pr, head, sig, status, posted_at) VALUES (lower($1), 1, 'h', 's', 'success', $2)`, repo, now); err != nil {
			t.Fatal(err)
		}
		if _, err := db.pool.Exec(ctx, `INSERT INTO replay_jobs (repo_key, days, id, repo, started, running, heartbeat) VALUES (lower($1), 30, 'j', $1, $2, false, $2)`, repo, now); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.AskOrgDelete(ctx, OrgDelete{Org: "acme", Host: "github.com", OwnerID: "7", By: "octo"}, now); err != nil {
		t.Fatal(err)
	}
	for range 200 { // one batch per table with rows, and more tables join
		d, _, err := db.DeleteOrgBatch(ctx, now, 1000)
		if err != nil {
			t.Fatal(err)
		}
		if !d.Finished.IsZero() {
			break
		}
	}
	for _, table := range []string{"own_tasks", "own_task_rate", "proposals", "review_findings", "review_findings_given", "merge_check_yes", "replay_jobs"} {
		rows, err := db.pool.Query(ctx, `SELECT repo FROM `+table+` ORDER BY repo`)
		if err != nil {
			t.Fatal(err)
		}
		left, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil || !slices.Equal(left, []string{"acme-two/app"}) {
			t.Errorf("%s left = %v, %v; want only acme-two/app's", table, left, err)
		}
	}
	rows, err := db.pool.Query(ctx, `SELECT repo_key FROM posted_checks ORDER BY repo_key`)
	if err != nil {
		t.Fatal(err)
	}
	if left, err := pgx.CollectRows(rows, pgx.RowTo[string]); err != nil || !slices.Equal(left, []string{"acme-two/app"}) {
		t.Errorf("posted_checks left = %v, %v; want only acme-two/app's", left, err)
	}
}

// #2972: the newest server_version_changed is read back however old, so a
// restart on the same version (or another server copy) finds it counted.
func TestKeptLongerEventsKeepsTheNewestDeploy(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	old := now.Add(-72 * time.Hour)
	if err := db.AddEvents(ctx, []events.Event{
		{At: old, Repo: "acme/app", Kind: events.ServerVersionChanged, Detail: "v1"},
		{At: now.Add(-time.Minute), Repo: "acme/app", Kind: events.ReviewHandedOut, PR: 1, Detail: "abc s-1"},
	}, now); err != nil {
		t.Fatal(err)
	}
	count := func(list []events.Event) (n int) {
		for _, e := range list {
			if e.Kind == events.ServerVersionChanged && e.Detail == "v1" {
				n++
			}
		}
		return n
	}
	all, err := db.KeptLongerEvents(ctx, 5, 100, now)
	if err != nil || count(all) != 1 {
		t.Fatalf("at start: %+v %v", all, err)
	}
	one, err := db.Events().KeptLonger(ctx, "acme/app", now)
	if err != nil || count(one) != 1 {
		t.Fatalf("for one repository: %+v %v", one, err)
	}
}

// duplicateMigrationNames returns one message for each name that two or more
// files of dir share after the number (0136_x.sql and 0140_x.sql). A number
// only orders migrations, and schema_migrations is keyed by the full file
// name, so shared numbers with different names are fine (#4397).
func duplicateMigrationNames(fsys fs.FS, dir string) ([]string, error) {
	entries, err := fs.ReadDir(fsys, dir)
	if err != nil {
		return nil, err
	}
	byName := map[string][]string{}
	for _, e := range entries {
		file := e.Name()
		if e.IsDir() || !strings.HasSuffix(file, ".sql") {
			continue
		}
		num, name, ok := strings.Cut(file, "_")
		if !ok || num == "" {
			name = file
		}
		byName[name] = append(byName[name], file)
	}
	var out []string
	for name, files := range byName {
		if len(files) > 1 {
			slices.Sort(files)
			out = append(out, fmt.Sprintf("%s share the name %q after the number: pick a different name for the new one", strings.Join(files, " and "), name))
		}
	}
	slices.Sort(out)
	return out, nil
}

func TestMigrationNamesAreUnique(t *testing.T) {
	t.Parallel()

	got, err := duplicateMigrationNames(migrations, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	for _, msg := range got {
		t.Error(msg)
	}
}

func TestDuplicateMigrationNames(t *testing.T) {
	t.Parallel()

	file := func(names ...string) fstest.MapFS {
		m := fstest.MapFS{}
		for _, n := range names {
			m["migrations/"+n] = &fstest.MapFile{Data: []byte("SELECT 1;")}
		}
		return m
	}
	// The same number with different names is allowed.
	if got, err := duplicateMigrationNames(file("0001_a.sql", "0001_b.sql", "0002_c.sql", "notes.txt"), "migrations"); err != nil || len(got) != 0 {
		t.Errorf("shared number: %q, %v; want none", got, err)
	}
	// The same name under two numbers is not.
	got, err := duplicateMigrationNames(file("0136_x.sql", "0140_x.sql", "0141_y.sql"), "migrations")
	want := `0136_x.sql and 0140_x.sql share the name "x.sql" after the number: pick a different name for the new one`
	if err != nil || len(got) != 1 || got[0] != want {
		t.Errorf("same name: %q, %v; want %q", got, err, want)
	}
}
