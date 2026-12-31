package store

import (
	"context"
	"testing"
	"time"
)

// Not now hides one pattern of one repository for 14 days, kept in the
// database, so a new connection (a restart) sees it too (#1550).
func TestFindingsNotNow(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	if err := db.HideFindingNotNow(ctx, "Acme/App", "internal/web/*.go", now); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"", " ", "a\x00b"} {
		if err := db.HideFindingNotNow(ctx, "acme/app", p, now); err != nil {
			t.Fatal(err)
		}
	}
	hidden := func(db *DB, repo string, at time.Time) map[string]bool {
		t.Helper()
		got, err := db.FindingsNotNow(ctx, repo, at)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := hidden(db, "acme/app", now.Add(FindingNotNowFor-time.Minute)); len(got) != 1 || !got["internal/web/*.go"] {
		t.Fatalf("hidden before 14 days = %v, want only internal/web/*.go", got)
	}
	if got := hidden(db, "acme/other", now); len(got) != 0 {
		t.Fatalf("another repository has %v hidden", got)
	}
	if got := hidden(db, "acme/app", now.Add(FindingNotNowFor)); len(got) != 0 {
		t.Fatalf("hidden after 14 days = %v, want none", got)
	}
	// A restart: a new pool on the same database still has it.
	again := openTest(t, db.pool.Config().ConnString())
	if got := hidden(again, "acme/app", now.Add(time.Hour)); !got["internal/web/*.go"] {
		t.Fatalf("after a restart hidden = %v", got)
	}
	// Pressed again later: the time starts again, and rows past their time go.
	if err := db.HideFindingNotNow(ctx, "acme/app", "docs/*.md", now.Add(FindingNotNowFor+time.Hour)); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM findings_not_now WHERE repo = 'acme/app'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("%d rows kept, want 1: the run-out one is deleted", n)
	}
}
