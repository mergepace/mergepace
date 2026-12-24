package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/stats"
)

var statsNow = time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)

// statsRows is one refresh of acme/app with every column set, on 31 Oct
// and 1 Nov. n changes the numbers, so a second save can be told apart.
func statsRows(repo string, n int) StatsRows {
	day := time.Date(2026, 10, 31, 0, 0, 0, 0, time.UTC)
	at := func(h int) time.Time { return day.Add(time.Duration(h) * time.Hour) }
	var ttm stats.Histogram
	ttm[0], ttm[16] = n, 2
	var tw stats.Histogram
	tw[3] = 4 + n
	return StatsRows{
		Pulls: []StatsPull{
			{Repo: repo, PR: 7, Task: "#3", Agent: "octo/builder-a", Opened: at(1), Ended: at(9), Outcome: "merged",
				Parts:    map[string]StatsPart{stats.PartWorking: {Seconds: 3600 + int64(n), Starts: 1}, stats.PartReviewAgent: {Seconds: 900, Starts: 2}},
				Reviewed: 2, ChangesAsked: 1, Commits: 3 + n, CommitsWithResults: 3, CommitsFailed: 1, TestsStopped: 1,
				Redone: true, Reopened: true, BrokeMain: true, ComputedAt: statsNow},
			{Repo: repo, PR: 8, Agent: "octo/builder-b", Opened: at(2), Outcome: "open",
				Parts: map[string]StatsPart{stats.PartTests: {Seconds: 60, Starts: 1}}, ComputedAt: statsNow},
		},
		Tasks: []StatsTask{
			{Repo: repo, Task: "#3", Round: 1, Seen: at(0), FirstHeld: at(1), Taken: at(1), PR: 7, Ended: at(9), Outcome: "pr",
				AgentSeconds: 30 + int64(n), FreeTaskSeconds: 40, Blockers: []string{"#2", "pr:5"}, ComputedAt: statsNow},
			{Repo: repo, Task: "LIN-4", Round: 2, Seen: at(3), Outcome: "open", Blockers: []string{}, ComputedAt: statsNow},
		},
		Days: []StatsDay{
			{Repo: repo, Day: day.Add(13 * time.Hour), Agent: "",
				Parts: map[string]StatsDayPart{
					stats.PartWorking:       {Seconds: 3600, Starts: 1 + n, Longest: 3600},
					PartReviewPeopleDefault: {Seconds: 10, Starts: 1, Longest: 10},
				},
				MainBreaks: 1, MainRedSeconds: 2, MainRedSecondsAfterMerge: 3, ReviewerRuns: 4, ReviewerGapSeconds: 5,
				StartsHeldBudget: 6, StartsHeldLimit: 7, CommitsWithResults: 8, CommitsFailed: 9, TestsRuns: 10, TestsStopped: 11,
				TestsStoppedMinutes: 12, PRsReviewed: 13, PRsChangesAsked: 14, ChangesAsked: 15, TasksTaken: 16 + n,
				TasksGivenBack: 17, TasksRanOut: 18, TaskAsked: map[string]int{"assigned": 3, "wait": n},
				TimeToMerge: ttm, TestWait: tw, MayBeIncomplete: true, ComputedAt: statsNow},
			{Repo: repo, Day: day, Agent: "octo/builder-a",
				Parts:      map[string]StatsDayPart{stats.PartMerge: {Seconds: 5, Starts: 1, Longest: 5}},
				TasksTaken: 2, TasksGivenBack: 1, PRs: 2 + n, Merged: 1, ChangesAsked: 3, TimeToMerge: ttm, Reviews: 4,
				Runs: 5 + n, RunsIdle: 2, RunsSilent: 1, ReviewerRuns: 1, ReviewerGapSeconds: 600,
				TaskAsked: map[string]int{}, ComputedAt: statsNow},
			// An account spelled like the agent: its own row ("Not through
			// Mergepace"), never mixed with the agent's.
			{Repo: repo, Day: day, Agent: "octo/builder-a", Account: true, PRs: 1, Merged: 1 + n, ChangesAsked: 2, TimeToMerge: tw,
				TaskAsked: map[string]int{}, ComputedAt: statsNow},
			{Repo: repo, Day: day.AddDate(0, 0, 1), Agent: "", TaskAsked: map[string]int{}, TasksTaken: 1, ComputedAt: statsNow},
		},
		Runs: []StatsRun{
			{Repo: repo, Run: "start-1", Agent: "octo/builder-a", Role: "builder", Started: at(20), Ended: at(21),
				DidSomething: true, Answers: map[string]int{"assigned": 1 + n}, ComputedAt: statsNow},
			{Repo: repo, Run: "octo/x@2026-10-31T23:00Z", Agent: "octo/x", Started: at(23), Answers: map[string]int{}, ComputedAt: statsNow},
		},
		Files: []StatsFile{
			{Repo: repo, Day: day, Path: "go.sum", MostOpen: 3, Pulls: 4 + n, TasksWaited: 2, WaitedSeconds: 600},
		},
		Blockers: []StatsBlocker{
			{Repo: repo, Day: day, Blocker: "#44", TasksWaited: 3, WaitedSeconds: 1800 + int64(n)},
			{Repo: repo, Day: day, Blocker: "pr:44", TasksWaited: 1, WaitedSeconds: 60},
		},
		Breaks: []StatsBreak{
			{Repo: repo, PR: 7, MergeCommit: "abc123def456", FailingFrom: at(10), FailingTo: at(11 + n)},
			{Repo: repo, PR: 9, FailingFrom: at(30)},
		},
		HostReviews: []StatsHostReview{
			{Repo: repo, Day: day, Account: "octo", Approved: 3 + n, ChangesAsked: 1, ComputedAt: statsNow},
			{Repo: repo, Day: day.AddDate(0, 0, 1), Account: "octo", Approved: 1, ComputedAt: statsNow},
			{Repo: repo, Day: day.AddDate(0, 0, 1), Account: "zed", ChangesAsked: 2, ComputedAt: statsNow},
		},
	}
}

