package store

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/settings"
)

func TestDeleteOldStats(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	keep, gone := now.Add(-KeepStats+24*time.Hour), now.Add(-KeepStats-24*time.Hour)
	runKeep, runGone := now.Add(-KeepStatsRuns+24*time.Hour), now.Add(-KeepStatsRuns-24*time.Hour)
	day := func(t time.Time) string { return t.Format("2006-01-02") }
	inserts := []struct {
		sql  string
		args []any
	}{
		// Pull requests and tasks: by when they ended; open ones stay.
		{`INSERT INTO stats_pulls (repo, pr, opened, ended, outcome, computed_at) VALUES ('acme/app', 1, $1, $2, 'merged', $3), ('acme/app', 2, $1, $4, 'merged', $3), ('acme/app', 3, $1, NULL, 'open', $3)`,
			[]any{gone.Add(-time.Hour), keep, now, gone}},
		{`INSERT INTO stats_tasks (repo, task, round, seen, ended, outcome, computed_at) VALUES ('acme/app', '#1', 1, $1, $2, 'pr', $3), ('acme/app', '#2', 1, $1, $4, 'pr', $3), ('acme/app', '#3', 1, $1, NULL, 'open', $3)`,
			[]any{gone.Add(-time.Hour), keep, now, gone}},
		// Days.
		{`INSERT INTO stats_daily (repo, day, agent, computed_at) VALUES ('acme/app', $1, '', $3), ('acme/app', $2, '', $3), ('acme/app', $1, 'b1', $3)`,
			[]any{day(keep), day(gone), now}},
		{`INSERT INTO stats_files (repo, day, path) VALUES ('acme/app', $1, 'go.sum'), ('acme/app', $2, 'go.sum')`, []any{day(keep), day(gone)}},
		{`INSERT INTO stats_blockers (repo, day, blocker) VALUES ('acme/app', $1, '#4'), ('acme/app', $2, '#4')`, []any{day(keep), day(gone)}},
		// Breaks: by when main passed again, or when it started failing.
		{`INSERT INTO stats_breaks (repo, pr, failing_from, failing_to) VALUES ('acme/app', 1, $3, $1), ('acme/app', 2, $3, $2), ('acme/app', 3, $1, NULL), ('acme/app', 4, $2, NULL)`,
			[]any{keep, gone, gone.Add(-time.Hour)}},
		// Runs: 30 days, by when they ended or started.
		{`INSERT INTO stats_runs (repo, run, started, ended, computed_at) VALUES ('acme/app', 'a', $3, $1, $5), ('acme/app', 'b', $3, $2, $5), ('acme/app', 'c', $1, NULL, $5), ('acme/app', 'd', $4, NULL, $5)`,
			[]any{runKeep, runGone, runGone.Add(-time.Hour), runGone, now}},
	}
	for _, in := range inserts {
		if _, err := db.pool.Exec(ctx, in.sql, in.args...); err != nil {
			t.Fatalf("%s: %v", in.sql, err)
		}
	}
	n, err := db.DeleteOldStats(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	if n != 9 {
		t.Errorf("%d rows deleted, want 9", n)
	}
	for table, want := range map[string]string{
		"stats_pulls": "1,3", "stats_tasks": "#1,#3", "stats_daily": day(keep) + "/," + day(keep) + "/b1",
		"stats_files": day(keep), "stats_blockers": day(keep), "stats_breaks": "1,3", "stats_runs": "a,c",
	} {
		col := map[string]string{"stats_pulls": "pr::text", "stats_tasks": "task", "stats_daily": "day::text || '/' || agent",
			"stats_files": "day::text", "stats_blockers": "day::text", "stats_breaks": "pr::text", "stats_runs": "run"}[table]
		var got string
		if err := db.pool.QueryRow(ctx, "SELECT coalesce(string_agg("+col+", ',' ORDER BY "+col+"), '') FROM "+table).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("%s kept %q, want %q", table, got, want)
		}
	}
	// Nothing left to delete.
	if n, err := db.DeleteOldStats(ctx, now); err != nil || n != 0 {
		t.Errorf("second run: %d, %v", n, err)
	}
}

