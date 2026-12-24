package store

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"
)

// #90: each merged agent pull request counts once in its organization's
// month (any case, whatever repository of the organization), a merge saved
// again counts once, the next month starts from 0, and months before the
// last one are forgotten as new merges are saved.
func TestOrgMonthMerges(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	dec := time.Date(2026, 12, 18, 23, 0, 0, 0, time.UTC)
	jan := time.Date(2027, 1, 1, 0, 0, 1, 0, time.UTC)
	count := func(org string, month time.Time) int {
		t.Helper()
		n, err := db.OrgMonthMerges(ctx, org, month)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := count("acme", dec); n != 0 {
		t.Fatalf("nothing saved: %d, want 0", n)
	}
	for _, m := range []struct {
		repo string
		pr   int
		at   time.Time
	}{
		{"acme/app", 1, dec},
		{"Acme/App", 1, dec.Add(time.Minute)}, // the same merge again
		{"acme/web", 1, dec},
		{"ACME/app", 2, time.Date(2026, 12, 1, 0, 0, 0, 0, time.FixedZone("EST", -5*3600))}, // 1 Dec 05:00 UTC
		{"other/app", 1, dec},
		{"noowner", 3, dec}, // no organization: nothing
	} {
		if err := db.AddOrgMerge(ctx, m.repo, m.pr, m.at); err != nil {
			t.Fatal(err)
		}
	}
	if n := count("ACME", dec); n != 3 {
		t.Fatalf("acme in December: %d, want 3", n)
	}
	if n := count("other", dec); n != 1 {
		t.Fatalf("other in December: %d, want 1", n)
	}
	// The month rolls over: January starts from 0, December stays.
	if n := count("acme", jan); n != 0 {
		t.Fatalf("acme in January: %d, want 0", n)
	}
	if err := db.AddOrgMerge(ctx, "acme/app", 9, jan); err != nil {
		t.Fatal(err)
	}
	if a, b := count("acme", jan), count("acme", dec); a != 1 || b != 3 {
		t.Fatalf("January %d, December %d: want 1 and 3", a, b)
	}
	// A merge in March forgets December (before February), not other's.
	if err := db.AddOrgMerge(ctx, "acme/app", 10, time.Date(2027, 3, 2, 0, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	if n := count("acme", dec); n != 0 {
		t.Fatalf("December after March: %d, want 0 (forgotten)", n)
	}
	var rows int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM org_month_merges WHERE org = 'acme' AND month < '2027-01-01'`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("December's rows left: %d, %v", rows, err)
	}
	if n := count("other", dec); n != 1 {
		t.Fatalf("other in December after acme's March: %d, want 1", n)
	}
}

// One grace a month: the first ask starts it, later asks read the same
// start, and the next month starts its own.
func TestGraceOnce(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	jan := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	first := time.Date(2027, 1, 10, 12, 0, 0, 0, time.UTC)
	got, err := db.GraceStart(ctx, "Acme", jan, first)
	if err != nil || !got.Equal(first) {
		t.Fatalf("first ask: %v, %v; want %v", got, err, first)
	}
	if got, err := db.GraceStart(ctx, "acme", jan, first.Add(72*time.Hour)); err != nil || !got.Equal(first) {
		t.Fatalf("second ask: %v, %v; want the first start %v", got, err, first)
	}
	feb := time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC)
	if got, err := db.GraceStart(ctx, "acme", feb, feb.Add(time.Hour)); err != nil || !got.Equal(feb.Add(time.Hour)) {
		t.Fatalf("next month: %v, %v", got, err)
	}
}

// Runs that ask at once all read the same start, none an error.
func TestGraceStartAtOnce(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	jan := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	for round := range 5 {
		org := fmt.Sprintf("acme%d", round)
		var wg sync.WaitGroup
		errs := make(chan error, 8)
		got := make(chan time.Time, 8)
		for i := range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				at, err := db.GraceStart(ctx, org, jan, jan.Add(time.Duration(i)*time.Minute))
				errs <- err
				got <- at
			}()
		}
		wg.Wait()
		close(errs)
		close(got)
		for err := range errs {
			if err != nil {
				t.Fatalf("%s: %v", org, err)
			}
		}
		var first time.Time
		for at := range got {
			if first.IsZero() {
				first = at
			} else if !at.Equal(first) {
				t.Fatalf("%s: starts %v and %v; want one", org, first, at)
			}
		}
	}
}

// A workspace's accounts count their merges together, and its grace is
// the earliest of theirs; an account in no workspace counts alone, as
// before.
func TestWorkspaceMergesAndGrace(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	day3 := time.Date(2027, 1, 3, 10, 0, 0, 0, time.UTC)
	workspaceOf(t, db, "acme", "beta", "gamma")
	for _, m := range []struct {
		repo string
		pr   int
	}{{"acme/app", 1}, {"Beta/web", 2}, {"beta/web", 3}, {"beta/web", 3}, {"solo/x", 4}} {
		if err := db.AddOrgMerge(ctx, m.repo, m.pr, day3); err != nil {
			t.Fatal(err)
		}
	}
	for org, want := range map[string]int{"acme": 3, "BETA": 3, "gamma": 3, "solo": 1} {
		if n, err := db.OrgMonthMerges(ctx, org, day3); err != nil || n != want {
			t.Errorf("%s's merges this month: %d (%v); want %d", org, n, err, want)
		}
	}
	if n, _ := db.OrgMonthMerges(ctx, "acme", day3.AddDate(0, 1, 0)); n != 0 {
		t.Errorf("next month: %d; want 0", n)
	}
	// Two graces saved before the accounts counted together: the earliest
	// is the workspace's, and no third one starts.
	for org, at := range map[string]time.Time{"beta": day3.Add(time.Hour), "acme": day3} {
		if _, err := db.pool.Exec(ctx, `INSERT INTO org_cap_grace (org, month, started_at) VALUES ($1, '2027-01-01', $2)`, org, at); err != nil {
			t.Fatal(err)
		}
	}
	later := day3.AddDate(0, 0, 2)
	for _, org := range []string{"beta", "gamma"} {
		if got, err := db.GraceStart(ctx, org, later, later); err != nil || !got.Equal(day3) {
			t.Errorf("%s's grace starts %v (%v); want the earliest, day 3", org, got, err)
		}
	}
	var n int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM org_cap_grace`).Scan(&n); err != nil || n != 2 {
		t.Errorf("graces saved: %d (%v); want the 2 there were", n, err)
	}
	if got, err := db.GraceStart(ctx, "solo", later, later); err != nil || !got.Equal(later) {
		t.Errorf("solo's grace starts %v (%v); want its own, now", got, err)
	}
}