// readAllStats reads every stats row of repos over 31 Oct to 1 Nov.
func readAllStats(t *testing.T, db *DB, repos ...string) StatsRows {
	t.Helper()
	ctx := context.Background()
	from, to := time.Date(2026, 10, 31, 0, 0, 0, 0, time.UTC), time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	var r StatsRows
	var err error
	must := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	r.Days = allStatsDays(t, db, repos, from, to)
	r.Pulls, err = db.StatsPulls(ctx, repos, from, to)
	must(err)
	r.Tasks, err = db.StatsTasks(ctx, repos, from, to)
	must(err)
	r.Files, err = db.StatsFiles(ctx, repos, from, to)
	must(err)
	r.Blockers, err = db.StatsBlockers(ctx, repos, from, to)
	must(err)
	r.Breaks, err = db.StatsBreaks(ctx, repos, from, to)
	must(err)
	r.HostReviews, err = db.StatsHostReviews(ctx, repos, from, to)
	must(err)
	r.Runs, err = db.StatsRuns(ctx, repos, from)
	must(err)
	return r
}

// allStatsDays reads repos' whole-repository and per agent rows, in
// stats_daily's order (repository, day, agent, account).
func allStatsDays(t *testing.T, db *DB, repos []string, from, to time.Time) []StatsDay {
	t.Helper()
	ctx := context.Background()
	whole, err := db.StatsDays(ctx, repos, from, to)
	if err != nil {
		t.Fatal(err)
	}
	agents, err := db.StatsAgentDays(ctx, repos, from, to)
	if err != nil {
		t.Fatal(err)
	}
	out := append(whole, agents...)
	slices.SortStableFunc(out, func(a, b StatsDay) int {
		return cmp.Or(cmp.Compare(strings.ToLower(a.Repo), strings.ToLower(b.Repo)), a.Day.Compare(b.Day),
			cmp.Compare(a.Agent, b.Agent), boolOrder(a.Account, b.Account))
	})
	return out
}

func boolOrder(a, b bool) int {
	switch {
	case a == b:
		return 0
	case a:
		return 1
	}
	return -1
}

// StatsDays reads the whole repository's rows only, and StatsAgentDays
// each agent's and account's only, filtered in the query so the pages'
// row cap counts only what they sum. An account's row stays apart from
// an agent's row of the same spelling.
func TestStatsDaysSplitsWholeAndAgentRows(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	if err := db.SaveStats(ctx, "acme/app", statsRows("acme/app", 1)); err != nil {
		t.Fatal(err)
	}
	from, to := time.Date(2026, 10, 31, 0, 0, 0, 0, time.UTC), time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	whole, err := db.StatsDays(ctx, []string{"ACME/app"}, from, to)
	var got []string
	for _, d := range whole {
		got = append(got, fmt.Sprintf("%s %q acct=%v", d.Day.Format(time.DateOnly), d.Agent, d.Account))
	}
	if want := []string{`2026-10-31 "" acct=false`, `2026-11-01 "" acct=false`}; err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("StatsDays = %q, %v; want %q", got, err, want)
	}
	agents, err := db.StatsAgentDays(ctx, []string{"ACME/app"}, from, to)
	got = nil
	for _, d := range agents {
		got = append(got, fmt.Sprintf("%s %q acct=%v prs %d", d.Day.Format(time.DateOnly), d.Agent, d.Account, d.PRs))
	}
	if want := []string{`2026-10-31 "octo/builder-a" acct=false prs 3`, `2026-10-31 "octo/builder-a" acct=true prs 1`}; err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("StatsAgentDays = %q, %v; want %q", got, err, want)
	}
	if agents, err := db.StatsAgentDays(ctx, nil, from, to); err != nil || agents != nil {
		t.Errorf("no repositories: %v, %v", agents, err)
	}
}

func compareStats(t *testing.T, got, want StatsRows) {
	t.Helper()
	for _, c := range []struct {
		name      string
		got, want any
	}{
		{"pulls", got.Pulls, want.Pulls}, {"tasks", got.Tasks, want.Tasks}, {"days", got.Days, want.Days},
		{"runs", got.Runs, want.Runs}, {"files", got.Files, want.Files}, {"blockers", got.Blockers, want.Blockers},
		{"breaks", got.Breaks, want.Breaks}, {"host reviews", got.HostReviews, want.HostReviews},
	} {
		if !reflect.DeepEqual(c.got, c.want) {
			t.Errorf("%s:\n got %+v\nwant %+v", c.name, c.got, c.want)
		}
	}
}

// wantRead is what reading rows back gives: days at midnight, in read
// order.
func wantRead(rows StatsRows) StatsRows {
	w := rows
	w.Days = nil
	for _, d := range rows.Days {
		d.Day = dateOf(d.Day)
		w.Days = append(w.Days, d)
	}
	return w // statsRows lists days in read order already
}

func countStats(t *testing.T, db *DB) map[string]int {
	t.Helper()
	out := map[string]int{}
	for _, table := range []string{"stats_pulls", "stats_tasks", "stats_daily", "stats_runs", "stats_files", "stats_blockers", "stats_breaks", "stats_host_reviews"} {
		var n int
		if err := db.pool.QueryRow(context.Background(), "SELECT count(*) FROM "+table).Scan(&n); err != nil {
			t.Fatal(err)
		}
		out[table] = n
	}
	return out
}