func TestReplaysKeepNewestPerRepo(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC()
	var list []Replay
	for i := 0; i < 5; i++ {
		rep, _ := json.Marshal(map[string]any{"repo": "acme/app", "n": i})
		list = append(list, Replay{ID: fmt.Sprint("r", i), Repo: "acme/app", Days: 7, Started: now.Add(time.Duration(i) * time.Minute), Report: rep})
	}
	list = append(list, Replay{ID: "fail", Repo: "Other/X", Days: 7, Started: now, Error: "not found"})
	if err := db.SaveReplays(ctx, list, 3); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveReplays(ctx, list[:1], 3); err != nil { // saving again is harmless
		t.Fatal(err)
	}
	got, err := db.LoadReplays(ctx, 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 4 || got[0].ID != "r4" {
		t.Fatalf("got %d replays, first %v; want 4 newest-first", len(got), got)
	}
	for _, r := range got {
		if r.ID == "fail" && (r.Error != "not found" || r.Report != nil) {
			t.Fatalf("failed replay: %+v", r)
		}
	}
}

func TestSettingsRoundTrip(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	list := []settings.Settings{
		{Repo: "Acme/App", Label: "ready", MinAgents: 1, MaxAgents: 3, TargetMergeHours: 1.5, ClaimMinutes: 45, Instructions: "Do {task}.", UpdatedBy: "octo", UpdatedAt: now},
		{Repo: "acme/web", Label: "agent-ready", MinAgents: 2, MaxAgents: 2, TargetMergeHours: 2, ClaimMinutes: 120, UpdatedAt: now},
	}
	if err := db.SaveSettings(ctx, list); err != nil {
		t.Fatal(err)
	}
	got, _, err := db.LoadSettings(ctx)
	if err != nil || len(got) != 2 {
		t.Fatalf("load: %v %v", got, err)
	}
	if g := got[0]; g.Repo != "Acme/App" || g.Instructions != "Do {task}." || g.TargetMergeHours != 1.5 || !g.UpdatedAt.Equal(now) {
		t.Fatalf("first: %+v", g)
	}
	// Saving again replaces everything.
	if err := db.SaveSettings(ctx, list[1:]); err != nil {
		t.Fatal(err)
	}
	if got, _, _ = db.LoadSettings(ctx); len(got) != 1 || got[0].Repo != "acme/web" {
		t.Fatalf("after replace: %+v", got)
	}
	// A row that can't be read is skipped and named; the rest still load.
	if _, err := db.pool.Exec(ctx, `INSERT INTO repo_settings (repo, settings, updated_at) VALUES ('acme/bad', '{"min_agents":"x"}', now())`); err != nil {
		t.Fatal(err)
	}
	got, bad, err := db.LoadSettings(ctx)
	if err != nil || len(got) != 1 || len(bad) != 1 || bad[0] != "acme/bad" {
		t.Fatalf("with a bad row: %+v %v %v", got, bad, err)
	}
}

func TestEvents(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	list := []events.Event{
		{At: now.Add(-KeepEvents - time.Hour), Repo: "acme/app", Kind: events.PROpened, PR: 1},
		{At: now.Add(-time.Minute), Repo: "acme/app", Kind: events.ClaimGranted, Agent: "octo/b1", Task: "#5"},
		{At: now, Repo: "acme/app", Kind: events.PRMerged, PR: 7, Detail: "claude/x"},
		{At: now.Add(-2 * time.Minute), Repo: "acme/app", Kind: events.LauncherBroken, Launcher: "l-1a", Detail: "l-1a (webhook builder, h): why"},
	}
	if err := db.AddEvents(ctx, list, now); err != nil {
		t.Fatal(err)
	}
	got, err := db.RecentEvents(ctx, 10, 100, now)
	if err != nil || len(got) != 3 || got[0].Kind != events.PRMerged || got[1].Agent != "octo/b1" || !got[0].At.Equal(now) {
		t.Fatalf("events: %+v %v", got, err)
	}
	// A launcher's event keeps its launcher across a restart (#2041); the
	// others have none.
	if got[2].Launcher != "l-1a" || got[0].Launcher != "" || got[1].Launcher != "" {
		t.Fatalf("launchers read back: %+v", got)
	}
	if one, err := db.Events().Recent(ctx, "acme/app", 10, now); err != nil || len(one) != 3 || one[2].Launcher != "l-1a" {
		t.Fatalf("one repository's events: %+v %v", one, err)
	}
	// Writing deletes nothing (every copy writes every few seconds); the
	// hourly prune deletes the events past KeepEvents.
	count := func() int {
		var n int
		if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM events`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := count(); n != 4 {
		t.Fatalf("AddEvents deleted old events: %d rows", n)
	}
	if n, err := db.DeleteOldEvents(ctx, now, KeepEvents); err != nil || n != 1 {
		t.Fatalf("DeleteOldEvents: %d %v", n, err)
	}
	if n := count(); n != 3 {
		t.Fatalf("after the prune: %d rows", n)
	}
}

// Rows exactly at each keep limit stay; only older ones go.
func TestDeleteOldStatsKeepsRowsAtTheLimit(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	at := now.Add(-KeepStats) // exactly 90 days ago
	cut := time.Date(at.Year(), at.Month(), at.Day(), 0, 0, 0, 0, time.UTC).Format("2006-01-02")
	runAt := now.Add(-KeepStatsRuns)
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO stats_pulls (repo, pr, opened, ended, outcome, computed_at) VALUES ('acme/app', 1, $1, $1, 'merged', $2)`, []any{at, now}},
		{`INSERT INTO stats_tasks (repo, task, round, seen, ended, outcome, computed_at) VALUES ('acme/app', '#1', 1, $1, $1, 'pr', $2)`, []any{at, now}},
		{`INSERT INTO stats_daily (repo, day, agent, computed_at) VALUES ('acme/app', $1, '', $2)`, []any{cut, now}},
		{`INSERT INTO stats_files (repo, day, path) VALUES ('acme/app', $1, 'go.sum')`, []any{cut}},
		{`INSERT INTO stats_blockers (repo, day, blocker) VALUES ('acme/app', $1, '#4')`, []any{cut}},
		{`INSERT INTO stats_breaks (repo, pr, failing_from, failing_to) VALUES ('acme/app', 1, $1, $1)`, []any{at}},
		{`INSERT INTO stats_runs (repo, run, started, ended, computed_at) VALUES ('acme/app', 'a', $1, $1, $2)`, []any{runAt, now}},
	} {
		if _, err := db.pool.Exec(ctx, q.sql, q.args...); err != nil {
			t.Fatalf("%s: %v", q.sql, err)
		}
	}
	if n, err := db.DeleteOldStats(ctx, now); err != nil || n != 0 {
		t.Fatalf("deleted %d rows (%v); rows exactly at a limit must stay", n, err)
	}
}

