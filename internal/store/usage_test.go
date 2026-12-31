package store

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/usage"
)

var usageNow = time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)

func i64(n int64) *int64     { return &n }
func f64(f float64) *float64 { return &f }

// usageRollups is one refresh of repo for 31 Oct to 1 Nov with every
// column set on one row of each table, and nothing known on another. n
// changes the numbers, so a second save can be told apart.
func usageRollups(repo string, n int) UsageRollups {
	day := time.Date(2026, 10, 31, 0, 0, 0, 0, time.UTC)
	at := func(h int) time.Time { return day.Add(time.Duration(h) * time.Hour) }
	var hours [24]int
	hours[3], hours[23] = 2, n
	return UsageRollups{
		Runs: []UsageRun{
			{Repo: repo, Run: "s-7f3c01a9b2", Agent: "builder-a", Login: "octo", Role: "builder", Tier: "strong", Launcher: "l-1",
				Started: at(1), Ended: at(3), SetupSeconds: 60, WorkingSeconds: 5000 + int64(n), TestsSeconds: 900,
				Tokens: usage.Tokens{Read: i64(1), Written: i64(2), CacheRead: i64(3), CacheWrite: i64(4), Reasoning: i64(0)},
				Usage:  f64(123.5 + float64(n)), Cost: usage.Cost{Micros: i64(4500), Currency: "USD", Estimate: true},
				Status: RunReported, Assumed: 10, EndReason: "done", Steps: i64(42), Tasks: []string{"#3", "LIN-4"}, PRs: []int{7, 8},
				ComputedAt: usageNow},
			// Not known: every count stays nil, never 0.
			{Repo: repo, Run: "octo/x@2026-11-01T05:00Z", Agent: "x", Started: at(29), Status: RunNotKnown,
				Tasks: []string{}, PRs: []int{}, ComputedAt: usageNow},
		},
		Tasks: []UsageTask{
			{Repo: repo, Task: "#3", Round: 2, Taken: at(1), Ended: at(9), EstimateMedian: f64(200), EstimateLow: f64(100),
				EstimateHigh: f64(400), EstimateConfidence: "medium", EstimateGroup: 3, Usage: f64(250 + float64(n)), Seconds: i64(28800),
				ReviewRounds: 2, FilesOutsidePaths: 1, SetAside: true, Reverted: true, Bugs: n,
				Tier: "strong", Area: "internal", Size: "2-3", ComputedAt: usageNow},
			{Repo: repo, Task: "LIN-4", Round: 1, Taken: at(30), ComputedAt: usageNow},
		},
		Days: []UsageDay{
			{Repo: repo, Day: day.Add(13 * time.Hour), Agent: "builder-a", Role: "builder", Tier: "strong", Model: "model-a",
				Usage: f64(123.5), Tokens: usage.Tokens{Read: i64(1), Written: i64(2), CacheRead: i64(3), CacheWrite: i64(4), Reasoning: i64(5)},
				RunsReported: 1 + n, RunsNotKnown: 1, Assumed: 7.5,
				ThrownAway: map[string]float64{"given_back": 12.5, "did_nothing": float64(n)},
				Holds:      map[string][24]int{"usage_budget": hours}, ComputedAt: usageNow},
			{Repo: repo, Day: day.AddDate(0, 0, 1), RunsNotKnown: 1, ThrownAway: map[string]float64{}, Holds: map[string][24]int{}, ComputedAt: usageNow},
		},
	}
}

// readUsage reads everything of repos from 1 Oct to 30 Nov.
func readUsage(t *testing.T, db *DB, repos ...string) UsageRollups {
	t.Helper()
	ctx := context.Background()
	from, to := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)
	var got UsageRollups
	var err error
	if got.Runs, err = db.UsageRuns(ctx, repos, from, to); err != nil {
		t.Fatal(err)
	}
	if got.Tasks, err = db.UsageTasks(ctx, repos, from, to); err != nil {
		t.Fatal(err)
	}
	if got.Days, err = db.UsageDays(ctx, repos, from, to); err != nil {
		t.Fatal(err)
	}
	return got
}

// wantUsage is rows as reads give them back: under repo, days at midnight.
func wantUsage(rows UsageRollups, repo string) UsageRollups {
	var w UsageRollups
	for _, r := range rows.Runs {
		r.Repo = repo
		w.Runs = append(w.Runs, r)
	}
	for _, k := range rows.Tasks {
		k.Repo = repo
		w.Tasks = append(w.Tasks, k)
	}
	for _, d := range rows.Days {
		d.Repo, d.Day = repo, dateOf(d.Day)
		w.Days = append(w.Days, d)
	}
	return w
}