func TestSaveStatsReadsBack(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	rows := statsRows("acme/app", 1)
	if err := db.SaveStats(ctx, "acme/app", rows); err != nil {
		t.Fatal(err)
	}
	compareStats(t, readAllStats(t, db, "acme/app"), wantRead(rows))

	// The same rows again change nothing.
	before := countStats(t, db)
	if err := db.SaveStats(ctx, "acme/app", rows); err != nil {
		t.Fatal(err)
	}
	if after := countStats(t, db); !reflect.DeepEqual(after, before) {
		t.Fatalf("rows after a second save %v, before %v", after, before)
	}
	compareStats(t, readAllStats(t, db, "acme/app"), wantRead(rows))

	// The repository spelled in another case updates the same rows, which
	// keep their first spelling; reads find them in any case.
	again := statsRows("", 2)
	if err := db.SaveStats(ctx, "Acme/App", again); err != nil {
		t.Fatal(err)
	}
	if after := countStats(t, db); !reflect.DeepEqual(after, before) {
		t.Fatalf("rows after saving as Acme/App %v, want %v", after, before)
	}
	want := wantRead(statsRows("acme/app", 2))
	compareStats(t, readAllStats(t, db, "ACME/app"), want)

	// Rows not passed are left alone.
	one := StatsRows{Files: []StatsFile{{Day: statsNow, Path: "README.md", Pulls: 1}}}
	if err := db.SaveStats(ctx, "acme/app", one); err != nil {
		t.Fatal(err)
	}
	got := readAllStats(t, db, "acme/app")
	want.Files = append(want.Files, StatsFile{Repo: "acme/app", Day: dateOf(statsNow), Path: "README.md", Pulls: 1})
	compareStats(t, got, want)

	// Nothing to save is fine.
	if err := db.SaveStats(ctx, "acme/app", StatsRows{}); err != nil {
		t.Fatal(err)
	}
}

func TestSaveStatsAllOrNothing(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	if err := db.SaveStats(ctx, "acme/app", statsRows("acme/app", 1)); err != nil {
		t.Fatal(err)
	}
	before := readAllStats(t, db, "acme/app")

	// The database refuses the last row (a NUL in text): nothing of the
	// refresh is written, neither updates nor new rows.
	bad := statsRows("acme/app", 5)
	bad.Pulls = append(bad.Pulls, StatsPull{PR: 99, Opened: statsNow, Outcome: "open", ComputedAt: statsNow})
	bad.Breaks = append(bad.Breaks, StatsBreak{PR: 100, MergeCommit: "a\x00b", FailingFrom: statsNow})
	if err := db.SaveStats(ctx, "acme/app", bad); err == nil {
		t.Fatal("a save the database refused reported no error")
	}
	compareStats(t, readAllStats(t, db, "acme/app"), before)

	// Rows of another repository, or parts with no columns, are refused
	// before anything is written.
	other := statsRows("acme/other", 1)
	other.Blockers[0].Repo = "acme/app"
	if err := db.SaveStats(ctx, "acme/other", other); err == nil || !strings.Contains(err.Error(), "save each repository on its own") {
		t.Fatalf("a row of another repository: %v", err)
	}
	odd := statsRows("acme/other", 1)
	odd.Pulls[0].Parts["coffee"] = StatsPart{Seconds: 1}
	if err := db.SaveStats(ctx, "acme/other", odd); err == nil || !strings.Contains(err.Error(), "coffee") {
		t.Fatalf("an unknown part: %v", err)
	}
	if err := db.SaveStats(ctx, " ", odd); err == nil {
		t.Fatal("a save without a repository was accepted")
	}
	// Code host reviews of another repository or with no account, and an
	// account's day with no account, are refused too.
	for name, bad := range map[string]func(*StatsRows){
		"reviews of another repository": func(r *StatsRows) { r.HostReviews[0].Repo = "acme/app" },
		"reviews with no account":       func(r *StatsRows) { r.HostReviews[1].Account = " " },
		"an account's day with no name": func(r *StatsRows) { r.Days[2].Agent = "" },
	} {
		rows := statsRows("acme/other", 1)
		bad(&rows)
		if err := db.SaveStats(ctx, "acme/other", rows); err == nil {
			t.Errorf("%s was saved", name)
		}
	}
	if got := readAllStats(t, db, "acme/other"); got.count() != 0 {
		t.Fatalf("refused saves wrote %+v", got)
	}
}