// Many stats-only events never crowd the page events out of RecentEvents.
func TestRecentEventsLeavesOutStatsOnly(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	list := []events.Event{{At: now.Add(-time.Hour), Repo: "acme/app", Kind: events.PRMerged, PR: 7}}
	for i := 0; i < 50; i++ {
		list = append(list, events.Event{At: now.Add(-time.Duration(i) * time.Second), Repo: "acme/app", Kind: events.TestRun, PR: 7, Detail: "ci success 1"})
	}
	if err := db.AddEvents(ctx, list, now); err != nil {
		t.Fatal(err)
	}
	got, err := db.RecentEvents(ctx, 5, 100, now)
	if err != nil || len(got) != 1 || got[0].Kind != events.PRMerged {
		t.Fatalf("events: %+v %v", got, err)
	}
}

// KeptLongerEvents reads review hand-outs and verdicts back even when many
// busy events (CI per check run) came after them, per repository, from the
// last day only.
func TestKeptLongerEvents(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	list := []events.Event{
		{At: now.Add(-25 * time.Hour), Repo: "acme/app", Kind: events.ReviewHandedOut, PR: 1, Detail: "old s-1"},
		{At: now.Add(-time.Hour), Repo: "acme/app", Kind: events.ReviewHandedOut, PR: 8, Detail: "bbb111 s-2"},
		{At: now.Add(-50 * time.Minute), Repo: "acme/app", Kind: events.Review, PR: 8, Detail: "approved bbb111"},
		{At: now.Add(-40 * time.Minute), Repo: "acme/other", Kind: events.Approved, PR: 3, Detail: "ccc"},
	}
	for i := 0; i < 50; i++ {
		list = append(list, events.Event{At: now.Add(-time.Duration(i) * time.Second), Repo: "acme/app", Kind: events.CIPassed, PR: 8})
	}
	if err := db.AddEvents(ctx, list, now); err != nil {
		t.Fatal(err)
	}
	if got, err := db.RecentEvents(ctx, 5, 100, now); err != nil || len(got) != 6 {
		t.Fatalf("test setup: recent %d %v", len(got), err)
	}
	got, err := db.KeptLongerEvents(ctx, 5, 100, now)
	if err != nil || len(got) != 3 || got[0].Kind != events.Approved || got[1].Kind != events.Review || got[2].Detail != "bbb111 s-2" {
		t.Fatalf("kept longer: %+v %v", got, err)
	}
}

