package store

import (
	"context"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/testdb"
	"github.com/mergepace/mergepace/internal/usage"
)

// testDB opens a fresh database (a copy of a template with every migration
// applied), or skips without MERGEPACE_TEST_DATABASE_URL. CI sets it to a
// throwaway PostgreSQL.
func testDB(t *testing.T) *DB {
	t.Helper()
	return openTest(t, testdb.Fresh(t, SchemaKey(), buildTemplate))
}

// buildTemplate brings an empty database's schema up to date.
func buildTemplate(ctx context.Context, url string) error {
	db, err := Open(ctx, url)
	if err != nil {
		return err
	}
	db.Close()
	return nil
}

func openTest(t *testing.T, url string) *DB {
	t.Helper()
	db, err := Open(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	return db
}

// testDBWith is a fresh database made with options for CREATE DATABASE,
// e.g. a character type: a copy of a template made once with those options
// and every migration applied.
func testDBWith(t *testing.T, options string) *DB {
	t.Helper()
	return openTest(t, testdb.FreshWith(t, SchemaKey(), options, buildTemplate))
}

// needICU skips the test unless the test server can make an ICU database
// (PostgreSQL 15 or later, built with ICU).
func needICU(t *testing.T) {
	t.Helper()
	url := os.Getenv("MERGEPACE_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("MERGEPACE_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	c, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(ctx)
	var version, icu int
	if err := c.QueryRow(ctx, "SELECT current_setting('server_version_num')::int, (SELECT count(*) FROM pg_collation WHERE collprovider = 'i')::int").Scan(&version, &icu); err != nil {
		t.Fatal(err)
	}
	if version < 150000 || icu == 0 {
		t.Logf("skipping: PostgreSQL %d has %d ICU collations; ICU databases need version 15 or later, built with ICU", version, icu)
		t.Skip("the test server has no ICU databases (needs PostgreSQL 15 or later, built with ICU)")
	}
}

func testLauncher(t *testing.T, id, repo string) launcher.Launcher {
	t.Helper()
	s, err := secret.NewSealer("0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	return launcher.Launcher{ID: id, Repo: repo, Kind: "webhook", Role: launcher.RoleBuilder,
		URL: "https://hooks.example.com/start", Sealed: s.Seal(id, "s3cret-token-value"),
		Created: time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC), CreatedBy: "octo"}
}

func num(n int64) *int64 { return &n }

// fullReport is a usage report with every field set.
func fullReport(repo, id string) usage.Report {
	pct := 23.5
	return usage.Report{
		Repo: repo, ReportID: id, StartID: "s-7f3c", Agent: "builder-a", Run: "session-1234", Role: "builder",
		Task: "#12", PR: 41, Kind: "final", StartedAt: "2026-11-01T10:00:00Z", EndedAt: "2026-11-01T10:45:30Z", End: "done",
		Tokens: usage.Tokens{Read: num(21000), Written: num(9000), CacheRead: num(1800000), CacheWrite: num(140000), Reasoning: num(0)},
		Models: []usage.ModelTokens{
			{Model: "model-a", Tokens: usage.Tokens{Read: num(20000), Written: num(8000)}},
			{Model: "model-b", Tokens: usage.Tokens{Read: num(1000), CacheRead: num(5)}},
		},
		Cost:   &usage.Cost{Micros: num(4120000), Currency: "USD", Estimate: true},
		Plan:   []usage.PlanWindow{{Window: "five_hour", UsedPercent: &pct, ResetsAt: "2026-11-01T13:00:00Z"}},
		Steps:  num(84),
		Review: &usage.Review{Findings: &usage.Findings{High: 0, Medium: 2, Low: 1}},
		Source: "example-source",
	}
}

type lockedWriter struct {
	mu *sync.Mutex
	w  *strings.Builder
}

func (l *lockedWriter) Write(b []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(b)
}

func TestPing(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	if err := db.Ping(context.Background()); err != nil {
		t.Fatalf("Ping on a live database: %v", err)
	}
	db.Close()
	if err := db.Ping(context.Background()); err == nil {
		t.Fatal("Ping after the pool was closed: want an error")
	}
}

// #4089: a start is saved with the tier of the work it was made for, so
// every read (a restart, another server copy) carries it; a start saved
// without one reads back with none.
func TestStartWorkTierSaved(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	for id, tier := range map[string]string{"s-00000000a1": "light", "s-00000000a2": ""} {
		st := launcher.Start{ID: id, Repo: "acme/app", LauncherID: "l-a", Role: launcher.RoleBuilder, Rule: "new_work", At: now, Result: launcher.ResultSent, WorkTier: tier}
		if err := db.AddStart(ctx, st); err != nil {
			t.Fatal(err)
		}
	}
	want := map[string]string{"s-00000000a1": "light", "s-00000000a2": ""}
	for id, tier := range want {
		st, ok, err := db.Start(ctx, "acme/app", id)
		if err != nil || !ok || st.WorkTier != tier {
			t.Fatalf("Start %s: %q %v %v, want %q", id, st.WorkTier, ok, err, tier)
		}
	}
	recent, err := db.RecentStarts(ctx, "acme/app", now.Add(-time.Hour))
	if err != nil || len(recent) != 2 {
		t.Fatal(recent, err)
	}
	for _, st := range recent {
		if st.WorkTier != want[st.ID] {
			t.Fatalf("RecentStarts %s: %q, want %q", st.ID, st.WorkTier, want[st.ID])
		}
	}
}

// #2447: NoteStartRefused keeps why start_info refused a start's run,
// read back with the start (Start, LastStarts), only while the start
// hasn't called in, and refuses a value that isn't a known refusal.
func TestNoteStartRefused(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	add := func(id string, calledIn bool) {
		t.Helper()
		st := launcher.Start{ID: id, Repo: "acme/app", LauncherID: "l-a", Role: launcher.RoleBuilder, Rule: "task", At: now, Result: launcher.ResultSent}
		if calledIn {
			st.CalledIn = now.Add(time.Minute)
		}
		if err := db.AddStart(ctx, st); err != nil {
			t.Fatal(err)
		}
	}
	add("s-00000000a1", false)
	add("s-00000000a2", true)
	refused := func(id string) launcher.Refusal {
		t.Helper()
		st, ok, err := db.Start(ctx, "acme/app", id)
		if err != nil || !ok {
			t.Fatal(ok, err)
		}
		return st.Refused
	}
	if got := refused("s-00000000a1"); got != "" {
		t.Fatalf("a new start: %q", got)
	}
	if ok, err := db.NoteStartRefused(ctx, "ACME/app", "s-00000000a1", launcher.RefusedNoAccess); err != nil || !ok {
		t.Fatalf("noting a refusal: %v %v", ok, err)
	}
	if ok, err := db.NoteStartRefused(ctx, "acme/app", "s-00000000a1", launcher.RefusedNoAccess); err != nil || ok {
		t.Fatalf("the same refusal again: %v %v, want no change", ok, err)
	}
	if got := refused("s-00000000a1"); got != launcher.RefusedNoAccess {
		t.Fatalf("read back: %q", got)
	}
	last, err := db.LastStarts(ctx, "acme/app", "l-a", 10)
	if err != nil || len(last) != 2 {
		t.Fatal(last, err)
	}
	for _, st := range last {
		if want := map[string]launcher.Refusal{"s-00000000a1": launcher.RefusedNoAccess}[st.ID]; st.Refused != want {
			t.Fatalf("LastStarts %s: %q, want %q", st.ID, st.Refused, want)
		}
	}
	if ok, err := db.NoteStartRefused(ctx, "acme/app", "s-00000000a2", launcher.RefusedTaken); err != nil || ok {
		t.Fatalf("a start that called in: %v %v, want no change", ok, err)
	}
	if ok, err := db.NoteStartRefused(ctx, "acme/app", "s-00000000a1", "anything"); err == nil || ok {
		t.Fatalf("an unknown refusal: %v %v, want an error", ok, err)
	}
	if got := refused("s-00000000a1"); got != launcher.RefusedNoAccess {
		t.Fatalf("after an unknown refusal: %q", got)
	}
}

// The audit log's events stay AuditEventsKeep (400 days) even when
// retention.raw_days is shorter; other events go at keep (#5083).
func TestDeleteOldEventsKeepsAuditLonger(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	add := func(kind string, age time.Duration) {
		if _, err := db.pool.Exec(ctx, `INSERT INTO events (at, repo, kind) VALUES ($1, 'acme/app', $2)`, now.Add(-age), kind); err != nil {
			t.Fatal(err)
		}
	}
	kinds := func() []string {
		rows, err := db.pool.Query(ctx, `SELECT kind || ' ' || ((extract(epoch FROM $1 - at) / 86400)::int)::text FROM events ORDER BY at`, now)
		if err != nil {
			t.Fatal(err)
		}
		list, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return list
	}
	day := 24 * time.Hour
	add("claim_granted", 100*day)
	add("setting_changed", 100*day)
	add("claim_granted", 401*day)
	add("setting_changed", 401*day)
	add("claim_granted", 10*day)
	if n, err := db.DeleteOldEvents(ctx, now, 90*day); err != nil || n != 3 {
		t.Fatalf("DeleteOldEvents(90 days) = %d, %v; want 3", n, err)
	}
	if got := strings.Join(kinds(), ", "); got != "setting_changed 100, claim_granted 10" {
		t.Fatalf("left after 90 days: %s", got)
	}
	// Past 400 days the audit event goes too, whatever keep says.
	if n, err := db.DeleteOldEvents(ctx, now.Add(301*day), 90*day); err != nil || n != 2 || len(kinds()) != 0 {
		t.Fatalf("DeleteOldEvents 301 days on = %d, %v, left %v; want 2 and none left", n, err, kinds())
	}
	// A keep longer than 400 days keeps the audit events that long too.
	add("setting_changed", 500*day)
	add("claim_granted", 500*day)
	if n, err := db.DeleteOldEvents(ctx, now, 730*day); err != nil || n != 0 {
		t.Fatalf("DeleteOldEvents(730 days) = %d, %v; want 0", n, err)
	}
}

// #723: a merged pull request's title is saved with its event, so Work ›
// Merged today names it after a restart; it is cut to events.TitleMax,
// kept only on pr_merged, and deleted with the repository's other events.
func TestEventTitleSavedAndReadBack(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	long := strings.Repeat("é", events.TitleMax+20)
	list := []events.Event{
		{At: now.Add(-3 * time.Minute), Repo: "acme/app", Kind: events.PRMerged, PR: 677, Title: "<b>Fix the login</b>"},
		{At: now.Add(-2 * time.Minute), Repo: "acme/app", Kind: events.PRMerged, PR: 678, Title: long},
		{At: now.Add(-time.Minute), Repo: "acme/app", Kind: events.ClaimGranted, Task: "#46", Title: "not a merge"},
	}
	if err := db.AddEvents(ctx, list, now); err != nil {
		t.Fatal(err)
	}
	got, err := db.Events().Recent(ctx, "acme/app", 10, now)
	if err != nil || len(got) != 3 {
		t.Fatalf("Recent = %d events, %v; want 3", len(got), err)
	}
	if got[2].Title != "<b>Fix the login</b>" {
		t.Errorf("merge #677's title read back %q; want it as it was given, as text", got[2].Title)
	}
	if r := []rune(got[1].Title); len(r) != events.TitleMax || r[len(r)-1] != '…' {
		t.Errorf("a long title read back with %d characters; want %d, ending in …", len(r), events.TitleMax)
	}
	if got[0].Title != "" {
		t.Errorf("a claim's title read back %q; want none: only merges keep one", got[0].Title)
	}
	all, err := db.RecentEvents(ctx, 10, 10, now)
	if err != nil || len(all) != 3 || all[2].Title != "<b>Fix the login</b>" {
		t.Fatalf("RecentEvents = %+v, %v; want the merge's title read back", all, err)
	}
	if n, err := db.DeleteOldEvents(ctx, now.Add(AuditEventsKeep+time.Hour), KeepEvents); err != nil || n != 3 {
		t.Fatalf("DeleteOldEvents = %d, %v; want all 3", n, err)
	}
	var left int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM events WHERE title <> ''`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("titles left after the events were deleted: %d, %v; want 0", left, err)
	}
}