func TestStatsReadsByPeriod(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	d := func(month time.Month, day int) time.Time { return time.Date(2026, month, day, 0, 0, 0, 0, time.UTC) }
	rows := StatsRows{
		Days: []StatsDay{{Day: d(10, 1)}, {Day: d(10, 15)}, {Day: d(10, 31)}},
		Pulls: []StatsPull{
			{PR: 1, Opened: d(9, 1), Ended: d(9, 30).Add(23 * time.Hour), Outcome: "merged"}, // ended before
			{PR: 2, Opened: d(9, 1), Ended: d(10, 1), Outcome: "merged"},                     // first moment
			{PR: 3, Opened: d(10, 2), Ended: d(10, 15).Add(23*time.Hour + 59*time.Minute), Outcome: "closed"},
			{PR: 4, Opened: d(10, 10), Ended: d(10, 16), Outcome: "merged"}, // ended after
			{PR: 5, Opened: d(8, 1), Outcome: "open"},                       // still open, however old
		},
		Breaks: []StatsBreak{
			{PR: 1, FailingFrom: d(9, 28), FailingTo: d(9, 29)},   // over before
			{PR: 2, FailingFrom: d(9, 30), FailingTo: d(10, 2)},   // overlaps the start
			{PR: 3, FailingFrom: d(10, 20)},                       // still failing
			{PR: 4, FailingFrom: d(10, 16), FailingTo: d(10, 17)}, // after
		},
		Files:    []StatsFile{{Day: d(9, 30), Path: "a"}, {Day: d(10, 1), Path: "b"}, {Day: d(10, 15), Path: "c"}},
		Blockers: []StatsBlocker{{Day: d(10, 15), Blocker: "#1"}, {Day: d(10, 16), Blocker: "#2"}},
		HostReviews: []StatsHostReview{{Day: d(9, 30), Account: "a"}, {Day: d(10, 1), Account: "Alice"}, {Day: d(10, 15), Account: "bob"},
			{Day: d(10, 16), Account: "c"}},
		Runs: []StatsRun{
			{Run: "old", Started: statsNow.Add(-50 * time.Hour), Ended: statsNow.Add(-49 * time.Hour)},
			{Run: "ended-since", Started: statsNow.Add(-30 * time.Hour), Ended: statsNow.Add(-time.Hour)},
			{Run: "running", Started: statsNow.Add(-40 * time.Hour)},
			{Run: "new", Started: statsNow.Add(-2 * time.Hour), Ended: statsNow.Add(-time.Hour)},
		},
	}
	for i := range rows.Pulls {
		rows.Pulls[i].ComputedAt = statsNow
	}
	for i := range rows.Days {
		rows.Days[i].ComputedAt = statsNow
	}
	if err := db.SaveStats(ctx, "acme/app", rows); err != nil {
		t.Fatal(err)
	}
	// 1 to 15 October, given as times inside those days.
	from, to := d(10, 1).Add(5*time.Hour), d(10, 15).Add(20*time.Hour)
	repos := []string{"acme/app", "Acme/App", "acme/none", " "}

	days, err := db.StatsDays(ctx, repos, from, to)
	if err != nil || len(days) != 2 || !days[0].Day.Equal(d(10, 1)) || !days[1].Day.Equal(d(10, 15)) {
		t.Errorf("days = %+v, %v", days, err)
	}
	pulls, err := db.StatsPulls(ctx, repos, from, to)
	var prs []int
	for _, p := range pulls {
		prs = append(prs, p.PR)
	}
	if err != nil || !reflect.DeepEqual(prs, []int{5, 2, 3}) { // by when they opened
		t.Errorf("pulls = %v, %v; want 5, 2, 3", prs, err)
	}
	breaks, err := db.StatsBreaks(ctx, repos, from, to)
	prs = nil
	for _, b := range breaks {
		prs = append(prs, b.PR)
	}
	if err != nil || !reflect.DeepEqual(prs, []int{2}) {
		t.Errorf("breaks = %v, %v; want 2", prs, err)
	}
	if breaks, _ := db.StatsBreaks(ctx, repos, from, d(10, 31)); len(breaks) != 3 {
		t.Errorf("breaks to 31 Oct = %+v, want 2, 4 and the one still failing", breaks)
	}
	files, err := db.StatsFiles(ctx, repos, from, to)
	if err != nil || len(files) != 2 || files[0].Path != "b" || files[1].Path != "c" {
		t.Errorf("files = %+v, %v", files, err)
	}
	blockers, err := db.StatsBlockers(ctx, repos, from, to)
	if err != nil || len(blockers) != 1 || blockers[0].Blocker != "#1" {
		t.Errorf("blockers = %+v, %v", blockers, err)
	}
	runs, err := db.StatsRuns(ctx, []string{"ACME/app"}, statsNow.Add(-24*time.Hour))
	var names []string
	for _, r := range runs {
		names = append(names, r.Run)
	}
	if err != nil || !reflect.DeepEqual(names, []string{"running", "ended-since", "new"}) {
		t.Errorf("runs = %v, %v", names, err)
	}

	hr, err := db.StatsHostReviews(ctx, repos, from, to)
	if err != nil || len(hr) != 2 || !hr[0].Day.Equal(d(10, 1)) || hr[1].Account != "bob" {
		t.Errorf("host reviews = %+v, %v", hr, err)
	}

	// No repositories: nothing, without asking the database. Too many: refused.
	if days, err := db.StatsDays(ctx, nil, from, to); err != nil || days != nil {
		t.Errorf("no repositories: %v, %v", days, err)
	}
	many := make([]string, MaxStatsRepos+1)
	for i := range many {
		many[i] = fmt.Sprintf("acme/r%d", i)
	}
	if _, err := db.StatsPulls(ctx, many, from, to); err == nil {
		t.Error("more than MaxStatsRepos repositories were read")
	}
	if _, err := db.StatsHostReviews(ctx, many, from, to); err == nil {
		t.Error("more than MaxStatsRepos repositories' code host reviews were read")
	}
}

// Code host reviews are kept KeepStats, by day, like stats_daily's rows.
func TestDeleteOldStatsHostReviews(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	keep, gone := statsNow.Add(-KeepStats+24*time.Hour), statsNow.Add(-KeepStats-24*time.Hour)
	if err := db.SaveStats(ctx, "acme/app", StatsRows{HostReviews: []StatsHostReview{
		{Day: keep, Account: "keep", Approved: 1, ComputedAt: statsNow}, {Day: gone, Account: "gone", Approved: 1, ComputedAt: statsNow},
	}}); err != nil {
		t.Fatal(err)
	}
	n, err := db.DeleteOldStatsHostReviews(ctx, statsNow)
	if err != nil || n != 1 {
		t.Fatalf("deleted %d, %v; want 1", n, err)
	}
	left, err := db.StatsHostReviews(ctx, []string{"acme/app"}, gone, statsNow)
	if err != nil || len(left) != 1 || left[0].Account != "keep" {
		t.Fatalf("left %+v, %v", left, err)
	}
	if n, err := db.DeleteOldStatsHostReviews(ctx, statsNow); err != nil || n != 0 {
		t.Errorf("second run: %d, %v", n, err)
	}
}

