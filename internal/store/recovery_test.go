package store

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

// #137: at most one check is open per repository, a closed one can't be
// closed again, the last check reads back with how it ended, and old
// closed checks go as new ones open.
func TestRecoveryChecks(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)

	if _, found, err := db.LastRecoveryCheck(ctx, "acme/app"); err != nil || found {
		t.Fatalf("no check yet: found=%v err=%v", found, err)
	}
	id, opened, err := db.OpenRecoveryCheck(ctx, "Acme/App", "main_red@main", "model", "c-1", now.Add(30*time.Minute), now)
	if err != nil || !opened || id == 0 {
		t.Fatalf("open: id=%d opened=%v err=%v", id, opened, err)
	}
	if _, again, err := db.OpenRecoveryCheck(ctx, "acme/app", "x", "rules", "", now.Add(time.Hour), now); err != nil || again {
		t.Fatalf("a second open check: opened=%v err=%v", again, err)
	}
	if _, other, err := db.OpenRecoveryCheck(ctx, "acme/web", "x", "rules", "", now.Add(time.Hour), now); err != nil || !other {
		t.Fatalf("another repository: opened=%v err=%v", other, err)
	}
	// A due time not after now opens nothing: the next check would have no wait.
	for _, due := range []time.Time{{}, now} {
		if _, opened, err := db.OpenRecoveryCheck(ctx, "acme/api", "x", "rules", "", due, now); !errors.Is(err, ErrRecoveryDue) || opened {
			t.Fatalf("due %v: opened=%v err=%v", due, opened, err)
		}
	}
	if _, found, err := db.LastRecoveryCheck(ctx, "acme/api"); err != nil || found {
		t.Fatalf("a refused open saved a check: found=%v err=%v", found, err)
	}
	last, found, err := db.LastRecoveryCheck(ctx, "ACME/app")
	if err != nil || !found || !last.Open() || last.StuckKey != "main_red@main" || last.Helper != "model" || last.Connection != "c-1" || !last.Due.Equal(now.Add(30*time.Minute)) {
		t.Fatalf("last open: %+v found=%v err=%v", last, found, err)
	}

	long := strings.Repeat("é", recoveryAnswerMax)
	end := RecoveryEnd{Answer: long, Action: "start_fixer", Target: "main", Sure: "high", Decision: "act", Result: "started a fixer", Told: `Suggested by x: "y"`}
	if err := db.CloseRecoveryCheck(ctx, id, end, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := db.CloseRecoveryCheck(ctx, id, end, now.Add(2*time.Minute)); !errors.Is(err, ErrRecoveryNotOpen) {
		t.Fatalf("closed twice: %v", err)
	}
	last, _, err = db.LastRecoveryCheck(ctx, "acme/app")
	if err != nil || last.Open() || !last.Closed.Equal(now.Add(time.Minute)) || !last.Due.Equal(now.Add(30*time.Minute)) || last.Action != "start_fixer" || last.Decision != "act" || last.Told != `Suggested by x: "y"` {
		t.Fatalf("last closed: %+v err=%v", last, err)
	}
	if len(last.Answer) > recoveryAnswerMax || !strings.HasPrefix(last.Answer, "éé") || strings.ContainsRune(last.Answer, '\uFFFD') {
		t.Fatalf("answer kept as %d bytes, not cut on a whole character", len(last.Answer))
	}

	// Closed, a new one may open; an old closed one goes as it does.
	later := now.Add(KeepRecoveryChecks + time.Hour)
	if _, opened, err := db.OpenRecoveryCheck(ctx, "acme/app", "held@#4", "rules", "", later.Add(time.Hour), later); err != nil || !opened {
		t.Fatalf("open after close: opened=%v err=%v", opened, err)
	}
	var n int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM recovery_checks WHERE id = $1`, id).Scan(&n); err != nil || n != 0 {
		t.Fatalf("old closed check kept: %d, %v", n, err)
	}
}

// Two copies opening at once: exactly one opens the check.
func TestRecoveryCheckOpensOnceAcrossCopies(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	opens := 0
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			_, opened, err := db.OpenRecoveryCheck(ctx, "acme/app", "k", "rules", "", now.Add(time.Hour), now)
			if err != nil {
				t.Error(err)
			}
			if opened {
				mu.Lock()
				opens++
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if opens != 1 {
		t.Fatalf("%d copies opened a check, want 1", opens)
	}
}

// An action is tried once per key, the day's cap holds (a refused try saves
// nothing), a new day starts from 0, and old tries are forgotten.
func TestRecoveryTries(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 19, 23, 0, 0, 0, time.UTC)
	try := func(key string, at time.Time) bool {
		t.Helper()
		ok, err := db.TryRecoveryAction(ctx, "Acme/App", key, 2, at)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	if !try("update_branch|PR #1|abc", now) {
		t.Fatal("first try refused")
	}
	if try("update_branch|PR #1|abc", now) {
		t.Fatal("the same key tried twice")
	}
	if !try("run_again|PR #2|def", now) {
		t.Fatal("second action refused")
	}
	if try("start_fixer|main|2026-12-19", now) {
		t.Fatal("third action ran past the day's cap of 2")
	}
	if n, err := db.RecoveryActionsToday(ctx, "acme/app", now); err != nil || n != 2 {
		t.Fatalf("actions today: %d, %v", n, err)
	}
	tried, err := db.RecoveryTried(ctx, "acme/app", now)
	if err != nil || len(tried) != 2 || tried["start_fixer|main|2026-12-19"] {
		t.Fatalf("tried: %v, %v (a refused try must save nothing)", tried, err)
	}
	// The next UTC day starts from 0.
	tomorrow := now.Add(2 * time.Hour)
	if !try("start_fixer|main|2026-12-20", tomorrow) {
		t.Fatal("refused on a new day")
	}
	// Old tries are forgotten as checks open.
	gone := tomorrow.Add(KeepRecoveryTries + time.Hour)
	if _, _, err := db.OpenRecoveryCheck(ctx, "acme/app", "k", "rules", "", gone.Add(time.Hour), gone); err != nil {
		t.Fatal(err)
	}
	if tried, err := db.RecoveryTried(ctx, "acme/app", gone); err != nil || len(tried) != 0 {
		t.Fatalf("old tries remembered: %v, %v", tried, err)
	}
	var left int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM recovery_tries WHERE at < $1`, gone.Add(-KeepRecoveryTries)).Scan(&left); err != nil || left != 0 {
		t.Fatalf("old tries left in the table: %d, %v", left, err)
	}
}

