package store

import (
	"context"
	"fmt"
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/usage"
)

// budgetReport is a report of read tokens only, so its usage is n.
func budgetReport(id, start, kind string, n int64) usage.Report {
	return usage.Report{Repo: "acme/app", ReportID: id, StartID: start, Kind: kind, Tokens: usage.Tokens{Read: num(n)}}
}

// orgAndRepo are an organization's and the repository's budgets.
func orgAndRepo() *BudgetCount {
	return &BudgetCount{Levels: []BudgetLevel{{Kind: BudgetRepo, Key: "acme/app"}, {Kind: BudgetOrg, Key: "github.com:1"}}}
}

// addStart records start id of acme/app with role, through launcher l;
// tier is the start's own (a waiting worker's), "" for its launcher's.
func addStart(t *testing.T, db *DB, id, l, role, tier string) {
	t.Helper()
	if _, err := db.pool.Exec(context.Background(), `INSERT INTO launcher_starts (repo, id, launcher_id, role, at, result, tier)
		VALUES ('acme/app', $1, $2, $3, now(), 'sent', $4)`, id, l, role, tier); err != nil {
		t.Fatal(err)
	}
}

// addLauncher records launcher id of acme/app with tier.
func addLauncher(t *testing.T, db *DB, id, tier string) {
	t.Helper()
	if _, err := db.pool.Exec(context.Background(), `INSERT INTO launchers (id, repo, kind, role, url, secret, created, tier)
		VALUES ($1, 'acme/app', 'webhook', 'builder', 'https://example.test', '\x00', now(), $2)`, id, tier); err != nil {
		t.Fatal(err)
	}
}

// bucketSum is what a level's buckets hold: reported and assumed usage.
func bucketSum(t *testing.T, db *DB, kind, key string) (reported, assumed float64) {
	t.Helper()
	if err := db.pool.QueryRow(context.Background(), `SELECT coalesce(sum(reported), 0), coalesce(sum(assumed), 0) FROM usage_buckets
		WHERE level_kind = $1 AND lower(level_key) = lower($2)`, kind, key).Scan(&reported, &assumed); err != nil {
		t.Fatal(err)
	}
	return reported, assumed
}

