package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/testdb"
	mpusage "github.com/mergepace/mergepace/internal/usage"
	"github.com/mergepace/mergepace/internal/web"
)

func TestStatsRowsMapsEveryTable(t *testing.T) {
	now := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	day := time.Date(2026, 11, 6, 0, 0, 0, 0, time.UTC)
	var hist stats.Histogram
	hist.Add(7 * time.Minute)
	in := stats.Rows{
		Repo: "acme/app", Now: now,
		Days: []stats.Day{{
			Repo: "acme/app", Date: day,
			Seconds:             map[string]float64{stats.PartTests: 90.4, stats.PartReviewPeople: 60},
			Started:             map[string]int{stats.PartTests: 2, stats.PartHeld: 1},
			Longest:             map[string]float64{stats.PartTests: 70.6},
			ReviewPeopleDefault: stats.PartTotal{Seconds: 30, Started: 1, Longest: 30},
			TimeToMerge:         hist, PRsReviewed: 2, TestsStoppedMinutes: 4.4, MainRedSeconds: 10.6, TasksTaken: 3,
		}},
		Pulls: []stats.Pull{{
			Repo: "acme/app", PR: 5, Task: "#7", Opened: now.Add(-time.Hour), Outcome: stats.OutcomeOpen,
			Seconds: map[string]float64{stats.PartTests: 61.5}, Started: map[string]int{stats.PartTests: 1, stats.PartHeld: 1},
			Reviewed: true, ChangesAsked: 1, Commits: 3, Redone: true,
		}},
		Tasks: []stats.TaskRound{{
			Repo: "acme/app", Task: "#7", Round: 1, Seen: now.Add(-2 * time.Hour), PR: 5, Outcome: stats.TaskPR,
			Agent: 30.2, FreeTask: 40, Blockers: []string{"files #12", "after #44"},
		}},
		Files:    []stats.FileDay{{Repo: "acme/app", Date: day, Path: "a.go", MostAtOnce: 2, Pulls: 2, Tasks: 1, Seconds: 12.4}},
		Blockers: []stats.BlockerDay{{Repo: "acme/app", Date: day, Kind: "files", Ref: "#12", Tasks: 1, Seconds: 5}, {Repo: "acme/app", Date: day, Kind: "after", Ref: "#44", Tasks: 2, Seconds: 9}},
		Breaks:   []stats.Break{{Repo: "acme/app", PR: 5, Commit: "abc", From: now.Add(-time.Hour)}},
	}
	got := statsRows(in)

	d := got.Days[0]
	if d.Repo != "acme/app" || !d.Day.Equal(day) || d.Agent != "" || !d.ComputedAt.Equal(now) {
		t.Errorf("day = %+v", d)
	}
	wantParts := map[string]store.StatsDayPart{
		stats.PartTests:               {Seconds: 90, Starts: 2, Longest: 71},
		stats.PartReviewPeople:        {Seconds: 60},
		stats.PartHeld:                {Starts: 1},
		store.PartReviewPeopleDefault: {Seconds: 30, Starts: 1, Longest: 30},
	}
	if !reflect.DeepEqual(d.Parts, wantParts) {
		t.Errorf("day parts = %+v, want %+v", d.Parts, wantParts)
	}
	if d.PRsReviewed != 2 || d.TestsStoppedMinutes != 4 || d.MainRedSeconds != 11 || d.TasksTaken != 3 || d.TimeToMerge != hist {
		t.Errorf("day numbers = %+v", d)
	}

	p := got.Pulls[0]
	if p.PR != 5 || p.Task != "#7" || p.Reviewed != 1 || !p.Redone || p.Commits != 3 || p.ChangesAsked != 1 || p.Outcome != "open" {
		t.Errorf("pull = %+v", p)
	}
	if want := map[string]store.StatsPart{stats.PartTests: {Seconds: 62, Starts: 1}, stats.PartHeld: {Starts: 1}}; !reflect.DeepEqual(p.Parts, want) {
		t.Errorf("pull parts = %+v", p.Parts)
	}

	tk := got.Tasks[0]
	if tk.Task != "#7" || tk.Outcome != "pr" || tk.AgentSeconds != 30 || tk.FreeTaskSeconds != 40 || !reflect.DeepEqual(tk.Blockers, []string{"pr:12", "#44"}) {
		t.Errorf("task = %+v", tk)
	}
	if f := got.Files[0]; f.Path != "a.go" || f.MostOpen != 2 || f.Pulls != 2 || f.TasksWaited != 1 || f.WaitedSeconds != 12 {
		t.Errorf("file = %+v", f)
	}
	if b := got.Blockers; len(b) != 2 || b[0].Blocker != "pr:12" || b[1].Blocker != "#44" || b[1].TasksWaited != 2 {
		t.Errorf("blockers = %+v", b)
	}
	if b := got.Breaks[0]; b.PR != 5 || b.MergeCommit != "abc" || !b.FailingTo.IsZero() {
		t.Errorf("break = %+v", b)
	}
}

func TestStatsRowsEmpty(t *testing.T) {
	if got := statsRows(stats.Rows{Repo: "acme/app"}); !reflect.DeepEqual(got, store.StatsRows{}) {
		t.Errorf("no rows mapped to %+v", got)
	}
}

// Without a connected database the store says what is wrong and takes no lock.
func TestStatsDBWithoutDatabase(t *testing.T) {
	s := statsDB{func() *store.DB { return nil }}
	ctx := context.Background()
	if _, err := s.EventRepos(ctx, time.Now()); err == nil {
		t.Error("EventRepos worked without a database")
	}
	if _, err := s.Events(ctx, "acme/app", time.Now(), nil, nil); err == nil {
		t.Error("Events worked without a database")
	}
	if _, err := s.LevelPausePeriods(ctx, "acme/app", time.Now(), time.Now()); err == nil {
		t.Error("LevelPausePeriods worked without a database")
	}
	if err := s.Save(ctx, stats.Rows{Repo: "acme/app"}); err == nil {
		t.Error("Save worked without a database")
	}
	if err := s.DeleteOld(ctx, time.Now()); err == nil {
		t.Error("DeleteOld worked without a database")
	}
	if release, ok := s.TryLock(ctx, "acme/app"); ok || release != nil {
		t.Error("TryLock worked without a database")
	}
	if _, err := s.HeldOn(ctx, "acme/app", []stats.AutoKey{{Rule: stats.SuggestFileClash, Target: "go.mod"}}, time.Now()); err == nil {
		t.Error("HeldOn worked without a database")
	}
	if suggestApplyDB(func() *store.DB { return nil })() != nil {
		t.Error("suggestApplyDB gave a store without a database")
	}
}