func TestStatsEvents(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	since := statsNow.Add(-48 * time.Hour)
	old := statsNow.Add(-60 * 24 * time.Hour)
	add := func(at time.Time, repo string, pr int, task, kind string) {
		t.Helper()
		if _, err := db.pool.Exec(ctx, `INSERT INTO events (at, repo, kind, agent, task, pr, detail) VALUES ($1, $2, $3, '', $4, $5, '')`,
			at, repo, kind, task, pr); err != nil {
			t.Fatal(err)
		}
	}
	add(old, "acme/app", 5, "", "pr_opened")                        // listed pull request, old
	add(old.Add(time.Hour), "Acme/App", 0, "#9", "claim_granted")   // listed task, old, other spelling
	add(old.Add(time.Hour), "acme/app", 6, "", "pr_opened")         // not listed, old
	add(old, "acme/other", 5, "#9", "pr_opened")                    // another repository
	add(statsNow.Add(-time.Hour), "acme/app", 5, "#9", "pr_merged") // recent and listed: once
	add(statsNow.Add(-time.Hour), "acme/app", 6, "", "pr_pushed")   // recent, same time: by ID
	add(since.Add(-time.Minute), "acme/app", 7, "", "pr_opened")    // just before since

	evs, err := db.StatsEvents(ctx, "acme/APP", since, []int{5}, []string{"#9"})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	var last stats.Event
	for i, e := range evs {
		got = append(got, fmt.Sprintf("%s %d %s %s", e.Kind, e.PR, e.Task, e.Repo))
		if e.ID == 0 || e.At.Location() != time.UTC {
			t.Errorf("event %d: ID %d, time %v", i, e.ID, e.At)
		}
		if i > 0 && (e.At.Before(last.At) || (e.At.Equal(last.At) && e.ID <= last.ID)) {
			t.Errorf("event %d out of (at, id) order", i)
		}
		last = e
	}
	want := []string{"pr_opened 5  acme/app", "claim_granted 0 #9 Acme/App", "pr_merged 5 #9 acme/app", "pr_pushed 6  acme/app"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("events:\n got %q\nwant %q", got, want)
	}

	// Without pull requests or tasks: only the recent ones.
	if evs, err := db.StatsEvents(ctx, "acme/app", since, nil, nil); err != nil || len(evs) != 2 {
		t.Fatalf("recent only: %d events, %v", len(evs), err)
	}
	// Too many to read at once.
	if _, err := db.StatsEvents(ctx, "acme/app", since, make([]int, MaxStatsRefs+1), nil); err == nil {
		t.Fatal("more than MaxStatsRefs pull requests were read")
	}
}

// StatsEventsBetween reads the period [from, to) and the listed pull
// requests' and tasks' events before to, never an event at or after to: a
// past period with more than MaxStatsRows events after it still reads in
// full, where StatsEvents (since from) refuses.
func TestStatsEventsBetween(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	from, to := statsNow.Add(-72*time.Hour), statsNow.Add(-48*time.Hour)
	old := statsNow.Add(-60 * 24 * time.Hour)
	add := func(at time.Time, repo string, pr int, task, kind string) {
		t.Helper()
		if _, err := db.pool.Exec(ctx, `INSERT INTO events (at, repo, kind, agent, task, pr, detail) VALUES ($1, $2, $3, '', $4, $5, '')`,
			at, repo, kind, task, pr); err != nil {
			t.Fatal(err)
		}
	}
	add(old, "acme/app", 5, "", "pr_opened")                      // listed pull request, before the period
	add(old.Add(time.Hour), "Acme/App", 0, "#9", "claim_granted") // listed task, before it, other spelling
	add(old.Add(time.Hour), "acme/app", 6, "", "pr_opened")       // not listed, before it
	add(from.Add(-time.Minute), "acme/app", 7, "", "pr_opened")   // just before from
	add(from, "acme/app", 6, "", "pr_pushed")                     // at from: in it
	add(from.Add(time.Hour), "acme/other", 5, "#9", "pr_pushed")  // another repository
	add(to.Add(-time.Second), "acme/app", 5, "#9", "pr_merged")   // in it and listed: once
	add(to, "acme/app", 5, "#9", "pr_closed")                     // at to, listed: not read
	add(to, "acme/app", 6, "", "pr_closed")                       // at to: not read
	// After the period: more events than one read may return, of the
	// listed pull request and task too.
	if _, err := db.pool.Exec(ctx, `INSERT INTO events (at, repo, kind, agent, task, pr, detail)
		SELECT $1::timestamptz + n * interval '1 millisecond', 'acme/app', 'pr_pushed', '', '#9', 5, ''
		FROM generate_series(1, $2::int) AS n`, to, MaxStatsRows+1); err != nil {
		t.Fatal(err)
	}

	evs, err := db.StatsEventsBetween(ctx, "acme/APP", from, to, []int{5}, []string{"#9"})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	var last stats.Event
	for i, e := range evs {
		got = append(got, fmt.Sprintf("%s %d %s %s", e.Kind, e.PR, e.Task, e.Repo))
		if e.ID == 0 || e.At.Location() != time.UTC || !e.At.Before(to) {
			t.Errorf("event %d: ID %d, time %v", i, e.ID, e.At)
		}
		if i > 0 && (e.At.Before(last.At) || (e.At.Equal(last.At) && e.ID <= last.ID)) {
			t.Errorf("event %d out of (at, id) order", i)
		}
		last = e
	}
	want := []string{"pr_opened 5  acme/app", "claim_granted 0 #9 Acme/App", "pr_pushed 6  acme/app", "pr_merged 5 #9 acme/app"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("events:\n got %q\nwant %q", got, want)
	}

	// Without pull requests or tasks: only the period.
	if evs, err := db.StatsEventsBetween(ctx, "acme/app", from, to, nil, nil); err != nil || len(evs) != 2 {
		t.Fatalf("period only: %d events, %v", len(evs), err)
	}
	// An empty period: only the listed pull requests' events before it.
	if evs, err := db.StatsEventsBetween(ctx, "acme/app", from, from, []int{5}, nil); err != nil || len(evs) != 1 || evs[0].PR != 5 || !evs[0].At.Equal(old) {
		t.Fatalf("before from: %+v, %v", evs, err)
	}
	// The read it replaces fails on the events after the period.
	if _, err := db.StatsEvents(ctx, "acme/app", from, nil, nil); !errors.Is(err, ErrTooManyStats) {
		t.Fatalf("StatsEvents = %v, want ErrTooManyStats", err)
	}
	// NewestStatsEvents gives the newest that fit instead, in order.
	if evs, err := db.NewestStatsEvents(ctx, "acme/APP", from); err != nil || len(evs) != MaxStatsRows ||
		evs[0].At.Before(to) || !evs[0].At.Before(evs[len(evs)-1].At) {
		t.Fatalf("newest events: %d, %v; want the newest %d, oldest first", len(evs), err, MaxStatsRows)
	}
	// Too many to read at once, and periods without both ends or ending
	// before they start, are refused.
	if _, err := db.StatsEventsBetween(ctx, "acme/app", from, to, make([]int, MaxStatsRefs+1), nil); err == nil {
		t.Fatal("more than MaxStatsRefs pull requests were read")
	}
	for _, p := range [][2]time.Time{{{}, to}, {from, {}}, {to, from}} {
		if _, err := db.StatsEventsBetween(ctx, "acme/app", p[0], p[1], nil, nil); err == nil {
			t.Errorf("period %v to %v was read", p[0], p[1])
		}
	}
}