// reserve adds an open reservation for start.
func reserve(t *testing.T, db *DB, start string, high float64, created time.Time) int64 {
	t.Helper()
	var id int64
	if err := db.pool.QueryRow(context.Background(), `INSERT INTO usage_reservations (repo, start_id, kind, tier, high_end, created)
		VALUES ('acme/app', $1, 'task', 'strong', $2, $3) RETURNING id`, start, high, created).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

type reservationRow struct {
	used float64
	why  string
	open bool
}

func reservation(t *testing.T, db *DB, id int64) reservationRow {
	t.Helper()
	var r reservationRow
	var at *time.Time
	if err := db.pool.QueryRow(context.Background(), `SELECT used, released_why, released_at FROM usage_reservations WHERE id = $1`, id).Scan(&r.used, &r.why, &at); err != nil {
		t.Fatal(err)
	}
	r.open = at == nil
	return r
}

func addCounted(t *testing.T, db *DB, r usage.Report, at time.Time, c *BudgetCount) int64 {
	t.Helper()
	id, _, err := db.AddUsageReport(context.Background(), r, UsageMeta{ReceivedAt: at, Count: c})
	if err != nil {
		t.Fatalf("report %s: %v", r.ReportID, err)
	}
	return id
}

func TestBudgetSnapshotsThenFinal(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	at := time.Date(2026, 11, 18, 10, 3, 0, 0, time.UTC)
	c := orgAndRepo()
	addLauncher(t, db, "l-strong", "strong")
	addStart(t, db, "s-a1", "l-strong", "builder", "")
	first := reserve(t, db, "s-a1", 100, at.Add(-time.Hour))
	second := reserve(t, db, "s-a1", 50, at.Add(-30*time.Minute))
	other := reserve(t, db, "s-b2", 80, at.Add(-time.Hour))

	check := func(step string, repo, org float64, firstUsed, secondUsed float64) {
		t.Helper()
		if got, _ := bucketSum(t, db, BudgetRepo, "acme/app"); got != repo {
			t.Errorf("%s: repository buckets %v, want %v", step, got, repo)
		}
		if got, _ := bucketSum(t, db, BudgetOrg, "github.com:1"); got != org {
			t.Errorf("%s: organization buckets %v, want %v", step, got, org)
		}
		if r := reservation(t, db, first); r.used != firstUsed {
			t.Errorf("%s: oldest reservation used %v, want %v", step, r.used, firstUsed)
		}
		if r := reservation(t, db, second); r.used != secondUsed {
			t.Errorf("%s: newer reservation used %v, want %v", step, r.used, secondUsed)
		}
	}

	addCounted(t, db, budgetReport("r1", "s-a1", "snapshot", 60), at, c)
	check("first snapshot", 60, 60, 60, 0)
	// The same totals again under a new report ID, a lower total, and the
	// same report ID again: nothing new.
	addCounted(t, db, budgetReport("r2", "s-a1", "snapshot", 60), at.Add(time.Minute), c)
	addCounted(t, db, budgetReport("r3", "s-a1", "snapshot", 40), at.Add(2*time.Minute), c)
	addCounted(t, db, budgetReport("r1", "s-a1", "snapshot", 60), at.Add(3*time.Minute), c)
	check("repeated snapshot", 60, 60, 60, 0)
	// Only what is new, oldest reservation first, each up to its high end.
	addCounted(t, db, budgetReport("r4", "s-a1", "snapshot", 130), at.Add(15*time.Minute), c)
	check("second snapshot", 130, 130, 100, 30)
	if r := reservation(t, db, first); !r.open {
		t.Error("a snapshot released a reservation")
	}
	// The final report: the rest above reservation, every open
	// reservation of the run released; another run's left alone.
	addCounted(t, db, budgetReport("r5", "s-a1", "final", 260), at.Add(25*time.Minute), c)
	check("final", 260, 260, 100, 50)
	for _, id := range []int64{first, second} {
		if r := reservation(t, db, id); r.open || r.why != "final" {
			t.Errorf("reservation %d after the final report: %+v", id, r)
		}
	}
	if r := reservation(t, db, other); !r.open || r.used != 0 {
		t.Errorf("another run's reservation: %+v", r)
	}
	// Buckets are 10 minutes, by tier; a level without a budget has none.
	var n int
	var tiers string
	db.pool.QueryRow(context.Background(), `SELECT count(*), string_agg(DISTINCT tier, ',') FROM usage_buckets WHERE level_kind = 'repo'`).Scan(&n, &tiers)
	if n != 3 || tiers != "strong" {
		// the launcher's tier: the start went through it
		t.Errorf("repository buckets: %d rows, tiers %q (want 3, strong)", n, tiers)
	}
	var b time.Time
	db.pool.QueryRow(context.Background(), `SELECT min(bucket) FROM usage_buckets`).Scan(&b)
	if !b.Equal(time.Date(2026, 11, 18, 10, 0, 0, 0, time.UTC)) {
		t.Errorf("first bucket starts %v", b)
	}
	if got, _ := bucketSum(t, db, BudgetOrg, "github.com:2"); got != 0 {
		t.Errorf("a level without a budget got buckets: %v", got)
	}
}

func TestBudgetRunCap(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	at := time.Date(2026, 11, 18, 10, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		start   string
		limit   int64
		twice   bool
		reserve float64
		org     float64
	}{
		{start: "s-c1", limit: 100, org: 100},                // over the per-run limit: capped in shared budgets
		{start: "s-c2", twice: true, reserve: 40, org: 80},   // the default: twice what the run reserved
		{start: "s-c3", twice: true, org: 250},               // nothing reserved: counted in full
		{start: "s-c4", limit: 1000, twice: true, org: 250},  // under the limit
		{start: "s-c5", limit: 100, twice: true, org: 100},   // a set limit wins over the default
		{start: "s-c6", twice: true, reserve: 200, org: 250}, // under twice reserved
	} {
		// The limit is the start's role's, whatever the report says.
		addStart(t, db, c.start, "l-1", "reviewer", "")
		count := &BudgetCount{Levels: []BudgetLevel{{Kind: BudgetRepo}, {Kind: BudgetOrg, Key: "org-" + c.start}, {Kind: BudgetServer}},
			RunLimits: map[string]int64{"reviewer": c.limit, "builder": 1}, TwiceReserved: c.twice}
		if c.reserve > 0 {
			reserve(t, db, c.start, c.reserve, at.Add(-time.Hour))
		}
		snap := budgetReport(c.start+"-1", c.start, "snapshot", 150)
		snap.Role = "builder"
		addCounted(t, db, snap, at, count)
		addCounted(t, db, budgetReport(c.start+"-2", c.start, "final", 250), at.Add(time.Minute), count)
		if got, _ := bucketSum(t, db, BudgetOrg, "org-"+c.start); got != c.org {
			t.Errorf("%s: organization counted %v, want %v", c.start, got, c.org)
		}
	}
	// The repository counts everything; the server is shared, like the
	// organization.
	if got, _ := bucketSum(t, db, BudgetRepo, "acme/app"); got != 6*250 {
		t.Errorf("repository counted %v, want %v", got, 6*250)
	}
	if got, _ := bucketSum(t, db, BudgetServer, ""); got != 100+80+250+250+100+250 {
		t.Errorf("server counted %v", got)
	}
}

func TestBudgetNoStartID(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	at := time.Date(2026, 11, 18, 10, 0, 0, 0, time.UTC)
	c := orgAndRepo()
	theirs := reserve(t, db, "s-d1", 500, at.Add(-time.Hour))
	poll := budgetReport("p1", "", "snapshot", 70)
	poll.Run = "session-9"
	addCounted(t, db, poll, at, c)
	poll.ReportID, poll.Tokens.Read = "p2", num(100)
	addCounted(t, db, poll, at.Add(time.Minute), c)
	poll.ReportID, poll.Kind = "p3", "final"
	addCounted(t, db, poll, at.Add(2*time.Minute), c)
	// Without a run ID each report counts on its own.
	addCounted(t, db, budgetReport("p4", "", "snapshot", 10), at, c)
	addCounted(t, db, budgetReport("p5", "", "snapshot", 10), at, c)
	if got, _ := bucketSum(t, db, BudgetRepo, "acme/app"); got != 120 {
		t.Errorf("repository counted %v, want 120 (a run's largest total, plus two reports on their own)", got)
	}
	if got, _ := bucketSum(t, db, BudgetOrg, "github.com:1"); got != 0 {
		t.Errorf("a report without a start ID counted %v in a shared budget", got)
	}
	if r := reservation(t, db, theirs); !r.open || r.used != 0 {
		t.Errorf("a report without a start ID covered another run's reservation: %+v", r)
	}
}

func TestBudgetLateReportAfterAssumed(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	at := time.Date(2026, 11, 18, 10, 0, 0, 0, time.UTC)
	c := orgAndRepo()
	c.RunLimits = map[string]int64{"builder": 60}
	addStart(t, db, "s-e1", "l-gone", "builder", "light")
	addCounted(t, db, budgetReport("l1", "s-e1", "snapshot", 30), at, c)
	// The run went quiet: 70 assumed for it (its high ends less what it
	// reported), its share in the organization capped at 60 in all.
	written := at.Add(3 * time.Hour)
	if _, err := db.pool.Exec(ctx, `INSERT INTO usage_assumed (repo, start_id, amount, written_at) VALUES ('acme/app', 's-e1', 70, $1)`, written); err != nil {
		t.Fatal(err)
	}
	for _, l := range []struct {
		kind, key string
		n         float64
	}{{BudgetRepo, "acme/app", 70}, {BudgetOrg, "github.com:1", 30}} {
		if _, err := db.pool.Exec(ctx, `INSERT INTO usage_buckets (level_kind, level_key, tier, bucket, assumed) VALUES ($1, $2, 'light', $3, $4)`,
			l.kind, l.key, written, l.n); err != nil {
			t.Fatal(err)
		}
	}
	// The late final report replaces the assumed usage, in its own
	// transaction: the assumed row is gone and only what's new is counted.
	addCounted(t, db, budgetReport("l2", "s-e1", "final", 50), written.Add(10*time.Minute), c)
	var left int
	db.pool.QueryRow(ctx, `SELECT count(*) FROM usage_assumed`).Scan(&left)
	if left != 0 {
		t.Errorf("%d assumed rows left after the late report", left)
	}
	if rep, as := bucketSum(t, db, BudgetRepo, "acme/app"); rep != 50 || as != 0 {
		t.Errorf("repository: reported %v, assumed %v (want 50, 0)", rep, as)
	}
	if rep, as := bucketSum(t, db, BudgetOrg, "github.com:1"); rep != 50 || as != 0 {
		t.Errorf("organization: reported %v, assumed %v (want 50, 0)", rep, as)
	}
}

func TestBudgetConcurrentReports(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	at := time.Date(2026, 11, 18, 10, 0, 0, 0, time.UTC)
	c := orgAndRepo()
	held := reserve(t, db, "s-f0", 15, at.Add(-time.Hour))
	var wg sync.WaitGroup
	errs := make(chan error, 40)
	for i := range 20 {
		wg.Add(2)
		// Twenty runs reporting at once into one organization...
		go func() {
			defer wg.Done()
			start := fmt.Sprintf("s-f%d", i+1)
			_, _, err := db.AddUsageReport(context.Background(), budgetReport("run-"+start, start, "final", 10), UsageMeta{ReceivedAt: at, Count: c})
			errs <- err
		}()
		// ...and one run's twenty snapshots at once.
		go func() {
			defer wg.Done()
			_, _, err := db.AddUsageReport(context.Background(), budgetReport(fmt.Sprintf("snap-%d", i), "s-f0", "snapshot", int64(i+1)), UsageMeta{ReceivedAt: at, Count: c})
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	// Each run counts once; the snapshots count their largest total once.
	if got, _ := bucketSum(t, db, BudgetOrg, "github.com:1"); got != 200+20 {
		t.Errorf("organization counted %v, want 220", got)
	}
	if got, _ := bucketSum(t, db, BudgetRepo, "acme/app"); got != 200+20 {
		t.Errorf("repository counted %v, want 220", got)
	}
	if r := reservation(t, db, held); r.used != 15 {
		t.Errorf("the run's reservation was filled to %v, want 15", r.used)
	}
}

func TestBudgetIgnore(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	at := time.Date(2026, 11, 18, 10, 0, 0, 0, time.UTC)
	c := orgAndRepo()
	c.RunLimits = map[string]int64{"builder": 220}
	addStart(t, db, "s-91", "l-1", "builder", "")
	held := reserve(t, db, "s-91", 300, at.Add(-time.Hour))
	a := addCounted(t, db, budgetReport("g1", "s-91", "snapshot", 100), at, c)
	b := addCounted(t, db, budgetReport("g2", "s-91", "snapshot", 200), at.Add(10*time.Minute), c)
	last := addCounted(t, db, budgetReport("g3", "s-91", "snapshot", 250), at.Add(20*time.Minute), c)
	_ = a
	perBucket := func(kind string) []float64 {
		t.Helper()
		var out []float64
		for i := range 3 {
			var n float64
			db.pool.QueryRow(ctx, `SELECT coalesce(sum(reported), 0) FROM usage_buckets WHERE level_kind = $1 AND bucket = $2`,
				kind, at.Add(time.Duration(i)*10*time.Minute)).Scan(&n)
			out = append(out, n)
		}
		return out
	}
	same := func(a, b []float64) bool {
		for i := range a {
			if math.Abs(a[i]-b[i]) > 1e-9 {
				return false
			}
		}
		return true
	}
	if got := perBucket(BudgetRepo); !same(got, []float64{100, 100, 50}) {
		t.Fatalf("repository buckets before ignoring: %v", got)
	}
	if got := perBucket(BudgetOrg); !same(got, []float64{100, 100, 20}) {
		t.Fatalf("organization buckets before ignoring: %v", got)
	}
	// Taking out the middle snapshot: the next one adds what it had.
	now := at.Add(time.Hour)
	if got, err := db.IgnoreUsageReport(ctx, "acme/app", b, "octo", now, c); err != nil || !got.Now {
		t.Fatalf("ignore: %+v, %v", got, err)
	}
	if got := perBucket(BudgetRepo); !same(got, []float64{100, 0, 150}) {
		t.Errorf("repository buckets after ignoring the middle one: %v", got)
	}
	if got := perBucket(BudgetOrg); !same(got, []float64{100, 0, 120}) {
		t.Errorf("organization buckets after ignoring the middle one: %v", got)
	}
	if r := reservation(t, db, held); r.used != 250 {
		t.Errorf("nothing was taken out of the run, but its reservation's usage is %v", r.used)
	}
	// Taking out the largest: the run counts 100; its reservation gets the
	// 150 back.
	if _, err := db.IgnoreUsageReport(ctx, "acme/app", last, "octo", now, c); err != nil {
		t.Fatal(err)
	}
	if got := perBucket(BudgetRepo); !same(got, []float64{100, 0, 0}) {
		t.Errorf("repository buckets after ignoring the largest: %v", got)
	}
	if got := perBucket(BudgetOrg); !same(got, []float64{100, 0, 0}) {
		t.Errorf("organization buckets after ignoring the largest: %v", got)
	}
	if r := reservation(t, db, held); r.used != 100 {
		t.Errorf("reservation used %v after ignoring, want 100", r.used)
	}
	// A second press changes nothing.
	if got, err := db.IgnoreUsageReport(ctx, "acme/app", last, "mona", now, c); err != nil || got.Now {
		t.Fatalf("ignore again: %+v, %v", got, err)
	}
	if got := perBucket(BudgetRepo); !same(got, []float64{100, 0, 0}) {
		t.Errorf("a second press changed the buckets: %v", got)
	}
	// A report that counts on its own (no start, no run ID) is taken out
	// whole.
	alone := addCounted(t, db, budgetReport("g4", "", "final", 40), at.Add(20*time.Minute), c)
	if _, err := db.IgnoreUsageReport(ctx, "acme/app", alone, "octo", now, c); err != nil {
		t.Fatal(err)
	}
	if got := perBucket(BudgetRepo); !same(got, []float64{100, 0, 0}) {
		t.Errorf("after ignoring a report on its own: %v", got)
	}
}

func TestBudgetUnknownLevelRefused(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	at := time.Date(2026, 11, 18, 10, 0, 0, 0, time.UTC)
	c := &BudgetCount{Levels: []BudgetLevel{{Kind: "team", Key: "x"}}}
	if _, _, err := db.AddUsageReport(context.Background(), budgetReport("u1", "s-81", "final", 5), UsageMeta{ReceivedAt: at, Count: c}); err == nil || !strings.Contains(err.Error(), "team") {
		t.Fatalf("unknown level: %v", err)
	}
	if got, _ := db.UsageReports(context.Background(), "acme/app", at, at.Add(time.Second)); len(got) != 0 {
		t.Errorf("a report that couldn't be counted was stored: %+v", got)
	}
}

func TestBudgetStatesCountOpenReservations(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 18, 10, 0, 0, 0, time.UTC)
	chain := ReserveChain{Repo: "acme/app", Budgets: []ReserveBudget{repoBudget(1000), orgBudget(5000)}, Now: now}
	if _, err := db.AddStartReserved(ctx, reservedStart("s-a1", now), chain, ReserveItem{Kind: usage.ReserveTask, HighEnd: 300}); err != nil {
		t.Fatal(err)
	}
	states, err := db.BudgetStates(ctx, chain)
	if err != nil {
		t.Fatal(err)
	}
	if len(states) != 2 || states[0].Counted != 300 || states[0].Amount != 1000 || states[1].Counted != 300 || states[1].Amount != 5000 {
		t.Fatalf("states: %+v, want both counting the 300 reserved", states)
	}
	if _, err := db.BudgetStates(ctx, ReserveChain{}); err == nil {
		t.Error("a chain with no repository was read")
	}
}