// The worker's auto suggestion ticks are saved in the database: the second
// tick 15 minutes on gives both ticks, as stats.Decide takes them, and a
// claimed change shows as applied (#4933). The worker is wired with
// AutoApply as stats.AutoApplies says.
func TestStatsWorkerSavesSuggestionTicks(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	url := testdb.Fresh(t, store.SchemaKey(), func(ctx context.Context, url string) error {
		db, err := store.Open(ctx, url)
		if err == nil {
			db.Close()
		}
		return err
	})
	db, err := store.Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	w := newStatsWorker(func() *store.DB { return db }, nil, nil, nil, func() {}, slog.Default())
	if w.Auto == nil || w.AutoApply != stats.AutoApplies {
		t.Fatalf("auto suggestions wired: %v, on %v", w.Auto, w.AutoApply)
	}
	key := stats.AutoKey{Rule: stats.SuggestFileClash, Target: "go.mod"}
	t0 := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	got, err := w.Auto.HeldOn(ctx, "acme/app", []stats.AutoKey{key}, t0)
	if err != nil || len(got[key].Seen) != 1 || !got[key].Seen[0].Equal(t0) {
		t.Fatalf("first tick: %+v, %v", got, err)
	}
	// Claimed just before the second tick (a claim left unfinished longer
	// than store.SuggestionClaimFor doesn't count).
	if _, ok, err := suggestApplyDB(func() *store.DB { return db })().ClaimSuggestion(ctx, "acme/app",
		store.SuggestionKey{Rule: key.Rule, Target: key.Target}, stats.TargetOneAtATime, t0.Add(stats.ApplyHeldFor-time.Minute)); err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	got, err = w.Auto.HeldOn(ctx, "acme/app", []stats.AutoKey{key}, t0.Add(stats.ApplyHeldFor))
	if err != nil || len(got[key].Seen) != 2 || !got[key].Seen[0].Equal(t0) || !got[key].Seen[1].Equal(t0.Add(stats.ApplyHeldFor)) || !got[key].Applied {
		t.Fatalf("second tick: %+v, %v", got, err)
	}
}

// A merge or a close in the event log kicks a refresh; other events don't.
func TestStatsWorkerKicksOnMergeAndClose(t *testing.T) {
	var log events.Log
	hooked := 0
	w := newStatsWorker(func() *store.DB { return nil }, nil, nil, &log, func() { hooked++ }, slog.Default())
	if w.Store == nil || w.Hook == nil || log.OnAdd == nil {
		t.Fatal("the worker isn't wired")
	}
	log.Add(events.Event{Repo: "acme/app", Kind: events.PRMerged, PR: 1})
	log.Add(events.Event{Repo: "acme/app", Kind: events.PRClosed, PR: 2})
	log.Add(events.Event{Repo: "acme/app", Kind: events.PROpened, PR: 3})
	w.Step(context.Background()) // no database: nothing to refresh, no panic
	w.Wait()
	if hooked != 1 {
		t.Errorf("the replay hook ran %d times in a step, want 1", hooked)
	}
}

// usageRollups maps every table of a refresh's usage rows.
func TestUsageRollupsMapsEveryTable(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)
	u, steps := 70.0, int64(3)
	in := stats.UsageRows{
		Repo: "acme/app", From: now.Add(-36 * time.Hour), To: now,
		Runs:  []stats.UsageRunRow{{Run: "s-aaaa000001", Agent: "octo/b", Role: "builder", Tier: "strong", Started: now.Add(-time.Hour), Setup: 5, Working: 60, Tests: 7, Usage: &u, Status: "reported", Steps: &steps, Tasks: []string{"#5"}, PRs: []int{9}}},
		Tasks: []stats.UsageTaskRow{{Task: "#5", Round: 1, Taken: now.Add(-time.Hour), Usage: &u, ReviewRounds: 2, Reverted: true, Bugs: 1}},
		Days:  []stats.UsageDayRow{{Day: time.Date(2026, 11, 16, 0, 0, 0, 0, time.UTC), Agent: "octo/b", Role: "builder", Usage: &u, RunsReported: 1, ThrownAway: map[string]float64{"closed": 4}}},
		Pulls: []stats.UsagePullRow{{PR: 9, Usage: &u, ReviewRounds: 2}},
	}
	got := usageRollups(in)
	if len(got.Runs) != 1 || got.Runs[0].Repo != "acme/app" || got.Runs[0].Tier != "strong" || got.Runs[0].WorkingSeconds != 60 || got.Runs[0].Usage != &u || got.Runs[0].ComputedAt != now {
		t.Errorf("runs: %+v", got.Runs)
	}
	if len(got.Tasks) != 1 || !got.Tasks[0].Reverted || got.Tasks[0].Bugs != 1 || got.Tasks[0].ReviewRounds != 2 {
		t.Errorf("tasks: %+v", got.Tasks)
	}
	if len(got.Days) != 1 || got.Days[0].RunsReported != 1 || got.Days[0].ThrownAway["closed"] != 4 {
		t.Errorf("days: %+v", got.Days)
	}
	if len(got.Pulls) != 1 || got.Pulls[0].PR != 9 {
		t.Errorf("pulls: %+v", got.Pulls)
	}
	// Without the database the usage store says so, like the stats one.
	if _, err := (statsUsageDB{statsDB: statsDB{func() *store.DB { return nil }}}).UsageInputs(context.Background(), "acme/app", now); err == nil {
		t.Error("UsageInputs worked without a database")
	}
}