// The day's cap holds across copies trying at once.
func TestRecoveryActionCapAcrossCopies(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	ran := 0
	var wg sync.WaitGroup
	for i := range 10 {
		wg.Go(func() {
			ok, err := db.TryRecoveryAction(ctx, "acme/app", "run_again|PR #"+string(rune('0'+i))+"|h", 3, now)
			if err != nil {
				t.Error(err)
			}
			if ok {
				mu.Lock()
				ran++
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if ran != 3 {
		t.Fatalf("%d actions ran, cap 3", ran)
	}
}

// A model connection's checks a month stop at its cap and start again the
// next month; a cap of 0 allows none.
func TestModelChecksMonthlyCap(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	dec := time.Date(2026, 12, 31, 23, 0, 0, 0, time.UTC)
	for i, want := range []bool{true, true, false} {
		if ok, err := db.CountModelCheck(ctx, "c-1", 2, dec); err != nil || ok != want {
			t.Fatalf("check %d: ok=%v err=%v, want %v", i+1, ok, err, want)
		}
	}
	if n, err := db.ModelChecksThisMonth(ctx, "c-1", dec); err != nil || n != 2 {
		t.Fatalf("this month: %d, %v", n, err)
	}
	if ok, err := db.CountModelCheck(ctx, "c-1", 2, dec.Add(2*time.Hour)); err != nil || !ok {
		t.Fatalf("new month: ok=%v err=%v", ok, err)
	}
	if ok, err := db.CountModelCheck(ctx, "c-2", 0, dec); err != nil || ok {
		t.Fatalf("cap 0: ok=%v err=%v", ok, err)
	}
}

// Deleting an organization's data deletes its recovery rows too: checks,
// tries, the repositories' counts and the counts of its model connections
// (kept as kind:organization:connection), and leaves another
// organization's alone.
func TestOrgDeleteRemovesRecoveryRows(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC()
	for _, repo := range []string{"acme/app", "other/app"} {
		if _, opened, err := db.OpenRecoveryCheck(ctx, repo, "main_red@main", "rules", "", now.Add(time.Hour), now); err != nil || !opened {
			t.Fatalf("open %s: opened=%v err=%v", repo, opened, err)
		}
		if ok, err := db.TryRecoveryAction(ctx, repo, "k1", 5, now); err != nil || !ok {
			t.Fatalf("try %s: ok=%v err=%v", repo, ok, err)
		}
	}
	for _, key := range []string{"model:Acme:c1", "agent:acme:c2", "model:other:c3"} {
		if ok, err := db.CountModelCheck(ctx, key, 5, now); err != nil || !ok {
			t.Fatalf("count %s: ok=%v err=%v", key, ok, err)
		}
	}
	deleteAccountData(t, db, "acme")
	for table, want := range map[string]int{"recovery_checks": 1, "recovery_tries": 1} {
		if n := countRows(t, db, `SELECT count(*) FROM `+table); n != want {
			t.Errorf("%s: %d rows left, want %d (other's)", table, n, want)
		}
	}
	// Actions' counts: other's one; checks' counts: other's one.
	if n := countRows(t, db, `SELECT count(*) FROM recovery_counts`); n != 2 {
		t.Errorf("recovery_counts: %d rows left, want 2 (other's actions and model count)", n)
	}
	if n := countRows(t, db, `SELECT count(*) FROM recovery_counts WHERE lower(split_part(owner, ':', 2)) = 'acme' OR split_part(owner, '/', 1) = 'acme'`); n != 0 {
		t.Errorf("%d of acme's counts are left", n)
	}
}
