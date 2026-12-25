package store

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/usage"
)

// buckets reads every bucket row.
func allBuckets(t *testing.T, db *DB) map[string][2]float64 {
	t.Helper()
	rows, err := db.pool.Query(context.Background(), `SELECT level_kind, lower(level_key), tier, bucket, reported, assumed FROM usage_buckets
		WHERE reported <> 0 OR assumed <> 0`)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][2]float64{}
	var kind, key, tier string
	var at time.Time
	var rep, as float64
	if _, err := pgx.ForEachRow(rows, []any{&kind, &key, &tier, &at, &rep, &as}, func() error {
		out[fmt.Sprintf("%s %s %s %s", kind, key, tier, at.UTC().Format(time.RFC3339))] = [2]float64{rep, as}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestRebuildBucketsMatchesIncremental(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	at := time.Date(2026, 11, 18, 10, 0, 0, 0, time.UTC)
	c := orgAndRepo()
	c.Levels = append(c.Levels, BudgetLevel{Kind: BudgetServer})
	c.RunLimits = map[string]int64{"builder": 150}
	addLauncher(t, db, "l-strong", "strong")
	addStart(t, db, "s-4a", "l-strong", "builder", "")
	addStart(t, db, "s-4b", "l-strong", "builder", "light")
	reserveKind(t, db, "s-4a", usage.ReserveTask, 100, at, "")
	reserveKind(t, db, "s-4b", usage.ReserveTask, 300, at, "")
	// A run with snapshots over several buckets, past its cap; one of them
	// ignored afterwards.
	addCounted(t, db, budgetReport("v1", "s-4a", "snapshot", 60), at, c)
	ign := addCounted(t, db, budgetReport("v2", "s-4a", "snapshot", 120), at.Add(10*time.Minute), c)
	addCounted(t, db, budgetReport("v3", "s-4a", "final", 200), at.Add(25*time.Minute), c)
	if _, err := db.IgnoreUsageReport(ctx, "acme/app", ign, "octo", at.Add(30*time.Minute), c); err != nil {
		t.Fatal(err)
	}
	// An agent that polls (one run ID over two reports) and a report with
	// no run at all: only in the repository's buckets.
	poll := budgetReport("p1", "", "snapshot", 40)
	poll.Run = "run-1"
	addCounted(t, db, poll, at.Add(5*time.Minute), c)
	poll.ReportID, poll.Tokens.Read = "p2", num(90)
	addCounted(t, db, poll, at.Add(40*time.Minute), c)
	addCounted(t, db, budgetReport("p3", "", "final", 25), at.Add(45*time.Minute), c)
	// A run that reported once and then went quiet: assumed.
	addCounted(t, db, budgetReport("b1", "s-4b", "snapshot", 50), at.Add(15*time.Minute), c)
	if _, err := db.EndRuns(ctx, "acme/app", []RunEnd{{StartID: "s-4b"}}, c, at.Add(4*time.Hour)); err != nil {
		t.Fatal(err)
	}
	want := allBuckets(t, db)
	if len(want) == 0 {
		t.Fatal("nothing was counted")
	}
	// A report ignored with no budget to take it out of (its levels had
	// none then): its buckets go wrong until the rebuild.
	stray := addCounted(t, db, budgetReport("x1", "s-4c", "final", 500), at.Add(50*time.Minute), c)
	if _, err := db.IgnoreUsageReport(ctx, "acme/app", stray, "octo", at.Add(55*time.Minute), nil); err != nil {
		t.Fatal(err)
	}
	if got := allBuckets(t, db); len(got) == len(want) && fmt.Sprint(got) == fmt.Sprint(want) {
		t.Fatal("the stray report didn't change the buckets")
	}
	// Another level's buckets are left alone.
	if _, err := db.pool.Exec(ctx, `INSERT INTO usage_buckets (level_kind, level_key, tier, bucket, reported) VALUES ('shared', 'p-9', '', $1, 7)`, at); err != nil {
		t.Fatal(err)
	}
	want["shared p-9  "+at.Format(time.RFC3339)] = [2]float64{7, 0}

	counts := func(repo string) (*BudgetCount, error) {
		if !strings.EqualFold(repo, "acme/app") {
			return nil, fmt.Errorf("asked about %s", repo)
		}
		return c, nil
	}
	err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		return RebuildBudgetBucketsTx(ctx, tx, []BucketScope{
			{Level: BudgetLevel{Kind: BudgetRepo, Key: "acme/app"}},
			{Level: BudgetLevel{Kind: BudgetOrg, Key: "github.com:1"}, Repos: []string{"Acme/App"}},
			{Level: BudgetLevel{Kind: BudgetServer}},
		}, counts, 7*24*time.Hour, at.Add(5*time.Hour))
	})
	if err != nil {
		t.Fatal(err)
	}
	got := allBuckets(t, db)
	for k, w := range want {
		if g := got[k]; math.Abs(g[0]-w[0]) > 1e-9 || math.Abs(g[1]-w[1]) > 1e-9 {
			t.Errorf("bucket %s: rebuilt %v, counted one by one %v", k, g, w)
		}
	}
	for k, g := range got {
		if _, ok := want[k]; !ok {
			t.Errorf("bucket %s: rebuilt %v, not counted one by one", k, g)
		}
	}

	// A shared budget left with no repositories: its buckets rebuilt are
	// empty, and an error reading how reports count stops the rebuild.
	err = pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		return RebuildBudgetBucketsTx(ctx, tx, []BucketScope{{Level: BudgetLevel{Kind: BudgetShared, Key: "p-9"}}}, counts, time.Hour, at.Add(5*time.Hour))
	})
	if err != nil {
		t.Fatal(err)
	}
	if rep, as := bucketSum(t, db, BudgetShared, "p-9"); rep != 0 || as != 0 {
		t.Errorf("shared budget without repositories: %v, %v", rep, as)
	}
	err = pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		return RebuildBudgetBucketsTx(ctx, tx, []BucketScope{{Level: BudgetLevel{Kind: BudgetOrg, Key: "github.com:1"}, Repos: []string{"acme/app"}}},
			func(string) (*BudgetCount, error) { return nil, errors.New("settings can't be read") }, time.Hour*24, at.Add(5*time.Hour))
	})
	if err == nil {
		t.Error("a rebuild without how reports count wasn't refused")
	}
}