// A refresh of the stats worker writes usage rows through the database
// (#2539), and a revert 10 days after a review counts as it being wrong.
func TestStatsWorkerWritesUsageRows(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	url := testdb.Fresh(t, store.SchemaKey(), func(ctx context.Context, url string) error {
		db, err := store.Open(ctx, url)
		if err == nil {
			db.Close()
		}
		return err
	})
	db, err := store.Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	now := time.Now().UTC().Truncate(time.Second)
	read := int64(70)
	sealer, err := secret.NewSealer("0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SaveLauncher(ctx, launcher.Launcher{ID: "l-000000000001", Repo: "acme/app", Kind: "webhook", Role: launcher.RoleBuilder, Tier: "strong",
		URL: "https://hooks.example.com/start", Sealed: sealer.Seal("l-000000000001", "s3cret-token-value"), Created: now.Add(-48 * time.Hour), CreatedBy: "octo"}); err != nil {
		t.Fatal(err)
	}
	if err := db.AddStart(ctx, launcher.Start{ID: "s-aaaa000001", Repo: "acme/app", LauncherID: "l-000000000001", Role: launcher.RoleBuilder, Rule: "new_work",
		At: now.Add(-2 * time.Hour), CalledIn: now.Add(-119 * time.Minute), Result: launcher.ResultSent}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.AddUsageReport(ctx, mpusage.Report{Repo: "acme/app", ReportID: "r1", StartID: "s-aaaa000001", Kind: "final", Role: "builder", Tokens: mpusage.Tokens{Read: &read}},
		store.UsageMeta{ReceivedAt: now.Add(-time.Minute), Login: "octo"}); err != nil {
		t.Fatal(err)
	}
	if err := db.AddEvents(ctx, []events.Event{
		{At: now.Add(-12 * 24 * time.Hour), Repo: "acme/app", Kind: events.Approved, Agent: "octo/r", PR: 7, Detail: "abc"},
		{At: now.Add(-2 * 24 * time.Hour), Repo: "acme/app", Kind: events.PRReverts, PR: 9, Detail: "7"},
	}, now); err != nil {
		t.Fatal(err)
	}

	// The inputs hold 30 days of events, not only the worker's 48 hours.
	in, err := (statsUsageDB{statsDB: statsDB{func() *store.DB { return db }}}).UsageInputs(ctx, "acme/app", now.Add(-3*time.Hour))
	if err != nil || len(in.Wider) != 2 || len(in.Starts) != 1 || len(in.Reports) != 1 || in.Tiers["s-aaaa000001"] != "strong" {
		t.Fatalf("usage inputs: %+v, %v; want 2 events, 1 start, 1 report, tier strong", in, err)
	}
	w := newStatsWorker(func() *store.DB { return db }, nil, nil, nil, func() {}, slog.Default())
	if err := w.Refresh(ctx, "acme/app", now); err != nil {
		t.Fatal(err)
	}
	runs, err := db.UsageRuns(ctx, []string{"acme/app"}, now.Add(-72*time.Hour), now.Add(time.Hour))
	if err != nil || len(runs) != 1 || runs[0].Run != "s-aaaa000001" || runs[0].Tier != "strong" || runs[0].Usage == nil || *runs[0].Usage != 70 {
		t.Fatalf("usage runs: %+v, %v; want the start's run, tier strong, usage 70", runs, err)
	}
	days, err := db.UsageDays(ctx, []string{"acme/app"}, now.Add(-72*time.Hour), now.Add(time.Hour))
	if err != nil || len(days) == 0 {
		t.Fatalf("usage days: %+v, %v", days, err)
	}
}