func compareUsage(t *testing.T, got, want UsageRollups) {
	t.Helper()
	// An empty read and no rows are the same.
	got.Runs, got.Tasks, got.Days = nilIfEmpty(got.Runs), nilIfEmpty(got.Tasks), nilIfEmpty(got.Days)
	if !reflect.DeepEqual(got.Runs, want.Runs) {
		t.Errorf("runs:\n got %+v\nwant %+v", got.Runs, want.Runs)
	}
	if !reflect.DeepEqual(got.Tasks, want.Tasks) {
		t.Errorf("tasks:\n got %+v\nwant %+v", got.Tasks, want.Tasks)
	}
	if !reflect.DeepEqual(got.Days, want.Days) {
		t.Errorf("days:\n got %+v\nwant %+v", got.Days, want.Days)
	}
}

func nilIfEmpty[T any](s []T) []T {
	if len(s) == 0 {
		return nil
	}
	return s
}

func countUsage(t *testing.T, db *DB) map[string]int {
	t.Helper()
	out := map[string]int{}
	for _, table := range []string{"usage_runs", "usage_tasks", "usage_daily", "usage_estimates"} {
		var n int
		if err := db.pool.QueryRow(context.Background(), "SELECT count(*) FROM "+table).Scan(&n); err != nil {
			t.Fatal(err)
		}
		out[table] = n
	}
	return out
}

var (
	oct31 = time.Date(2026, 10, 31, 0, 0, 0, 0, time.UTC)
	nov1  = time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
)

// The migration applies to a fresh database (testDB) and again on top of
// itself without error or change.
func TestUsageRollupsMigrationAgain(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	if err := db.ReplaceUsageRollups(ctx, "acme/app", oct31, nov1, usageRollups("acme/app", 1)); err != nil {
		t.Fatal(err)
	}
	sql, err := migrations.ReadFile("migrations/0074_usage_rollups.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, string(sql)); err != nil {
		t.Fatalf("applying the migration again: %v", err)
	}
	if err := db.migrate(ctx); err != nil {
		t.Fatalf("migrating again: %v", err)
	}
	compareUsage(t, readUsage(t, db, "acme/app"), wantUsage(usageRollups("acme/app", 1), "acme/app"))
}

func TestReplaceUsageRollups(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()

	// A row of another period and of another repository, left alone.
	before := UsageRollups{
		Runs: []UsageRun{{Run: "s-old", Started: oct31.AddDate(0, 0, -1), Status: RunPartial, ComputedAt: usageNow, Tasks: []string{}, PRs: []int{}}},
		Days: []UsageDay{{Day: nov1.AddDate(0, 0, 1), RunsReported: 9, ThrownAway: map[string]float64{}, Holds: map[string][24]int{}, ComputedAt: usageNow}},
	}
	if err := db.ReplaceUsageRollups(ctx, "acme/app", oct31.AddDate(0, 0, -1), nov1.AddDate(0, 0, 1), before); err != nil {
		t.Fatal(err)
	}
	if err := db.ReplaceUsageRollups(ctx, "acme/other", oct31, nov1, usageRollups("acme/other", 5)); err != nil {
		t.Fatal(err)
	}

	rows := usageRollups("acme/app", 1)
	if err := db.ReplaceUsageRollups(ctx, "acme/app", oct31, nov1, rows); err != nil {
		t.Fatal(err)
	}
	want := wantUsage(rows, "acme/app")
	want.Runs = append([]UsageRun{wantUsage(before, "acme/app").Runs[0]}, want.Runs...)
	want.Days = append(want.Days, wantUsage(before, "acme/app").Days[0])
	compareUsage(t, readUsage(t, db, "acme/app"), want)

	// The same rows again change nothing.
	counts := countUsage(t, db)
	if err := db.ReplaceUsageRollups(ctx, "acme/app", oct31, nov1, rows); err != nil {
		t.Fatal(err)
	}
	if got := countUsage(t, db); !reflect.DeepEqual(got, counts) {
		t.Fatalf("rows after a second replace %v, before %v", got, counts)
	}
	compareUsage(t, readUsage(t, db, "acme/app"), want)

	// The repository in another case replaces the same rows, with new
	// numbers; rows left out of the new set go.
	again := usageRollups("", 2)
	again.Runs = again.Runs[:1]
	if err := db.ReplaceUsageRollups(ctx, "Acme/App", oct31, nov1, again); err != nil {
		t.Fatal(err)
	}
	want2 := wantUsage(again, "Acme/App")
	want2.Runs = append([]UsageRun{wantUsage(before, "acme/app").Runs[0]}, want2.Runs...)
	want2.Days = append(want2.Days, wantUsage(before, "acme/app").Days[0])
	compareUsage(t, readUsage(t, db, "ACME/app"), want2)

	// Nothing for the period empties it.
	if err := db.ReplaceUsageRollups(ctx, "acme/app", oct31, nov1, UsageRollups{}); err != nil {
		t.Fatal(err)
	}
	compareUsage(t, readUsage(t, db, "acme/app"), wantUsage(before, "acme/app"))

	// The other repository is untouched; reading a period finds only its rows.
	compareUsage(t, readUsage(t, db, "acme/other"), wantUsage(usageRollups("acme/other", 5), "acme/other"))
	runs, err := db.UsageRuns(ctx, []string{"acme/other"}, nov1, nov1)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 1 || runs[0].Run != "octo/x@2026-11-01T05:00Z" {
		t.Fatalf("runs of 1 Nov: %+v", runs)
	}
}