// PreventedCounts counts the period's events in the database, grouped by
// kind and detail: only [from, to) of the one repository, and still with
// more events than MaxStatsRows in the period, which StatsEvents refuses.
func TestPreventedCounts(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	from, to := statsNow.Add(-48*time.Hour), statsNow
	add := func(at time.Time, repo, kind, task, detail string) {
		t.Helper()
		if _, err := db.pool.Exec(ctx, `INSERT INTO events (at, repo, kind, agent, task, pr, detail) VALUES ($1, $2, $3, '', $4, 0, $5)`,
			at, repo, kind, task, detail); err != nil {
			t.Fatal(err)
		}
	}
	in := statsNow.Add(-time.Hour)
	add(in, "acme/app", events.StartHeld, "", "budget")
	add(in, "Acme/App", events.StartHeld, "", " Budget ") // other spellings: the same group
	add(in, "acme/app", events.StartHeld, "", "paused")
	add(in, "acme/app", events.TaskHeld, "#6", "review_rounds")
	add(in, "acme/app", events.TaskHeld, "#6", "review_rounds") // same task: one task
	add(in, "acme/app", events.TaskHeld, "#7", "review_rounds")
	add(in, "acme/app", events.TaskHeld, "#5", "run_limit")
	add(in, "acme/app", events.PRPhase, "", "budget")                       // another kind
	add(in, "acme/other", events.StartHeld, "", "budget")                   // another repository
	add(from.Add(-time.Second), "acme/app", events.StartHeld, "", "budget") // before the period
	add(to, "acme/app", events.StartHeld, "", "budget")                     // at its end: not in it
	// More files_in_use answers in the period than one read may return.
	if _, err := db.pool.Exec(ctx, `INSERT INTO events (at, repo, kind, agent, task, pr, detail)
		SELECT $1::timestamptz - n * interval '1 millisecond', 'acme/app', 'task_asked', '', '', 0, 'files_in_use'
		FROM generate_series(1, $2::int) AS n`, in, MaxStatsRows+1); err != nil {
		t.Fatal(err)
	}

	got, err := db.PreventedCounts(ctx, "acme/APP", from, to)
	if err != nil {
		t.Fatal(err)
	}
	want := []stats.PreventedGroup{
		{Kind: events.StartHeld, Detail: "budget", Events: 2},
		{Kind: events.StartHeld, Detail: "paused", Events: 1},
		{Kind: events.TaskAsked, Detail: "files_in_use", Events: MaxStatsRows + 1},
		{Kind: events.TaskHeld, Detail: "review_rounds", Events: 3, Tasks: 2},
		{Kind: events.TaskHeld, Detail: "run_limit", Events: 1, Tasks: 1},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("groups:\n got %+v\nwant %+v", got, want)
	}
	if _, err := db.StatsEvents(ctx, "acme/app", from, nil, nil); !errors.Is(err, ErrTooManyStats) {
		t.Fatalf("StatsEvents = %v, want ErrTooManyStats (the read the counts replace)", err)
	}

	// A period without both ends, or ending before it starts, is refused.
	for _, p := range [][2]time.Time{{{}, to}, {from, {}}, {to, from}, {from, from}} {
		if _, err := db.PreventedCounts(ctx, "acme/app", p[0], p[1]); err == nil {
			t.Errorf("period %v to %v was counted", p[0], p[1])
		}
	}
}

func TestEventRepos(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	add := func(at time.Time, repo string) {
		t.Helper()
		if _, err := db.pool.Exec(ctx, `INSERT INTO events (at, repo, kind, agent, task, pr, detail) VALUES ($1, $2, 'pr_opened', '', '', 1, '')`, at, repo); err != nil {
			t.Fatal(err)
		}
	}
	add(statsNow.Add(-time.Hour), "acme/b")
	add(statsNow.Add(-2*time.Hour), "Acme/B") // same repository, other spelling
	add(statsNow.Add(-3*time.Hour), "acme/a")
	add(statsNow.Add(-48*time.Hour), "acme/old")
	got, err := db.EventRepos(ctx, statsNow.Add(-24*time.Hour))
	if err != nil || len(got) != 2 || got[0] != "acme/a" || !strings.EqualFold(got[1], "acme/b") {
		t.Fatalf("active = %v, %v", got, err)
	}
	if all, err := db.EventRepos(ctx, statsNow.Add(-90*24*time.Hour)); err != nil || len(all) != 3 {
		t.Fatalf("known = %v, %v", all, err)
	}
}