// #884: many hand-outs and verdicts in a day don't push a CI hold that
// began hours ago out of the read: each CI hold kind has its own cap, and
// the total keeps them first.
func TestKeptLongerEventsKeepsTheCIHold(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	list := []events.Event{
		{At: now.Add(-5 * time.Hour), Repo: "acme/app", Kind: events.CIHoldStarted, Detail: now.Add(-5 * time.Hour).Format(time.RFC3339)},
		{At: now.Add(-6 * time.Hour), Repo: "acme/app", Kind: events.CIFixed},
	}
	for i := 0; i < 20; i++ {
		list = append(list, events.Event{At: now.Add(-time.Duration(i) * time.Minute), Repo: "acme/app", Kind: events.ReviewHandedOut, PR: i + 1, Detail: "abc s-1"})
	}
	if err := db.AddEvents(ctx, list, now); err != nil {
		t.Fatal(err)
	}
	has := func(got []events.Event, kind string) bool {
		for _, e := range got {
			if e.Kind == kind {
				return true
			}
		}
		return false
	}
	got, err := db.KeptLongerEvents(ctx, 5, 100, now)
	if err != nil || len(got) != 7 || !has(got, events.CIHoldStarted) || !has(got, events.CIFixed) {
		t.Fatalf("per-repository cap: %+v %v", got, err)
	}
	for i := 1; i < len(got); i++ {
		if got[i].At.After(got[i-1].At) {
			t.Fatalf("not newest first: %+v", got)
		}
	}
	got, err = db.KeptLongerEvents(ctx, 50, 4, now)
	if err != nil || len(got) != 4 || !has(got, events.CIHoldStarted) || !has(got, events.CIFixed) {
		t.Fatalf("total cap: %+v %v", got, err)
	}
}