// #3222: the worker reads the stored launcher starts itself, so the
// calls of runs Mergepace started count: two reviewer starts and their
// approval and merge question are two reviewer runs, 40 minutes apart. A
// start the launcher refused (limited) started no run and isn't counted.
// Without the starts every one of those calls counted nowhere, and the
// Report showed "Reviewer runs: 0" next to the reviews.
func TestStatsWorkerCountsStartedReviewerRuns(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	url := testdb.Fresh(t, store.SchemaKey(), func(ctx context.Context, url string) error {
		db, err := store.Open(ctx, url)
		if err == nil {
			db.Close()
		}
		return err
	})
	db, err := store.Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	now := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	at := now.Add(-3 * time.Hour)
	m := func(n int) time.Time { return at.Add(time.Duration(n) * time.Minute) }
	for _, st := range []launcher.Start{
		{ID: "s-cccc000003", Role: launcher.RoleReviewer, PR: 12, At: m(0), CalledIn: m(1), Result: launcher.ResultSent},
		{ID: "s-eeee000005", Role: launcher.RoleReviewer, PR: 13, At: m(10), Result: launcher.ResultLimited},
		{ID: "s-dddd000004", Role: launcher.RoleReviewer, PR: 13, At: m(40), CalledIn: m(41), Result: launcher.ResultSent},
	} {
		st.Repo, st.LauncherID, st.Rule = "acme/app", "l-000000000001", "review"
		if err := db.AddStart(ctx, st); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.AddEvents(ctx, []events.Event{
		{At: m(2), Repo: "acme/app", Kind: events.Approved, Agent: "octo/reviewer-a-s-cccc000003", PR: 12, Detail: "abc"},
		{At: m(42), Repo: "acme/app", Kind: events.CanMerge, Agent: "octo/reviewer-a-s-dddd000004", PR: 13, Detail: "not_yet octo"},
	}, now); err != nil {
		t.Fatal(err)
	}
	w := newStatsWorker(func() *store.DB { return db }, nil, nil, nil, func() {}, slog.Default())
	if w.Starts == nil {
		t.Fatal("the worker reads no starts")
	}
	if err := w.Refresh(ctx, "acme/app", now); err != nil {
		t.Fatal(err)
	}
	days, err := db.StatsDays(ctx, []string{"acme/app"}, at, now)
	if err != nil {
		t.Fatal(err)
	}
	runs, gap, silent := 0, int64(0), 0
	for _, d := range days {
		runs, gap, silent = runs+d.ReviewerRuns, gap+d.ReviewerGapSeconds, silent+d.RunsSilent
	}
	if runs != 2 || gap != 40*60 || silent != 0 {
		t.Errorf("reviewer runs %d, gap %d s, silent %d; want 2 runs 2400 s apart, none silent", runs, gap, silent)
	}
}

// statsStarts keeps each start's run facts and role, and leaves out the
// starts the launcher refused.
func TestStatsStarts(t *testing.T) {
	t.Parallel()

	at := time.Date(2026, 11, 6, 9, 0, 0, 0, time.UTC)
	got := statsStarts([]launcher.Start{
		{ID: "s-01", Repo: "acme/app", Role: launcher.RoleReviewer, PR: 7, At: at, CalledIn: at.Add(time.Minute), Result: launcher.ResultSent},
		{ID: "s-02", Repo: "acme/app", Role: launcher.RoleBuilder, Task: "#3", At: at, Result: launcher.ResultPending},
		{ID: "s-03", Repo: "acme/app", Role: launcher.RolePlanner, At: at, Result: launcher.ResultSent},
		{ID: "s-04", Repo: "acme/app", Role: launcher.RoleReviewer, At: at, Result: launcher.ResultLimited},
		{ID: "s-05", Repo: "acme/app", Role: launcher.RoleBuilder, At: at, Result: launcher.ResultFailed},
	})
	want := []stats.StartInfo{
		{ID: "s-01", Repo: "acme/app", Role: stats.RoleReviewer, PR: 7, Started: at, CalledIn: at.Add(time.Minute)},
		{ID: "s-02", Repo: "acme/app", Role: stats.RoleBuilder, Task: "#3", Started: at},
		{ID: "s-03", Repo: "acme/app", Started: at},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("starts:\n got %+v\nwant %+v", got, want)
	}
}

// statsRows saves the per agent rows: each agent's numbers and runs on one
// row per day, the accounts' rows apart, and the code host reviews.
func TestStatsRowsMapsAgentRows(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	day := time.Date(2026, 11, 6, 0, 0, 0, 0, time.UTC)
	var hist stats.Histogram
	hist.Add(40 * time.Minute)
	in := stats.Rows{
		Repo: "acme/app", Now: now,
		Days: []stats.Day{{Repo: "acme/app", Date: day, RunCounts: stats.RunCounts{Runs: 9}}},
		Agents: []stats.AgentDay{
			{Repo: "acme/app", Agent: "octo/builder-a", Date: day, TasksTaken: 2, TasksGivenBack: 1, PRs: 3, Merged: 2, ChangesAsked: 1, TimeToMerge: hist, Reviews: 4},
			{Repo: "acme/app", Agent: "octo/builder-a", Account: true, Date: day, PRs: 1, Merged: 1, TimeToMerge: hist},
		},
		AgentRuns: []stats.AgentRunDay{
			{Repo: "acme/app", Agent: "octo/builder-a", Date: day, RunCounts: stats.RunCounts{Runs: 5, RunsIdle: 2, RunsSilent: 1, ReviewerRuns: 1, ReviewerGapSeconds: 59.6}},
			{Repo: "acme/app", Agent: "octo/reviewer", Date: day.AddDate(0, 0, -1), RunCounts: stats.RunCounts{Runs: 1}},
		},
		HostReviews: []stats.HostReviewDay{{Repo: "acme/app", Account: "alice", Date: day, Approved: 3, ChangesAsked: 1}},
	}
	got := statsRows(in)
	if !got.ReplaceFrom.Equal(day.AddDate(0, 0, -1)) {
		t.Errorf("replace from %v, want yesterday %v: a refresh recomputes today and yesterday", got.ReplaceFrom, day.AddDate(0, 0, -1))
	}
	want := []store.StatsDay{
		{Repo: "acme/app", Day: day, Parts: map[string]store.StatsDayPart{}, Runs: 9, ComputedAt: now},
		{Repo: "acme/app", Day: day, Agent: "octo/builder-a", TasksTaken: 2, TasksGivenBack: 1, PRs: 3, Merged: 2, ChangesAsked: 1,
			TimeToMerge: hist, Reviews: 4, Runs: 5, RunsIdle: 2, RunsSilent: 1, ReviewerRuns: 1, ReviewerGapSeconds: 60, ComputedAt: now},
		{Repo: "acme/app", Day: day, Agent: "octo/builder-a", Account: true, PRs: 1, Merged: 1, TimeToMerge: hist, ComputedAt: now},
		{Repo: "acme/app", Day: day.AddDate(0, 0, -1), Agent: "octo/reviewer", Runs: 1, ComputedAt: now},
	}
	if !reflect.DeepEqual(got.Days, want) {
		t.Errorf("days:\n got %+v\nwant %+v", got.Days, want)
	}
	if h := got.HostReviews; len(h) != 1 || h[0] != (store.StatsHostReview{Repo: "acme/app", Day: day, Account: "alice", Approved: 3, ChangesAsked: 1, ComputedAt: now}) {
		t.Errorf("host reviews = %+v", h)
	}
}

// The delete starts on the day stats.Compute cuts its rows from, also when
// the refresh time isn't in UTC: the worker passes time.Now(), in the
// server's own time zone.
func TestStatsRowsReplaceFromMatchesCompute(t *testing.T) {
	t.Parallel()

	cet := time.FixedZone("CET", 3600)
	pst := time.FixedZone("PST", -8*3600)
	for _, now := range []time.Time{
		time.Date(2026, 11, 7, 0, 30, 0, 0, cet), // 23:30 UTC on 6 Nov
		time.Date(2026, 11, 6, 20, 0, 0, 0, pst), // 04:00 UTC on 7 Nov
		time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC),
	} {
		// A task taken at noon UTC on each of five days around now: the
		// first day Compute still sends an agent row for is the day it cuts
		// from.
		var evs []stats.Event
		for d := -3; d <= 1; d++ {
			at := time.Date(now.Year(), now.Month(), now.Day(), 12, 0, 0, 0, time.UTC).AddDate(0, 0, d)
			evs = append(evs, stats.Event{ID: int64(d + 10), Event: events.Event{At: at, Repo: "acme/app", Kind: events.ClaimGranted, Agent: "octo/builder-a", Task: fmt.Sprintf("#%d", d+10)}})
		}
		r := stats.Compute("acme/app", evs, nil, nil, now)
		var want time.Time
		for _, a := range r.Agents {
			if want.IsZero() || a.Date.Before(want) {
				want = a.Date
			}
		}
		if want.IsZero() {
			t.Fatalf("now %v: Compute sent no agent rows", now)
		}
		got := statsRows(r).ReplaceFrom
		if !got.Equal(want) {
			t.Errorf("now %v: replace from %v, want %v (the day Compute cuts from)", now, got, want)
		}
	}
}