// The pull request and task parts of StatsEvents use their indexes, in the
// generic plan a reused prepared statement gets (which can't see the
// values, so it relies on the conditions written in the query): with
// sequential scans discouraged, the plan still has none on events, which
// it would if no index could serve a part.
func TestStatsEventsUsesIndexes(t *testing.T) {
	t.Parallel()
	for _, sql := range []string{statsEventsSQL, statsEventsBetweenSQL} {
		assertStatsEventsPlan(t, sql)
	}
}

// assertStatsEventsPlan fails t unless sql's generic plan reads events
// through the pull request and task indexes, with no sequential scan.
func assertStatsEventsPlan(t *testing.T, sql string) {
	t.Helper()

	db := testDB(t)
	ctx := context.Background()
	conn, err := db.pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	res, err := conn.Conn().PgConn().Exec(ctx, "SET enable_seqscan = off; EXPLAIN (GENERIC_PLAN) "+sql+"; RESET enable_seqscan").ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	var plan []string
	for _, r := range res {
		for _, row := range r.Rows {
			plan = append(plan, string(row[0]))
		}
	}
	text := strings.Join(plan, "\n")
	if strings.Contains(text, "Seq Scan on events") || !strings.Contains(text, "events_repo_pr") || !strings.Contains(text, "events_repo_task") {
		t.Fatalf("plan doesn't use the pull request and task indexes:\n%s", text)
	}
}

// PreventedCounts reads only the period through an index on at
// (events_repo_at or events_at), not a scan of every event, in the generic
// plan a reused prepared statement gets.
func TestPreventedCountsUsesIndex(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	conn, err := db.pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	res, err := conn.Conn().PgConn().Exec(ctx, "SET enable_seqscan = off; EXPLAIN (GENERIC_PLAN) "+preventedCountsSQL+"; RESET enable_seqscan").ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	var plan []string
	for _, r := range res {
		for _, row := range r.Rows {
			plan = append(plan, string(row[0]))
		}
	}
	text := strings.Join(plan, "\n")
	if strings.Contains(text, "Seq Scan on events") || !strings.Contains(text, "at >= $2") || !strings.Contains(text, "at < $3") {
		t.Fatalf("plan doesn't read the period through an index:\n%s", text)
	}
}

func TestTryStatsLock(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	other, err := Open(ctx, db.pool.Config().ConnString()) // a second server copy
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()

	release, ok := db.TryStatsLock(ctx, "acme/app")
	if !ok {
		t.Fatal("first holder refused")
	}
	if _, ok := db.TryStatsLock(ctx, "Acme/App"); ok {
		t.Fatal("a second holder in the same copy got the lock")
	}
	if _, ok := other.TryStatsLock(ctx, "acme/app"); ok {
		t.Fatal("a second holder in another copy got the lock")
	}
	// It is apart from the dispatcher's lock and other repositories'.
	unlock, ok, err := other.TryLockRepo(ctx, "acme/app")
	if err != nil || !ok {
		t.Fatalf("the dispatcher's lock for the same repository: %v, %v", ok, err)
	}
	unlock()
	r2, ok := other.TryStatsLock(ctx, "acme/other")
	if !ok {
		t.Fatal("another repository's lock refused")
	}
	r2()

	release()
	release() // again: nothing happens
	r3, ok := other.TryStatsLock(ctx, "acme/app")
	if !ok {
		t.Fatal("the lock isn't free after release")
	}
	r3()
	if r4, ok := db.TryStatsLock(ctx, "acme/app"); !ok {
		t.Fatal("this copy can't take it again")
	} else {
		r4()
	}
}

