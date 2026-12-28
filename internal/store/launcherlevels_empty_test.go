package store

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/launcher"
)

// SentStarts counts in the database every start a launcher accepted in the
// days asked for, past the 1,000 RecentStarts answers with: not the refused
// ones, not older ones, not another repository's.
func TestEmptyRunsCountEverySentStart(t *testing.T) {
	t.Parallel()
	db, ctx := testDB(t), context.Background()
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	week := now.Add(-7 * 24 * time.Hour)
	add := func(repo string, first, n int, at time.Time, result launcher.Result) {
		t.Helper()
		if _, err := db.pool.Exec(ctx, `INSERT INTO launcher_starts (id, repo, launcher_id, role, rule, at, result)
			SELECT 's-' || lpad(i::text, 10, '0'), $1, 'l-aaaaaaaaaaaa', $2, 'new_work', $3, $4 FROM generate_series($5::int, $6::int) i`,
			repo, string(launcher.RoleBuilder), at, string(result), first, first+n-1); err != nil {
			t.Fatal(err)
		}
	}
	const sent = maxRecentStarts + 500
	add("acme/app", 0, sent, now.Add(-time.Hour), launcher.ResultSent)
	add("acme/app", 5000, 1, week, launcher.ResultSent) // the first moment counts
	add("acme/app", 5001, 3, now.Add(-time.Hour), launcher.ResultFailed)
	add("acme/app", 5010, 4, week.Add(-time.Second), launcher.ResultSent)
	add("acme/web", 5020, 5, now.Add(-time.Hour), launcher.ResultSent)

	if got, err := db.SentStarts(ctx, "Acme/App", week); err != nil || got != sent+1 {
		t.Fatalf("counted %d, %v; want %d", got, err, sent+1)
	}
	if recent, err := db.RecentStarts(ctx, "acme/app", week); err != nil || len(recent) != maxRecentStarts {
		t.Fatal(fmt.Sprintf("the read this replaces answered with %d", len(recent)), err)
	}
}