// A wrong row anywhere writes nothing, and the rows already there stay.
func TestReplaceUsageRollupsAllOrNothing(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	rows := usageRollups("acme/app", 1)
	if err := db.ReplaceUsageRollups(ctx, "acme/app", oct31, nov1, rows); err != nil {
		t.Fatal(err)
	}
	want := wantUsage(rows, "acme/app")

	for name, c := range map[string]struct {
		edit     func(*UsageRollups)
		from, to time.Time
		repo     string
		err      string
	}{
		"bad status": {edit: func(r *UsageRollups) { r.Runs[1].Status = "" }, err: "status"},
		"run outside the period": {edit: func(r *UsageRollups) { r.Runs[0].Started = nov1.AddDate(0, 0, 1) },
			err: "outside the period"},
		"day outside the period": {edit: func(r *UsageRollups) { r.Days[0].Day = oct31.AddDate(0, 0, -1) },
			err: "outside the period"},
		"another repository": {edit: func(r *UsageRollups) { r.Days[0].Repo = "acme/other" }, err: "save each repository on its own"},
		"no task":            {edit: func(r *UsageRollups) { r.Tasks[0].Task = " " }, err: "needs its task"},
		"round 0":            {edit: func(r *UsageRollups) { r.Tasks[0].Round = 0 }, err: "needs its task"},
		"no run":             {edit: func(r *UsageRollups) { r.Runs[0].Run = " " }, err: "needs its run"},
		"no repository":      {edit: func(*UsageRollups) {}, repo: " ", err: "needs the repository"},
		"period backwards":   {edit: func(*UsageRollups) {}, from: nov1, to: oct31, err: "before it starts"},
		// Caught by the database: the whole transaction is undone.
		"a run twice": {edit: func(r *UsageRollups) { r.Runs = append(r.Runs, r.Runs[0]) }, err: "usage_runs_key"},
	} {
		next := usageRollups("acme/app", 2)
		c.edit(&next)
		from, to, repo := oct31, nov1, "acme/app"
		if !c.from.IsZero() {
			from, to = c.from, c.to
		}
		if c.repo != "" {
			repo = c.repo
		}
		err := db.ReplaceUsageRollups(ctx, repo, from, to, next)
		if err == nil || !strings.Contains(err.Error(), c.err) {
			t.Errorf("%s: got %v, want an error with %q", name, err, c.err)
		}
		compareUsage(t, readUsage(t, db, "acme/app"), want)
	}

	big := UsageRollups{Pulls: make([]UsagePull, MaxStatsRows+1)}
	if err := db.ReplaceUsageRollups(ctx, "acme/app", oct31, nov1, big); err != ErrTooManyStats {
		t.Errorf("too many rows: got %v", err)
	}
}

// A pull request's usage columns are set on its stats row, kept when the
// stats are saved again, and read back; nil stays nil.
func TestUsagePulls(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	stats := statsRows("acme/app", 1)
	if err := db.SaveStats(ctx, "acme/app", stats); err != nil {
		t.Fatal(err)
	}
	got, err := db.UsagePulls(ctx, "acme/app", []int{7, 8, 99})
	if err != nil {
		t.Fatal(err)
	}
	if want := []UsagePull{{PR: 7}, {PR: 8}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("before: got %+v, want %+v", got, want)
	}
	pulls := []UsagePull{{PR: 7, Usage: f64(500), ReviewUsage: f64(80), ReviewRounds: 2}, {PR: 8, ReviewRounds: 1}, {PR: 99, Usage: f64(1)}}
	if err := db.ReplaceUsageRollups(ctx, "Acme/App", oct31, nov1, UsageRollups{Pulls: pulls}); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveStats(ctx, "acme/app", stats); err != nil {
		t.Fatal(err)
	}
	got, err = db.UsagePulls(ctx, "ACME/app", []int{7, 8, 99})
	if err != nil {
		t.Fatal(err)
	}
	if want := pulls[:2]; !reflect.DeepEqual(got, want) {
		t.Fatalf("after: got %+v, want %+v", got, want)
	}
	if _, err := db.UsagePulls(ctx, "acme/app", make([]int, MaxStatsRefs+1)); err == nil {
		t.Fatal("too many pull requests: no error")
	}
}