// With ReplaceFrom, a save replaces the repository's per agent and account
// rows and code host reviews from that day on: a row the new save doesn't
// make goes. The whole repository's rows, older days and other
// repositories stay; without ReplaceFrom nothing is deleted.
func TestSaveStatsReplacesAgentRows(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	day := dateOf(statsNow)
	old := day.AddDate(0, 0, -2)
	first := func(repo string) StatsRows {
		return StatsRows{
			Days: []StatsDay{
				{Repo: repo, Day: day, TasksTaken: 1, TaskAsked: map[string]int{}, ComputedAt: statsNow},
				{Repo: repo, Day: day, Agent: "bot", Account: true, PRs: 1, TaskAsked: map[string]int{}, ComputedAt: statsNow},
				{Repo: repo, Day: day, Agent: "octo/gone", Runs: 1, TaskAsked: map[string]int{}, ComputedAt: statsNow},
				{Repo: repo, Day: old, Agent: "octo/old", PRs: 1, TaskAsked: map[string]int{}, ComputedAt: statsNow},
			},
			HostReviews: []StatsHostReview{
				{Repo: repo, Day: day, Account: "alice", Approved: 1, ComputedAt: statsNow},
				{Repo: repo, Day: old, Account: "bob", Approved: 1, ComputedAt: statsNow},
			},
		}
	}
	for _, repo := range []string{"acme/app", "acme/other"} {
		if err := db.SaveStats(ctx, repo, first(repo)); err != nil {
			t.Fatal(err)
		}
	}
	// Saved again without ReplaceFrom, the rows only add up.
	if err := db.SaveStats(ctx, "acme/app", StatsRows{Days: []StatsDay{
		{Repo: "acme/app", Day: day, Agent: "octo/builder-a", PRs: 1, TaskAsked: map[string]int{}, ComputedAt: statsNow},
	}}); err != nil {
		t.Fatal(err)
	}
	if n := countStats(t, db)["stats_daily"]; n != 9 {
		t.Fatalf("stats_daily rows = %d, want 9: a save without ReplaceFrom deleted rows", n)
	}
	// The next refresh gives the pull request to the agent.
	if err := db.SaveStats(ctx, "ACME/App", StatsRows{ReplaceFrom: day.Add(5 * time.Hour), Days: []StatsDay{
		{Repo: "acme/app", Day: day, TasksTaken: 2, TaskAsked: map[string]int{}, ComputedAt: statsNow},
		{Repo: "acme/app", Day: day, Agent: "octo/builder-a", PRs: 1, TaskAsked: map[string]int{}, ComputedAt: statsNow},
	}}); err != nil {
		t.Fatal(err)
	}
	from, to := old, day
	rows := func(repo string) []string {
		days := allStatsDays(t, db, []string{repo}, from, to)
		reviews, err := db.StatsHostReviews(ctx, []string{repo}, from, to)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, d := range days {
			out = append(out, fmt.Sprintf("%s %q acct=%v taken %d prs %d", d.Day.Format(time.DateOnly), d.Agent, d.Account, d.TasksTaken, d.PRs))
		}
		for _, r := range reviews {
			out = append(out, fmt.Sprintf("%s review %s", r.Day.Format(time.DateOnly), r.Account))
		}
		return out
	}
	o, d := old.Format(time.DateOnly), day.Format(time.DateOnly)
	want := []string{
		o + ` "octo/old" acct=false taken 0 prs 1`,
		d + ` "" acct=false taken 2 prs 0`,
		d + ` "octo/builder-a" acct=false taken 0 prs 1`,
		o + " review bob",
	}
	if got := rows("acme/app"); !reflect.DeepEqual(got, want) {
		t.Errorf("acme/app after the replacing save:\n got %q\nwant %q", got, want)
	}
	wantOther := []string{
		o + ` "octo/old" acct=false taken 0 prs 1`,
		d + ` "" acct=false taken 1 prs 0`,
		d + ` "bot" acct=true taken 0 prs 1`,
		d + ` "octo/gone" acct=false taken 0 prs 0`,
		o + " review bob",
		d + " review alice",
	}
	if got := rows("acme/other"); !reflect.DeepEqual(got, wantOther) {
		t.Errorf("another repository was touched:\n got %q\nwant %q", got, wantOther)
	}
}

func TestDeleteStatsBeforeKeepsOnlyTheOwnRepository(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	rows := statsRows("acme/app", 1) // pull 7 opened 2026-10-31 01:00, pull 8 at 02:00
	if err := db.SaveStats(ctx, "acme/app", rows); err != nil {
		t.Fatal(err)
	}
	other := statsRows("acme/other", 1)
	if err := db.SaveStats(ctx, "acme/other", other); err != nil {
		t.Fatal(err)
	}
	before := countStats(t, db)

	// Nothing to cut: a zero time, or a repository created before the rows.
	for _, since := range []time.Time{{}, time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)} {
		if err := db.DeleteStatsBefore(ctx, "acme/app", since); err != nil {
			t.Fatal(err)
		}
		if after := countStats(t, db); !reflect.DeepEqual(after, before) {
			t.Fatalf("rows after cutting at %v: %v, want %v", since, after, before)
		}
	}

	// Created after the rows (another repository had the name): they go,
	// in any spelling of the name; another repository's stay.
	if err := db.DeleteStatsBefore(ctx, "ACME/app", time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	got := readAllStats(t, db, "acme/app")
	if len(got.Pulls) != 0 || len(got.Tasks) != 0 || len(got.Days) != 0 {
		t.Fatalf("rows left of the older repository: %+v", got)
	}
	compareStats(t, readAllStats(t, db, "acme/other"), wantRead(other))
}

func TestStatsPullsOverlongListsOnlyWaitsLongerThanTheRepository(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	at := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	rows := StatsRows{Pulls: []StatsPull{
		{PR: 1, Opened: at, Ended: at.Add(time.Hour), Outcome: "merged", Parts: map[string]StatsPart{stats.PartAgent: {Seconds: 33 * 86400, Starts: 1}}},
		{PR: 2, Opened: at, Ended: at.Add(time.Hour), Outcome: "merged", Parts: map[string]StatsPart{stats.PartAgent: {Seconds: 3600, Starts: 1}}},
		{PR: 3, Opened: at, Ended: at.Add(time.Hour), Outcome: "merged", Parts: map[string]StatsPart{stats.PartMerge: {Seconds: 7 * 86400, Starts: 1}}},
	}}
	if err := db.SaveStats(ctx, "acme/app", rows); err != nil {
		t.Fatal(err)
	}
	other := StatsRows{Pulls: []StatsPull{
		{PR: 9, Opened: at, Ended: at.Add(time.Hour), Outcome: "merged", Parts: map[string]StatsPart{stats.PartAgent: {Seconds: 33 * 86400, Starts: 1}}},
	}}
	if err := db.SaveStats(ctx, "acme/other", other); err != nil {
		t.Fatal(err)
	}
	got, err := db.StatsPullsOverlong(ctx, "ACME/app", 6*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, []int{1, 3}) {
		t.Fatalf("overlong = %v, want [1 3]", got)
	}
	for _, max := range []time.Duration{0, -time.Hour} {
		if got, err := db.StatsPullsOverlong(ctx, "acme/app", max); err != nil || len(got) != 0 {
			t.Fatalf("max %v: overlong = %v, %v; want none", max, got, err)
		}
	}
}