// A refresh saves one row for two runs of one agent (two start IDs), the
// account that opened a pull request without Mergepace apart, and the code
// host reviews; old code host reviews go with the other stats rows.
func TestStatsWorkerSavesAgentRows(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	url := testdb.Fresh(t, store.SchemaKey(), func(ctx context.Context, url string) error {
		db, err := store.Open(ctx, url)
		if err == nil {
			db.Close()
		}
		return err
	})
	db, err := store.Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	// A fixed clock: every event in one hour of one UTC day, whatever the
	// time the test runs.
	now := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	at := now.Add(-3 * time.Hour)
	m := func(n int) time.Time { return at.Add(time.Duration(n) * time.Minute) }
	if err := db.AddEvents(ctx, []events.Event{
		{At: m(0), Repo: "acme/app", Kind: events.ClaimGranted, Agent: "octo/builder-a-s-aaaa000001", Task: "#1"},
		{At: m(1), Repo: "acme/app", Kind: events.PROpened, Agent: "octo", PR: 10, Task: "#1", Detail: "agent b1"},
		{At: m(2), Repo: "acme/app", Kind: events.PRMerged, Agent: "octo", PR: 10, Task: "#1", Detail: "agent b1"},
		{At: m(3), Repo: "acme/app", Kind: events.ClaimGranted, Agent: "octo/Builder-A-s-bbbb000002", Task: "#2"},
		{At: m(4), Repo: "acme/app", Kind: events.PROpened, Agent: "octo", PR: 11, Task: "#2", Detail: "agent b2"},
		{At: m(5), Repo: "acme/app", Kind: events.PROpened, Agent: "Octo-Bot", PR: 12, Detail: "agent b3"},
		{At: m(6), Repo: "acme/app", Kind: stats.Review, Agent: "Alice", PR: 10, Detail: "approved aaaaaaaaaaaa"},
		{At: m(7), Repo: "acme/app", Kind: stats.Review, Agent: "alice", PR: 11, Detail: "changes_asked bbbbbbbbbbbb"},
	}, now); err != nil {
		t.Fatal(err)
	}
	w := newStatsWorker(func() *store.DB { return db }, nil, nil, nil, func() {}, slog.Default())
	// The two runs' starts are loaded: a call whose start ID isn't loaded
	// counts nowhere.
	w.Starts = func(context.Context, string, time.Time) ([]stats.StartInfo, error) {
		return []stats.StartInfo{
			{ID: "s-aaaa000001", Repo: "acme/app", Role: stats.RoleBuilder, Task: "#1", Started: m(0)},
			{ID: "s-bbbb000002", Repo: "acme/app", Role: stats.RoleBuilder, Task: "#2", Started: m(3)},
		}, nil
	}
	if err := w.Refresh(ctx, "acme/app", now); err != nil {
		t.Fatal(err)
	}
	// Read back the way the pages do, through web.StatsStore.
	p := &persister{}
	p.conn.Store(db)
	var rd web.StatsStore = usageDB{p}
	days, err := rd.StatsAgentDays(ctx, []string{"acme/app"}, at, now)
	if err != nil {
		t.Fatal(err)
	}
	var agents []string
	for _, d := range days {
		if d.Agent != "" {
			agents = append(agents, fmt.Sprintf("%s acct=%v taken %d prs %d merged %d runs %d", d.Agent, d.Account, d.TasksTaken, d.PRs, d.Merged, d.Runs))
		}
	}
	wantAgents := []string{
		"octo-bot acct=true taken 0 prs 1 merged 0 runs 0",
		"octo/builder-a acct=false taken 2 prs 2 merged 1 runs 2",
	}
	if !reflect.DeepEqual(agents, wantAgents) {
		t.Errorf("agent rows:\n got %q\nwant %q", agents, wantAgents)
	}
	reviews, err := rd.StatsHostReviews(ctx, []string{"ACME/app"}, at, now)
	if err != nil || len(reviews) != 1 || reviews[0].Account != "alice" || reviews[0].Approved != 1 || reviews[0].ChangesAsked != 1 {
		t.Fatalf("host reviews = %+v, %v; want alice 1 approved, 1 changes asked", reviews, err)
	}

	whole, err := rd.StatsDays(ctx, []string{"acme/app"}, at, now)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range whole {
		if d.Agent != "" || d.Account {
			t.Errorf("StatsDays returned a per-agent row: %+v", d)
		}
	}

	// An agent then asks can_merge about the pull request the account
	// opened: the next refresh gives it to the agent, and the account's
	// row from the first refresh goes rather than counting it twice.
	later := now.Add(time.Hour)
	if err := db.AddEvents(ctx, []events.Event{
		{At: m(30), Repo: "acme/app", Kind: events.CanMerge, Agent: "octo/reviewer-x-s-cccc000003", PR: 12, Detail: "not_yet octo"},
	}, later); err != nil {
		t.Fatal(err)
	}
	w.Starts = func(context.Context, string, time.Time) ([]stats.StartInfo, error) {
		return []stats.StartInfo{
			{ID: "s-aaaa000001", Repo: "acme/app", Role: stats.RoleBuilder, Task: "#1", Started: m(0)},
			{ID: "s-bbbb000002", Repo: "acme/app", Role: stats.RoleBuilder, Task: "#2", Started: m(3)},
			{ID: "s-cccc000003", Repo: "acme/app", Role: stats.RoleReviewer, PR: 12, Started: m(29)},
		}, nil
	}
	if err := w.Refresh(ctx, "acme/app", later); err != nil {
		t.Fatal(err)
	}
	if days, err = rd.StatsAgentDays(ctx, []string{"acme/app"}, at, later); err != nil {
		t.Fatal(err)
	}
	agents = nil
	for _, d := range days {
		if d.Agent != "" {
			agents = append(agents, fmt.Sprintf("%s acct=%v prs %d", d.Agent, d.Account, d.PRs))
		}
	}
	if want := []string{"octo/builder-a acct=false prs 2", "octo/reviewer-x acct=false prs 1"}; !reflect.DeepEqual(agents, want) {
		t.Errorf("agent rows after can_merge:\n got %q\nwant %q", agents, want)
	}

	// The rows are kept as long as stats_daily's: 90 days.
	sdb := statsDB{func() *store.DB { return db }}
	if err := sdb.DeleteOld(ctx, now.Add(store.KeepStats)); err != nil {
		t.Fatal(err)
	}
	if reviews, _ := db.StatsHostReviews(ctx, []string{"acme/app"}, at, now); len(reviews) != 1 {
		t.Fatalf("host reviews deleted before their keep time: %+v", reviews)
	}
	if err := sdb.DeleteOld(ctx, now.Add(store.KeepStats+48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if reviews, _ := db.StatsHostReviews(ctx, []string{"acme/app"}, at, now); len(reviews) != 0 {
		t.Fatalf("host reviews kept past their keep time: %+v", reviews)
	}
}

// A refresh on a server ahead of UTC (00:30 CET on 7 Nov, 23:30 UTC on 6
// Nov) recomputes 6 and 7 Nov only, as stats.Compute does: the agent rows
// and code host reviews of 5 Nov, which it doesn't send again, stay.
func TestStatsWorkerKeepsOlderAgentRowsAheadOfUTC(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	url := testdb.Fresh(t, store.SchemaKey(), func(ctx context.Context, url string) error {
		db, err := store.Open(ctx, url)
		if err == nil {
			db.Close()
		}
		return err
	})
	db, err := store.Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	first := time.Date(2026, 11, 5, 12, 0, 0, 0, time.UTC)
	at := first.Add(-2 * time.Hour)
	if err := db.AddEvents(ctx, []events.Event{
		{At: at, Repo: "acme/app", Kind: events.ClaimGranted, Agent: "octo/builder-a-s-aaaa000001", Task: "#1"},
		{At: at.Add(time.Minute), Repo: "acme/app", Kind: events.PROpened, Agent: "Octo-Bot", PR: 12, Detail: "agent b3"},
		{At: at.Add(2 * time.Minute), Repo: "acme/app", Kind: stats.Review, Agent: "alice", PR: 12, Detail: "approved aaaaaaaaaaaa"},
	}, first); err != nil {
		t.Fatal(err)
	}
	w := newStatsWorker(func() *store.DB { return db }, nil, nil, nil, func() {}, slog.Default())
	if err := w.Refresh(ctx, "acme/app", first); err != nil {
		t.Fatal(err)
	}
	read := func() (agents []string, reviews int) {
		t.Helper()
		days, err := db.StatsAgentDays(ctx, []string{"acme/app"}, at, at.Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range days {
			if d.Agent != "" {
				agents = append(agents, fmt.Sprintf("%s acct=%v", d.Agent, d.Account))
			}
		}
		hr, err := db.StatsHostReviews(ctx, []string{"acme/app"}, at, at.Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		return agents, len(hr)
	}
	want := []string{"octo-bot acct=true", "octo/builder-a acct=false"}
	if agents, reviews := read(); !reflect.DeepEqual(agents, want) || reviews != 1 {
		t.Fatalf("after the first refresh: agent rows %q, code host reviews %d; want %q and 1", agents, reviews, want)
	}

	later := time.Date(2026, 11, 7, 0, 30, 0, 0, time.FixedZone("CET", 3600))
	if err := w.Refresh(ctx, "acme/app", later); err != nil {
		t.Fatal(err)
	}
	if agents, reviews := read(); !reflect.DeepEqual(agents, want) || reviews != 1 {
		t.Errorf("5 Nov after a refresh at %v: agent rows %q, code host reviews %d; want %q and 1 (that day isn't recomputed, so nothing may delete it)", later, agents, reviews, want)
	}
}

// Without a database, the per-agent reads say so rather than returning
// nothing, as the other stats reads do.
func TestUsageDBAgentStatsNeedDatabase(t *testing.T) {
	t.Parallel()

	var rd web.StatsStore = usageDB{&persister{}}
	ctx, now := context.Background(), time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	if _, err := rd.StatsAgentDays(ctx, []string{"acme/app"}, now, now); !errors.Is(err, web.ErrNoDatabase) {
		t.Errorf("StatsAgentDays without a database: err = %v, want web.ErrNoDatabase", err)
	}
	if _, err := rd.StatsHostReviews(ctx, []string{"acme/app"}, now, now); !errors.Is(err, web.ErrNoDatabase) {
		t.Errorf("StatsHostReviews without a database: err = %v, want web.ErrNoDatabase", err)
	}
}

// The whole repository's row saves the day's runs like each agent's row does.
func TestStatsRowsSavesWholeRepositoryRuns(t *testing.T) {
	t.Parallel()
	day := time.Date(2026, 11, 6, 0, 0, 0, 0, time.UTC)
	in := stats.Rows{Repo: "acme/app", Now: day.Add(12 * time.Hour), Days: []stats.Day{{
		Repo: "acme/app", Date: day,
		RunCounts: stats.RunCounts{Runs: 5, RunsIdle: 2, RunsSilent: 1, ReviewerRuns: 3, ReviewerGapSeconds: 600.4},
	}}}
	got := statsRows(in)
	if len(got.Days) != 1 {
		t.Fatalf("days = %d, want 1", len(got.Days))
	}
	d := got.Days[0]
	if d.Runs != 5 || d.RunsIdle != 2 || d.RunsSilent != 1 || d.ReviewerRuns != 3 || d.ReviewerGapSeconds != 600 {
		t.Errorf("whole repository row runs = %+v, want 5/2/1 runs, 3 reviewer runs, gap 600", d)
	}
}

// The stats worker ends runs in production (#313): statsUsageDB turns the
// reservations of a run that never called in into released rows, in the
// budgets of the repository's chain, and without the budgets' settings it
// ends nothing.
func TestStatsUsageDBEndsRunsWithTheRepositorysBudgets(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	url := testdb.Fresh(t, store.SchemaKey(), func(ctx context.Context, url string) error {
		db, err := store.Open(ctx, url)
		if err == nil {
			db.Close()
		}
		return err
	})
	db, err := store.Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	now := time.Now().UTC().Truncate(time.Second)
	level := store.BudgetLevel{Kind: store.BudgetRepo, Key: "acme/app"}
	chain := store.ReserveChain{Repo: "acme/app", Now: now, Budgets: []store.ReserveBudget{{Level: level,
		Budget: mpusage.ChainBudget{Level: "acme/app", Own: true, Budget: settings.Budget{Amount: 1000, Window: settings.WindowRolling, Hours: 5}}}}}
	start := launcher.Start{ID: "s-aaaa000001", Repo: "acme/app", LauncherID: "l-000000000001", Role: launcher.RoleBuilder, Rule: "new_work", At: now, Result: launcher.ResultSent}
	if got, err := db.AddStartReserved(ctx, start, chain, store.ReserveItem{Kind: mpusage.ReserveTask, Tier: "standard", HighEnd: 300, Task: "#7"}); err != nil || got.Held {
		t.Fatalf("reserve: %+v, %v", got, err)
	}
	counted := func() int64 {
		t.Helper()
		states, err := db.BudgetStates(ctx, chain)
		if err != nil || len(states) != 1 {
			t.Fatalf("states: %+v, %v", states, err)
		}
		return states[0].Counted
	}
	if n := counted(); n != 300 {
		t.Fatalf("counted %d after the reservation, want 300", n)
	}
	ends := []stats.RunEnd{{StartID: "s-aaaa000001", NeverCalled: true}}

	// Without the settings that say which budgets there are, nothing ends.
	failing := statsUsageDB{statsDB: statsDB{func() *store.DB { return db }},
		count: func(context.Context, string) (*store.BudgetCount, error) {
			return nil, errors.New("settings are not available")
		}}
	if err := failing.EndRuns(ctx, "acme/app", ends, now); err == nil {
		t.Fatal("runs ended with no budget settings")
	}
	if n := counted(); n != 300 {
		t.Fatalf("counted %d after a failed end, want the reservation kept: 300", n)
	}
	if err := (statsUsageDB{statsDB: statsDB{func() *store.DB { return db }}}).EndRuns(ctx, "acme/app", ends, now); err != nil || counted() != 300 {
		t.Fatalf("with no way to read the budgets: %v, counted %d; want nothing ended", err, counted())
	}

	// A run that never called in only has its setup assumed: its task
	// reservation is released.
	ok := statsUsageDB{statsDB: statsDB{func() *store.DB { return db }},
		count: func(context.Context, string) (*store.BudgetCount, error) {
			return &store.BudgetCount{Levels: []store.BudgetLevel{level}}, nil
		}}
	if err := ok.EndRuns(ctx, "acme/app", ends, now); err != nil {
		t.Fatal(err)
	}
	if n := counted(); n != 0 {
		t.Fatalf("counted %d after the run ended, want its task reservation released: 0", n)
	}
}

// #3316: the stats worker reads every start of its window, not only the
// newest 1,000 the pages' short lists get: with 1,500 starts in the last
// day, both of its reads (the runs and the usage) hold all 1,500, and the
// refresh writes a usage run for each.
func TestStatsWorkerReadsEveryStartOfItsWindow(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	url := testdb.Fresh(t, store.SchemaKey(), func(ctx context.Context, url string) error {
		db, err := store.Open(ctx, url)
		if err == nil {
			db.Close()
		}
		return err
	})
	db, err := store.Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	now := time.Now().UTC().Truncate(time.Second)
	const n = 1500
	// One statement rather than 1,500 AddStart calls, so the test stays
	// fast: a builder start every 40 seconds, the oldest 1,500*40 s
	// (about 17 hours) ago, each called in a minute later.
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, `INSERT INTO launcher_starts (repo, id, launcher_id, role, rule, reason, task, pr, head, review_id, at, called_in, result)
		SELECT 'acme/app', 's-' || lpad(i::text, 10, '0'), 'l-000000000001', 'builder', 'new_work', '', '', 0, '', '',
			$1::timestamptz - i * interval '40 seconds', $1::timestamptz - i * interval '40 seconds' + interval '1 minute', 'sent'
		FROM generate_series(1, $2::int) AS i`, now, n); err != nil {
		t.Fatal(err)
	}
	if recent, err := db.RecentStarts(ctx, "acme/app", now.Add(-51*time.Hour)); err != nil || len(recent) != 1000 {
		t.Fatalf("RecentStarts: %d starts, %v; want the pages' 1,000 unchanged", len(recent), err)
	}
	since := now.Add(-51 * time.Hour)
	starts, err := statsDB{func() *store.DB { return db }}.Starts(ctx, "acme/app", since)
	if err != nil || len(starts) != n {
		t.Fatalf("the runs' starts: %d, %v; want %d", len(starts), err, n)
	}
	in, err := (statsUsageDB{statsDB: statsDB{func() *store.DB { return db }}}).UsageInputs(ctx, "acme/app", since)
	if err != nil || len(in.Starts) != n {
		t.Fatalf("the usage's starts: %d, %v; want %d", len(in.Starts), err, n)
	}
	oldest := "s-" + fmt.Sprintf("%010d", n)
	found := false
	for _, s := range in.Starts {
		found = found || s.ID == oldest
	}
	if !found {
		t.Errorf("the oldest start %s is missing from the usage's starts", oldest)
	}
	w := newStatsWorker(func() *store.DB { return db }, nil, nil, nil, func() {}, slog.Default())
	if err := w.Refresh(ctx, "acme/app", now); err != nil {
		t.Fatal(err)
	}
	runs, err := db.UsageRuns(ctx, []string{"acme/app"}, now.Add(-72*time.Hour), now.Add(time.Hour))
	if err != nil || len(runs) != n {
		t.Fatalf("usage runs: %d, %v; want one for each of the %d starts", len(runs), err, n)
	}
}

// The stats worker's database reads the project's and the organization's
// task rounds, each with its repository, and the estimates it saves from
// them, groups 4 and 5, are read back for the router.
func TestStatsUsageDBGroupSamples(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	url := testdb.Fresh(t, store.SchemaKey(), func(ctx context.Context, url string) error {
		db, err := store.Open(ctx, url)
		if err == nil {
			db.Close()
		}
		return err
	})
	db, err := store.Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	who := store.Who{ID: "1001", Login: "alice"}
	p, err := db.MakeProject(ctx, "github.com", "100", "acme", "Mobile", who)
	if err != nil {
		t.Fatal(err)
	}
	for i, name := range []string{"acme/app", "acme/lib"} {
		repo := store.Repository{Host: "github.com", OwnerID: "100", RepoID: fmt.Sprint(200 + i), OwnerLogin: "acme", Name: name}
		if err := db.AddRepo(ctx, p.ID, repo, who); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	u, secs := 100.0, int64(60)
	for _, repo := range []string{"acme/app", "acme/lib", "acme/web", "other/app"} {
		var tasks []store.UsageTask
		for i := range 2 {
			tasks = append(tasks, store.UsageTask{Task: fmt.Sprintf("#%d", i+1), Round: 1, Taken: now.Add(-time.Duration(i+1) * time.Hour),
				Usage: &u, Seconds: &secs, Tier: "strong", ComputedAt: now})
		}
		if err := db.ReplaceUsageRollups(ctx, repo, now.AddDate(0, 0, -2), now, store.UsageRollups{Tasks: tasks}); err != nil {
			t.Fatal(err)
		}
	}
	s := statsUsageDB{statsDB: statsDB{func() *store.DB { return db }}}
	project, org, err := s.GroupSamples(ctx, "acme/app", now.Add(-stats.EstimateWindow))
	if err != nil {
		t.Fatal(err)
	}
	repos := func(list []stats.TaskSample) map[string]int {
		out := map[string]int{}
		for _, x := range list {
			if !x.Merged || x.Usage == nil {
				t.Errorf("%s %s: merged %v, usage %v", x.Repo, x.Task, x.Merged, x.Usage)
			}
			out[x.Repo]++
		}
		return out
	}
	if got, want := repos(project), map[string]int{"acme/app": 2, "acme/lib": 2}; !reflect.DeepEqual(got, want) {
		t.Errorf("project: %v, want %v", got, want)
	}
	if got, want := repos(org), map[string]int{"acme/app": 2, "acme/lib": 2, "acme/web": 2}; !reflect.DeepEqual(got, want) {
		t.Errorf("organization: %v, want %v", got, want)
	}
	// 4 tasks in the project, 6 in the organization: a group-5 row only.
	rows := stats.GroupEstimates("acme/app", project, org, now)
	if err := s.SaveEstimates(ctx, "acme/app", rows, now); err != nil {
		t.Fatal(err)
	}
	got, err := routerEstimates(func() *store.DB { return db })(ctx, "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Group != stats.EstimateByOrg || got[0].Tier != "strong" || got[0].Estimate.Samples != 6 || got[0].Estimate.Median != 100 {
		t.Fatalf("estimates read back: %+v, want one group-5 row of 6 samples", got)
	}
}

// A repository with more events in the last 30 days than one read returns
// still gets its usage: the wider events (for the reviews later wrong) are
// the newest that fit. Before, that read failed and no usage row was saved,
// so the Report said no agent reports its usage.
func TestStatsWorkerSavesUsageOfABusyRepository(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	url := testdb.Fresh(t, store.SchemaKey(), func(ctx context.Context, url string) error {
		db, err := store.Open(ctx, url)
		if err == nil {
			db.Close()
		}
		return err
	})
	db, err := store.Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	now := time.Now().UTC().Truncate(time.Second)
	read := int64(70)
	if err := db.AddStart(ctx, launcher.Start{ID: "s-aaaa000001", Repo: "acme/app", LauncherID: "l-000000000001", Role: launcher.RoleBuilder, Rule: "new_work",
		At: now.Add(-2 * time.Hour), CalledIn: now.Add(-119 * time.Minute), Result: launcher.ResultSent}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.AddUsageReport(ctx, mpusage.Report{Repo: "acme/app", ReportID: "r1", StartID: "s-aaaa000001", Kind: "final", Role: "builder", Tokens: mpusage.Tokens{Read: &read}},
		store.UsageMeta{ReceivedAt: now.Add(-time.Minute), Login: "octo"}); err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, `INSERT INTO events (at, repo, kind) SELECT $1::timestamptz, 'acme/app', 'ci_passed' FROM generate_series(1, $2::int)`,
		now.Add(-10*24*time.Hour), store.MaxStatsRows+1); err != nil {
		t.Fatal(err)
	}

	w := newStatsWorker(func() *store.DB { return db }, nil, nil, nil, func() {}, slog.Default())
	if err := w.Refresh(ctx, "acme/app", now); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	days, err := db.UsageDays(ctx, []string{"acme/app"}, now.Add(-72*time.Hour), now.Add(time.Hour))
	reported, tokens := 0, 0.0
	for _, d := range days {
		reported += d.RunsReported
		if d.Usage != nil {
			tokens += *d.Usage
		}
	}
	if err != nil || reported != 1 || tokens != 70 {
		t.Fatalf("usage days: %+v, %v; want the one run that reported 70", days, err)
	}
}