func TestReplaceUsageEstimates(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	list := []UsageEstimate{
		{Repo: "acme/app", Role: "builder", Tier: "strong", Group: EstimateGroupSize, Area: "internal", Size: "1", Samples: 5, P20: 1, P50: 2, P80: 3, Confidence: "fair", Updated: usageNow},
		// An area of "" (paths at the top) and the whole tier are two rows.
		{Role: "builder", Tier: "strong", Group: EstimateGroupArea, Samples: 25, P20: 4, P50: 5, P80: 6, Confidence: "good", Updated: usageNow},
		{Role: "builder", Tier: "strong", Group: EstimateGroupTier, Samples: 30, P20: 4, P50: 5, P80: 6, Confidence: "fair", Updated: usageNow},
		// The project's and the organization's, kept with the repository.
		{Role: "builder", Tier: "strong", Group: EstimateGroupProject, Samples: 40, P20: 7, P50: 8, P80: 9, Confidence: "fair", Updated: usageNow},
		{Role: "builder", Tier: "strong", Group: EstimateGroupOrg, Samples: 50, P20: 7, P50: 8, P80: 9, Confidence: "fair", Updated: usageNow},
	}
	if err := db.ReplaceUsageEstimates(ctx, "acme/app", list); err != nil {
		t.Fatal(err)
	}
	other := []UsageEstimate{{Role: "builder", Group: EstimateGroupTier, Updated: usageNow}}
	if err := db.ReplaceUsageEstimates(ctx, "acme/other", other); err != nil {
		t.Fatal(err)
	}
	if err := db.ReplaceUsageEstimates(ctx, "Acme/App", list); err != nil {
		t.Fatal(err)
	}
	got, err := db.UsageEstimates(ctx, []string{"acme/app"})
	if err != nil {
		t.Fatal(err)
	}
	want := slices.Clone(list)
	for i := range want {
		want[i].Repo = "Acme/App"
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	// A wrong row writes nothing; an empty list leaves none.
	bad := append([]UsageEstimate{list[0]}, UsageEstimate{Repo: "acme/other"})
	if err := db.ReplaceUsageEstimates(ctx, "acme/app", bad); err == nil {
		t.Fatal("a row of another repository: no error")
	}
	if dup := []UsageEstimate{list[0], list[0]}; db.ReplaceUsageEstimates(ctx, "acme/app", dup) == nil {
		t.Fatal("the same group twice: no error")
	}
	for _, g := range []int{0, 6} {
		if db.ReplaceUsageEstimates(ctx, "acme/app", []UsageEstimate{{Role: "builder", Group: g, Updated: usageNow}}) == nil {
			t.Fatalf("group %d: no error", g)
		}
	}
	if got, _ := db.UsageEstimates(ctx, []string{"acme/app"}); len(got) != len(list) {
		t.Fatalf("after refused writes: %+v", got)
	}
	if err := db.ReplaceUsageEstimates(ctx, "acme/app", nil); err != nil {
		t.Fatal(err)
	}
	if got, _ := db.UsageEstimates(ctx, []string{"acme/app", "acme/other"}); len(got) != 1 || got[0].Repo != "acme/other" {
		t.Fatalf("after emptying acme/app: %+v", got)
	}
}

// The samples are the repository's rounds from since on, newest first, cut
// at the limit, with their tier, area and size.
func TestUsageTaskSamples(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	at := func(h int) time.Time { return usageNow.Add(time.Duration(-h) * time.Hour) }
	rows := UsageRollups{Tasks: []UsageTask{
		{Task: "#1", Round: 1, Taken: at(30), Usage: f64(10), Tier: "light", Area: "docs", Size: "1", ComputedAt: usageNow},
		{Task: "#2", Round: 1, Taken: at(20), Usage: f64(20), Tier: "strong", Area: "", Size: "4+", ComputedAt: usageNow},
		{Task: "#2", Round: 2, Taken: at(10), ComputedAt: usageNow}, // area and size not known
		{Task: "#3", Round: 1, Taken: at(1), Usage: f64(30), Tier: "standard", Area: "internal", Size: "2-3", ComputedAt: usageNow},
	}}
	if err := db.ReplaceUsageRollups(ctx, "acme/app", at(48), usageNow, rows); err != nil {
		t.Fatal(err)
	}
	if err := db.ReplaceUsageRollups(ctx, "acme/other", at(48), usageNow, UsageRollups{Tasks: rows.Tasks[:1]}); err != nil {
		t.Fatal(err)
	}
	got, err := db.UsageTaskSamples(ctx, "Acme/App", at(25), 0)
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, k := range got {
		keys = append(keys, fmt.Sprintf("%s/%d %s %q %s", k.Task, k.Round, k.Tier, k.Area, k.Size))
	}
	want := []string{`#3/1 standard "internal" 2-3`, `#2/2  "" `, `#2/1 strong "" 4+`}
	if !reflect.DeepEqual(keys, want) {
		t.Fatalf("got %v, want %v", keys, want)
	}
	if got, err := db.UsageTaskSamples(ctx, "acme/app", at(48), 2); err != nil || len(got) != 2 || got[0].Task != "#3" {
		t.Fatalf("limit 2: %+v, %v", got, err)
	}
	if _, err := db.UsageTaskSamples(ctx, " ", at(48), 0); err == nil {
		t.Fatal("no repository: no error")
	}
}

// The project's samples are the rounds of the repositories in the
// repository's project (its own included), the organization's those of its
// owner's repositories: each within the window, newest first, cut at the
// limit. A repository in no project has none.
func TestUsageGroupTaskSamples(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	at := func(h int) time.Time { return usageNow.Add(time.Duration(-h) * time.Hour) }
	for _, q := range []string{
		`INSERT INTO projects (id, host, owner_id, name) VALUES ('00000000-0000-7000-8000-000000000001', 'github.com', '100', 'Mobile'),
			('00000000-0000-7000-8000-000000000002', 'github.com', '100', 'Web')`,
		`INSERT INTO project_repos (host, repo_id, project_id, repo_name) VALUES
			('github.com', '1', '00000000-0000-7000-8000-000000000001', 'Acme/App'),
			('github.com', '2', '00000000-0000-7000-8000-000000000001', 'acme/lib'),
			('github.com', '3', '00000000-0000-7000-8000-000000000002', 'acme/web')`,
	} {
		if _, err := db.pool.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	round := func(task string, h int) UsageTask {
		return UsageTask{Task: task, Round: 1, Taken: at(h), Usage: f64(10), Tier: "strong", ComputedAt: usageNow}
	}
	for repo, tasks := range map[string][]UsageTask{
		"acme/app":     {round("#1", 1), round("#2", 30)}, // #2 is before the window
		"acme/lib":     {round("#1", 2)},                  // the same number: another task
		"acme/web":     {round("#1", 3)},                  // the organization's, another project
		"acme/solo":    {round("#1", 4)},                  // the organization's, no project
		"acme-x/app":   {round("#1", 5)},                  // another organization, whose name starts the same
		"other/acme":   {round("#1", 6)},
		"acmeish/acme": {round("#1", 7)},
	} {
		if err := db.ReplaceUsageRollups(ctx, repo, at(48), usageNow, UsageRollups{Tasks: tasks}); err != nil {
			t.Fatal(err)
		}
	}
	keys := func(list []UsageTask) []string {
		var out []string
		for _, k := range list {
			out = append(out, strings.ToLower(k.Repo)+" "+k.Task)
		}
		return out
	}
	got, err := db.UsageProjectTaskSamples(ctx, "acme/APP", at(25), 0)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"acme/app #1", "acme/lib #1"}; !reflect.DeepEqual(keys(got), want) {
		t.Fatalf("project: got %v, want %v", keys(got), want)
	}
	if got, err := db.UsageProjectTaskSamples(ctx, "acme/app", at(25), 1); err != nil || !reflect.DeepEqual(keys(got), []string{"acme/app #1"}) {
		t.Fatalf("project, limit 1: %v, %v", keys(got), err)
	}
	if got, err := db.UsageProjectTaskSamples(ctx, "acme/solo", at(25), 0); err != nil || len(got) != 0 {
		t.Fatalf("no project: %v, %v; want none", keys(got), err)
	}
	got, err = db.UsageOrgTaskSamples(ctx, "ACME", at(25), 0)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"acme/app #1", "acme/lib #1", "acme/web #1", "acme/solo #1"}; !reflect.DeepEqual(keys(got), want) {
		t.Fatalf("organization: got %v, want %v", keys(got), want)
	}
	if got, err := db.UsageOrgTaskSamples(ctx, "acme", at(25), 2); err != nil || !reflect.DeepEqual(keys(got), []string{"acme/app #1", "acme/lib #1"}) {
		t.Fatalf("organization, limit 2: %v, %v", keys(got), err)
	}
	for _, bad := range []string{" ", "acme/app"} {
		if _, err := db.UsageOrgTaskSamples(ctx, bad, at(25), 0); err == nil {
			t.Errorf("organization %q: no error", bad)
		}
	}
	if _, err := db.UsageProjectTaskSamples(ctx, " ", at(25), 0); err == nil {
		t.Error("no repository: no error")
	}
}