// Two repositories with the same settings: each row with an ID keeps its
// own, matched by name first; the same body under another name is only
// the fallback for a rename.
func TestSaveSettingsMatchesByNameFirst(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	a, b := repoSettings("acme/a", 4, now), repoSettings("acme/b", 4, now) // identical bodies
	if err := db.SaveSettings(ctx, []settings.Settings{a, b}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.FillRepoIDs(ctx, "github.com", codeHost(map[string]string{"acme/a": "1", "acme/b": "2"})); err != nil {
		t.Fatal(err)
	}
	// Memory hasn't seen the IDs yet: both saved again without them.
	if err := db.SaveSettings(ctx, []settings.Settings{a, b}); err != nil {
		t.Fatal(err)
	}
	sets, bad, err := db.LoadSettings(ctx)
	if err != nil || len(bad) > 0 {
		t.Fatalf("load: %v, bad %v", err, bad)
	}
	got := map[string]string{}
	for _, st := range sets {
		got[st.Repo] = st.Host + " " + st.RepoID
	}
	if got["acme/a"] != "github.com 1" || got["acme/b"] != "github.com 2" {
		t.Fatalf("IDs after saving again: %v; want each name to keep its own", got)
	}
}

// #1284: PutSettings marks the row an older name holds with the same ID as
// gone in its settings too, so it reads as gone, not as unreadable with
// two IDs; a row marked gone in its column only (before that) reads as
// gone too.
func TestPutSettingsMarksOldNameGoneReadably(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	st := settings.Settings{Repo: "acme/old", Label: "ready", MinAgents: 1, MaxAgents: 3, TargetMergeHours: 1, ClaimMinutes: 45, UpdatedAt: time.Now().UTC(), Host: "github.com", RepoID: "42"}
	if _, err := db.PutSettings(ctx, st, 0); err != nil {
		t.Fatal(err)
	}
	st.Repo = "acme/new"
	if _, err := db.PutSettings(ctx, st, 0); err != nil {
		t.Fatal(err)
	}
	row, ok, err := db.SettingsRow(ctx, "acme/old")
	if err != nil || !ok || row.Unreadable || row.Settings.RepoID != settings.RepoIDGone {
		t.Fatalf("old name: %+v %v %v", row, ok, err)
	}
	// Marked gone in the column only, as PutSettings did before #1284.
	if _, err := db.pool.Exec(ctx, `UPDATE repo_settings SET settings = settings || '{"repo_id":"42"}' WHERE repo = 'acme/old'`); err != nil {
		t.Fatal(err)
	}
	row, ok, err = db.SettingsRow(ctx, "acme/old")
	if err != nil || !ok || row.Unreadable || row.Settings.RepoID != settings.RepoIDGone {
		t.Fatalf("gone in the column only: %+v %v %v", row, ok, err)
	}
	rows, _, bad, err := db.LoadSettingsRows(ctx)
	if err != nil || len(bad) != 0 || rows["acme/old"].Settings.RepoID != settings.RepoIDGone || rows["acme/new"].Settings.RepoID != "42" {
		t.Fatalf("rows: %+v bad %v %v", rows, bad, err)
	}
	// #1287: LoadSettings (fillIDs) reads the rows the same way.
	list, bad, err := db.LoadSettings(ctx)
	if err != nil || len(bad) != 0 || len(list) != 2 || list[0].Repo != "acme/new" || list[0].RepoID != "42" ||
		list[1].Repo != "acme/old" || list[1].RepoID != settings.RepoIDGone {
		t.Fatalf("LoadSettings: %+v bad %v %v", list, bad, err)
	}
}

// #1284: a row with a field this version doesn't know (saved by a newer
// version) is unreadable, so this copy never writes over it and drops
// the field; the other rows still read.
func TestSettingsRowUnknownFieldUnreadable(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	st := settings.Settings{Repo: "acme/app", Label: "ready", MinAgents: 1, MaxAgents: 3, TargetMergeHours: 1, ClaimMinutes: 45, UpdatedAt: time.Now().UTC()}
	for _, repo := range []string{"acme/app", "acme/newer"} {
		st.Repo = repo
		if _, err := db.PutSettings(ctx, st, 0); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.pool.Exec(ctx, `UPDATE repo_settings SET settings = settings || '{"from_the_future":true}' WHERE repo = 'acme/newer'`); err != nil {
		t.Fatal(err)
	}
	row, ok, err := db.SettingsRow(ctx, "acme/newer")
	if err != nil || ok || !row.Unreadable || row.Version == 0 {
		t.Fatalf("newer row: %+v %v %v", row, ok, err)
	}
	rows, _, bad, err := db.LoadSettingsRows(ctx)
	if err != nil || len(bad) != 1 || bad[0] != "acme/newer" || len(rows) != 1 {
		t.Fatalf("rows: %+v bad %v %v", rows, bad, err)
	}
	// #1287: LoadSettings (fillIDs) reads the rows the same way.
	list, bad, err := db.LoadSettings(ctx)
	if err != nil || len(bad) != 1 || bad[0] != "acme/newer" || len(list) != 1 || list[0].Repo != "acme/app" {
		t.Fatalf("LoadSettings: %+v bad %v %v", list, bad, err)
	}
}

// #220: a hand-off's pull request opened event is read back for
// events.KeepHandoffFor, not only the last day, so after a restart a
// builder may still own Mergepace's own older pull requests. Older ones
// stay out.
func TestKeptLongerEventsKeepsHandoffs(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	list := []events.Event{
		{At: now.Add(-3 * 24 * time.Hour), Repo: "acme/app", Kind: events.HandoffPROpened, PR: 7, Detail: "feat/7-x"},
		{At: now.Add(-events.KeepHandoffFor - time.Hour), Repo: "acme/app", Kind: events.HandoffPROpened, PR: 2, Detail: "feat/2-old"},
		{At: now.Add(-3 * 24 * time.Hour), Repo: "acme/app", Kind: events.Review, PR: 7, Detail: "old review"},
	}
	if err := db.AddEvents(ctx, list, now); err != nil {
		t.Fatal(err)
	}
	for name, read := range map[string]func() ([]events.Event, error){
		"at start": func() ([]events.Event, error) { return db.KeptLongerEvents(ctx, 50, 100, now) },
		"per repo": func() ([]events.Event, error) { return db.Events().KeptLonger(ctx, "Acme/App", now) },
	} {
		got, err := read()
		if err != nil || len(got) != 1 || got[0].Kind != events.HandoffPROpened || got[0].PR != 7 {
			t.Errorf("%s: %+v %v, want only #7's hand-off", name, got, err)
		}
	}
}