// Runs and tasks go after keep, days after 400 days whatever keep is; rows
// just inside stay.
func TestDeleteOldUsageRollups(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := usageNow
	if KeepUsageDaily != 400*24*time.Hour {
		t.Errorf("daily totals are kept %v, want 400 days", KeepUsageDaily)
	}
	keep := 90 * 24 * time.Hour
	oldest, newest := now.Add(-KeepUsageDaily).AddDate(0, 0, -2), now
	rows := UsageRollups{
		Runs: []UsageRun{
			{Run: "old", Started: now.Add(-keep - time.Second), Status: RunNotKnown, ComputedAt: now},
			{Run: "kept", Started: now.Add(-keep + time.Minute), Status: RunNotKnown, ComputedAt: now},
		},
		Tasks: []UsageTask{
			{Task: "#1", Round: 1, Taken: now.Add(-keep - time.Second), ComputedAt: now},
			{Task: "#2", Round: 1, Taken: now.Add(-keep + time.Minute), ComputedAt: now},
		},
		Days: []UsageDay{
			{Day: dateOf(now.Add(-KeepUsageDaily)).AddDate(0, 0, -1), ComputedAt: now},
			{Day: dateOf(now.Add(-KeepUsageDaily)), ComputedAt: now},
			{Day: now.Add(-keep - 24*time.Hour), ComputedAt: now}, // older than keep, younger than 400 days
		},
	}
	if err := db.ReplaceUsageRollups(ctx, "acme/app", oldest, newest, rows); err != nil {
		t.Fatal(err)
	}
	if err := db.ReplaceUsageEstimates(ctx, "acme/app", []UsageEstimate{{Group: EstimateGroupTier, Updated: oldest}}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.DeleteOldUsageRollups(ctx, now, 0); err == nil {
		t.Fatal("keep 0: no error")
	}
	n, err := db.DeleteOldUsageRollups(ctx, now, keep)
	if err != nil {
		t.Fatal(err)
	}
	if n != 3 {
		t.Errorf("deleted %d rows, want 3", n)
	}
	got := readUsageAll(t, db, oldest, newest)
	if len(got.Runs) != 1 || got.Runs[0].Run != "kept" {
		t.Errorf("runs left: %+v", got.Runs)
	}
	if len(got.Tasks) != 1 || got.Tasks[0].Task != "#2" {
		t.Errorf("tasks left: %+v", got.Tasks)
	}
	if len(got.Days) != 2 || !got.Days[0].Day.Equal(dateOf(now.Add(-KeepUsageDaily))) {
		t.Errorf("days left: %+v", got.Days)
	}
	if c := countUsage(t, db); c["usage_estimates"] != 1 {
		t.Errorf("estimates left: %d, want 1", c["usage_estimates"])
	}
	// Again: nothing more goes.
	if n, err := db.DeleteOldUsageRollups(ctx, now, keep); err != nil || n != 0 {
		t.Errorf("second cleanup: %d, %v", n, err)
	}
}

func readUsageAll(t *testing.T, db *DB, from, to time.Time) UsageRollups {
	t.Helper()
	ctx := context.Background()
	var got UsageRollups
	var err error
	if got.Runs, err = db.UsageRuns(ctx, []string{"acme/app"}, from, to); err != nil {
		t.Fatal(err)
	}
	if got.Tasks, err = db.UsageTasks(ctx, []string{"acme/app"}, from, to); err != nil {
		t.Fatal(err)
	}
	if got.Days, err = db.UsageDays(ctx, []string{"acme/app"}, from, to); err != nil {
		t.Fatal(err)
	}
	return got
}

// A recompute that moves a run or a task round into another period
// replaces the old row instead of failing on the unique key.
func TestReplaceUsageRollupsMovedRow(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	first := UsageRollups{
		Runs:  []UsageRun{{Run: "s-1", Started: oct31.Add(time.Hour), Status: RunNotKnown, ComputedAt: usageNow}},
		Tasks: []UsageTask{{Task: "#1", Round: 1, Taken: oct31.Add(time.Hour), ComputedAt: usageNow}},
	}
	if err := db.ReplaceUsageRollups(ctx, "acme/app", oct31, oct31, first); err != nil {
		t.Fatal(err)
	}
	moved := UsageRollups{
		Runs:  []UsageRun{{Run: "s-1", Started: nov1.Add(time.Hour), Status: RunNotKnown, ComputedAt: usageNow}},
		Tasks: []UsageTask{{Task: "#1", Round: 1, Taken: nov1.Add(time.Hour), ComputedAt: usageNow}},
	}
	if err := db.ReplaceUsageRollups(ctx, "Acme/App", nov1, nov1, moved); err != nil {
		t.Fatalf("a recompute that moves rows to another period: %v", err)
	}
	got := readUsageAll(t, db, oct31, nov1.AddDate(0, 0, 1))
	if len(got.Runs) != 1 || !got.Runs[0].Started.Equal(moved.Runs[0].Started) || len(got.Tasks) != 1 || !got.Tasks[0].Taken.Equal(moved.Tasks[0].Taken) {
		t.Errorf("after the move: runs %+v, tasks %+v; want one of each in the new period", got.Runs, got.Tasks)
	}
}

// Rollups go with the daily cleanup, and with an organization's data.
func TestUsageRollupsCleanupAndOrgDelete(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := usageNow
	keep := 90 * 24 * time.Hour
	old := now.Add(-keep - 24*time.Hour)
	for _, repo := range []string{"acme/app", "other/app"} {
		rows := UsageRollups{
			Runs:  []UsageRun{{Run: "old", Started: old, Status: RunNotKnown, ComputedAt: now}, {Run: "new", Started: now, Status: RunNotKnown, ComputedAt: now}},
			Tasks: []UsageTask{{Task: "#1", Round: 1, Taken: now, ComputedAt: now}},
			Days:  []UsageDay{{Day: now, ComputedAt: now}},
		}
		if err := db.ReplaceUsageRollups(ctx, repo, old, now, rows); err != nil {
			t.Fatal(err)
		}
		if err := db.ReplaceUsageEstimates(ctx, repo, []UsageEstimate{{Group: EstimateGroupTier, Updated: now}}); err != nil {
			t.Fatal(err)
		}
	}
	r, err := db.CleanupRaw(ctx, now, keep)
	if err != nil || r.Usage != 2 {
		t.Fatalf("cleanup: %+v, %v; want 2 old runs counted", r, err)
	}
	if c := countUsage(t, db); c["usage_runs"] != 2 {
		t.Errorf("after cleanup: %v, want 2 runs left", c)
	}

	if _, err := db.AskOrgDelete(ctx, OrgDelete{Org: "acme", Host: "github.com", OwnerID: "7", By: "octo"}, now); err != nil {
		t.Fatal(err)
	}
	for range 200 {
		if _, ok, err := db.DeleteOrgBatch(ctx, now, 50); err != nil {
			t.Fatal(err)
		} else if !ok {
			break
		}
	}
	for table, want := range map[string]int{"usage_runs": 1, "usage_tasks": 1, "usage_daily": 1, "usage_estimates": 1} {
		var n int
		if err := db.pool.QueryRow(ctx, "SELECT count(*) FROM "+table+" WHERE lower(repo) LIKE 'acme/%'").Scan(&n); err != nil || n != 0 {
			t.Errorf("%s: %d rows of the deleted organization left, %v", table, n, err)
		}
		if err := db.pool.QueryRow(ctx, "SELECT count(*) FROM "+table).Scan(&n); err != nil || n != want {
			t.Errorf("%s: %d rows left, want %d (the other organization's)", table, n, want)
		}
	}
}

// A round taken days before the period that ends in it is saved, with the
// other rows of the same save, and a later save replaces it.
func TestReplaceUsageRollupsLongTask(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	taken := oct31.AddDate(0, 0, -5)
	rows := usageRollups("acme/app", 1)
	rows.Tasks = append(rows.Tasks, UsageTask{Task: "#9", Round: 1, Taken: taken, Ended: oct31.Add(time.Hour),
		Usage: f64(77), Seconds: i64(int64(6 * 24 * 3600)), ComputedAt: usageNow})
	if err := db.ReplaceUsageRollups(ctx, "acme/app", oct31, nov1, rows); err != nil {
		t.Fatalf("a round taken 5 days before the period: %v", err)
	}
	got := readUsageAll(t, db, taken, nov1)
	if len(got.Runs) != len(rows.Runs) || len(got.Days) != len(rows.Days) || len(got.Tasks) != len(rows.Tasks) {
		t.Fatalf("saved %d runs, %d tasks, %d days; want %d, %d, %d", len(got.Runs), len(got.Tasks), len(got.Days), len(rows.Runs), len(rows.Tasks), len(rows.Days))
	}
	var found bool
	for _, k := range got.Tasks {
		if k.Task == "#9" && k.Taken.Equal(taken) && k.Usage != nil && *k.Usage == 77 && k.Seconds != nil {
			found = true
		}
	}
	if !found {
		t.Fatalf("the long task isn't stored with its usage: %+v", got.Tasks)
	}
	// Saving again gives the same rows, no duplicate key error.
	rows.Tasks[len(rows.Tasks)-1].Usage = f64(88)
	if err := db.ReplaceUsageRollups(ctx, "acme/app", oct31, nov1, rows); err != nil {
		t.Fatal(err)
	}
	if got := readUsageAll(t, db, taken, nov1); len(got.Tasks) != len(rows.Tasks) {
		t.Fatalf("after a second save: %d tasks, want %d", len(got.Tasks), len(rows.Tasks))
	}
}

// #2868: the median usage of the runs of a run's role and tier: finished,
// reported runs only, newest first up to the limit, the run's own left out.
func TestRunUsageMedian(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	addStart(t, db, "s-me", "", "builder", "strong")
	addStart(t, db, "s-rev", "", "reviewer", "strong")
	day := time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC)
	var runs []UsageRun
	add := func(id, role, tier, status string, u *float64, h int, ended bool) {
		r := UsageRun{Repo: "acme/app", Run: id, Role: role, Tier: tier, Started: day.Add(time.Duration(h) * time.Minute), Usage: u, Status: status,
			Tasks: []string{}, PRs: []int{}, ComputedAt: usageNow}
		if ended {
			r.Ended = r.Started.Add(time.Minute)
		}
		runs = append(runs, r)
	}
	// Builder, strong: 100, 200, …, 1100 (the newest is 1100).
	for i := 1; i <= 11; i++ {
		add(fmt.Sprintf("s-b%02d", i), "builder", "strong", RunReported, f64(float64(100*i)), i, true)
	}
	// Left out: another tier, another role, not known, partial, still
	// running, the run itself.
	add("s-light", "builder", "light", RunReported, f64(9e9), 20, true)
	add("s-r", "reviewer", "strong", RunReported, f64(9e9), 21, true)
	add("s-nk", "builder", "strong", RunNotKnown, nil, 22, true)
	add("s-part", "builder", "strong", RunPartial, f64(9e9), 23, true)
	add("s-open", "builder", "strong", RunReported, f64(9e9), 24, false)
	add("s-me", "builder", "strong", RunReported, f64(9e9), 25, true)
	if err := db.ReplaceUsageRollups(ctx, "acme/app", day, day, UsageRollups{Runs: runs}); err != nil {
		t.Fatal(err)
	}
	med, n, err := db.RunUsageMedian(ctx, "Acme/App", "s-me", 0)
	if err != nil || n != 11 || med != 600 {
		t.Errorf("all 11: median %v of %d, %v; want 600 of 11", med, n, err)
	}
	// The newest 4: 800, 900, 1000, 1100.
	if med, n, err := db.RunUsageMedian(ctx, "acme/app", "s-me", 4); err != nil || n != 4 || med != 950 {
		t.Errorf("newest 4: median %v of %d, %v; want 950 of 4", med, n, err)
	}
	// A reviewer start: only the one strong reviewer run.
	if med, n, err := db.RunUsageMedian(ctx, "acme/app", "s-rev", 0); err != nil || n != 1 || med != 9e9 {
		t.Errorf("reviewer: median %v of %d, %v", med, n, err)
	}
	// A start that isn't recorded has no role: no runs.
	if med, n, err := db.RunUsageMedian(ctx, "acme/app", "s-unknown", 0); err != nil || n != 0 || med != 0 {
		t.Errorf("unknown start: median %v of %d, %v", med, n, err)
	}
	if _, _, err := db.RunUsageMedian(ctx, "acme/app", " ", 0); err == nil {
		t.Error("a run with no start ID must be refused")
	}
}
