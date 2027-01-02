package store

import (
	"context"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/weakspot"
	"github.com/mergepace/mergepace/internal/workspaces"
)

var weakDay = time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)

func weakExec(t *testing.T, db *DB, sql string, args ...any) {
	t.Helper()
	if _, err := db.pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func weakEvents(t *testing.T, db *DB, list ...events.Event) {
	t.Helper()
	if err := db.AddEvents(context.Background(), list, weakDay.AddDate(0, 0, 1)); err != nil {
		t.Fatal(err)
	}
}

func TestWeakFacts(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	const repo = "Octo/App"
	at := func(h int) time.Time { return weakDay.Add(time.Duration(h) * time.Hour) }
	ev := func(h int, kind, detail string, pr int) events.Event {
		return events.Event{Repo: repo, Kind: kind, Detail: detail, PR: pr, At: at(h)}
	}
	weakEvents(t, db,
		ev(1, events.WatchdogHealed, "idle_team", 0), ev(2, events.WatchdogHealed, "idle_team", 0),
		ev(3, events.StartEmpty, events.StartEmptyDetailFor("-", "-", nil, "new_work", "pace_reached"), 0),
		ev(25, events.WatchdogHealed, "idle_team", 0), // the next day
		// #7 could merge for 2 hours before a person did it; #8 for a minute; #9 Mergepace merged.
		ev(-100, events.ModeChanged, "hand_out_work full", 0),
		ev(4, events.StuckSeen, events.StuckSeenDetail("abc", events.StuckAllowed, true), 7),
		ev(6, events.MergeRecorded, events.MergeDetail(events.Merge{Head: "abcdef1", By: "person"}), 7),
		ev(6, events.PRMerged, "agent b", 7),
		ev(6, events.MergeRecorded, events.MergeDetail(events.Merge{Head: "abcdef2", By: "person"}), 8),
		ev(6, events.PRMerged, "person b", 8),
		ev(6, events.MergeRecorded, events.MergeDetail(events.Merge{Head: "abcdef3", By: "mergepace"}), 9),
		// #7 is sent back for the 3rd time this day.
		ev(-20, events.Review, "changes_asked a", 7), ev(1, events.Review, "changes_asked b", 7), ev(2, events.Review, "changes_asked c", 7),
		// A stop a person ended 7 days ago; main went red after another.
		ev(-7*24+2, events.MergeResumed, "", 0), ev(-7*24+3, events.MergeResumed, "", 0), ev(5, events.MergeResumed, "", 0),
		ev(-3*24+1, events.OnboardingStep, events.OnboardingCode, 0),
	)
	pull := `INSERT INTO stats_pulls (repo, pr, task, agent, opened, ended, outcome, computed_at) VALUES ('Octo/App', $1, $2, 'b', $3, $4, $5, now())`
	weakExec(t, db, pull, 7, "#1", at(1), at(6), "merged")
	weakExec(t, db, pull, 8, "#1", at(3), nil, "open")
	start := `INSERT INTO launcher_starts (repo, id, launcher_id, role, at, called_in, result) VALUES ('Octo/App', $1, 'l', 'builder', $2, $3, 'sent')`
	weakExec(t, db, start, "s-1", at(1), at(1))
	weakExec(t, db, start, "s-2", at(2), nil)

	f, err := db.WeakFacts(ctx, repo, at(12))
	if err != nil {
		t.Fatal(err)
	}
	if f.Healed["idle_team"] != 2 || f.Empty["pace_reached"] != 1 || f.Starts != 2 || f.Silent != 1 {
		t.Errorf("starts: %+v", f)
	}
	if f.Merges != 3 || f.ByHand != 1 || f.ByHandWaited != 2*time.Hour || f.Resumed != 1 {
		t.Errorf("merges: %+v", f)
	}
	if f.Opened != 2 || f.Twice != 1 || f.Reviewed != 1 || f.ManyRounds != 1 {
		t.Errorf("pull requests: %+v", f)
	}
	if f.Stops != 2 || f.Needless != 2 {
		t.Errorf("stops: %d, needless %d", f.Stops, f.Needless)
	}
	if !maps.Equal(f.StoppedAt, map[string]weakspot.Tally{events.OnboardingWork: {Count: 1, Chances: 1}}) {
		t.Errorf("setup: %+v", f.StoppedAt)
	}
	if f.Pairs[weakspot.PairMergesReport] != (weakspot.Pair{A: 1, B: 1}) || f.Pairs[weakspot.PairMergesLog] != (weakspot.Pair{A: 2, B: 3}) {
		t.Errorf("pairs: %+v", f.Pairs)
	}
	weakEvents(t, db, ev(-7*24+4, events.MainRed, "abc", 0))
	if f, err = db.WeakFacts(ctx, repo, weakDay); err != nil || f.Needless != 0 {
		t.Errorf("main went red after the stops, and %d are needless (%v)", f.Needless, err)
	}
}

// In Hand out work people merge, so a person's merge is no failure.
func TestWeakFactsPeopleMerge(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	weakEvents(t, db,
		events.Event{Repo: "o/a", Kind: events.StuckSeen, PR: 1, Detail: events.StuckSeenDetail("abc", events.StuckAllowed, true), At: weakDay},
		events.Event{Repo: "o/a", Kind: events.MergeRecorded, PR: 1, Detail: events.MergeDetail(events.Merge{Head: "abcdef1", By: "person"}), At: weakDay.Add(5 * time.Hour)})
	if f, err := db.WeakFacts(context.Background(), "o/a", weakDay); err != nil || f.Merges != 1 || f.ByHand != 0 {
		t.Errorf("%+v, %v", f, err)
	}
}

func TestSaveWeakCounts(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	who := WeakWho{Own: []string{" Octo "}}
	idle := weakspot.Spot{Kind: weakspot.PromiseBroken, What: "idle_team"}
	press := weakspot.Spot{Kind: weakspot.PressFailed, What: "POST /r/{owner}/{name}/settings 422"}
	counts := []weakspot.Count{{Spot: idle, Tally: weakspot.Tally{Count: 2, Chances: 9}, Lost: time.Minute},
		{Spot: weakspot.Spot{Kind: weakspot.PromiseBroken, What: "octo/app"}, Tally: weakspot.Tally{Count: 1, Chances: 1}}}
	for range 2 { // two copies, or the same day again
		if err := db.SaveWeakCounts(ctx, "Octo/App", weakDay, "v1", weakspot.FromEvents(), counts); err != nil {
			t.Fatal(err)
		}
		if err := db.AddWeakCounts(ctx, "octo/app", weakDay, "v1", []weakspot.Count{{Spot: press, Tally: weakspot.Tally{Count: 1, Chances: 2}}}); err != nil {
			t.Fatal(err)
		}
	}
	got, err := db.WeakDays(ctx, who, weakDay, weakDay.AddDate(0, 0, 1), weakDay)
	if err != nil || len(got) != 2 {
		t.Fatalf("%+v, %v", got, err)
	}
	for _, d := range got {
		want := weakspot.Tally{Count: 2, Chances: 9}
		if d.Spot == press {
			want = weakspot.Tally{Count: 2, Chances: 4}
		}
		if (weakspot.Tally{Count: d.Count, Chances: d.Chances}) != want || !d.Own || !d.New || d.Repo != "octo/app" {
			t.Errorf("%+v, want %+v of a workspace of ours", d, want)
		}
	}
	if other, err := db.WeakDays(ctx, WeakWho{Own: []string{"someone"}}, weakDay, weakDay.AddDate(0, 0, 1), weakDay); err != nil || len(other) != 0 {
		t.Errorf("another workspace sees %+v, %v", other, err)
	}
	if err := db.WeakCountedThrough(ctx, "octo/app", weakDay); err != nil {
		t.Fatal(err)
	}
	if n, err := db.CleanWeakDays(ctx, weakDay.Add(KeepWeakDays)); err != nil || n != 0 {
		t.Errorf("cleaned %d too soon, %v", n, err)
	}
	if n, err := db.CleanWeakDays(ctx, weakDay.Add(KeepWeakDays+25*time.Hour)); err != nil || n != 3 {
		t.Errorf("cleaned %d of 3, %v", n, err)
	}
}

func TestWeakReposWho(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC()
	ws := map[string]string{}
	for _, name := range []string{"ours", "theirs", "young"} {
		w, err := db.MakeWorkspace(ctx, name, name, workspaces.Person{ID: "1", Login: "x"})
		if err != nil {
			t.Fatal(err)
		}
		ws[name] = w.ID
		age := 30 * 24 * time.Hour
		if name == "young" {
			age = time.Hour
		}
		weakExec(t, db, `UPDATE workspaces SET made_at = $2 WHERE id = $1`, w.ID, now.Add(-age))
		weakExec(t, db, `INSERT INTO org_repos (repo, org, taken, org_id) VALUES ($1, $2, now(), $3)`, name+"-gh/app", name+"-gh", w.ID)
		if err := db.AddEvents(ctx, []events.Event{{Repo: name + "-gh/App", Kind: events.CIPassed, At: now}}, now); err != nil {
			t.Fatal(err)
		}
	}
	list := func(who WeakWho) (out []string) {
		t.Helper()
		repos, err := db.WeakRepos(ctx, who, now.Add(-time.Hour), now)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range repos {
			out = append(out, r.Repo)
			if r.Own != (r.Repo == "ours-gh/app") || r.New != (r.Repo == "young-gh/app") || r.Workspace == "" {
				t.Errorf("%+v", r)
			}
		}
		return out
	}
	ours := WeakWho{Own: []string{"Ours"}}
	if got := list(WeakWho{}); len(got) != 0 {
		t.Errorf("with nothing set: %v", got)
	}
	if got := list(ours); !slices.Equal(got, []string{"ours-gh/app"}) {
		t.Errorf("our own: %v", got)
	}
	all := WeakWho{Own: []string{"Ours"}, Everyone: true}
	if got := list(all); len(got) != 3 {
		t.Errorf("everyone: %v", got)
	}
	for _, r := range []string{"theirs-gh/app", "young-gh/app"} {
		if err := db.WeakCountedThrough(ctx, r, now); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.SetWeakOff(ctx, ws["theirs"], true, now); err != nil {
		t.Fatal(err)
	}
	if got := list(all); !slices.Equal(got, []string{"ours-gh/app", "young-gh/app"}) {
		t.Errorf("after theirs turned it off: %v", got)
	}
	var left int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM weak_repos`).Scan(&left); err != nil || left != 1 {
		t.Errorf("%d repositories kept, want only young's (%v)", left, err)
	}
	// Another copy that read the list before saves nothing any more.
	if err := db.SaveWeakCounts(ctx, "theirs-gh/app", now, "", weakspot.FromEvents(), []weakspot.Count{{
		Spot: weakspot.Spot{Kind: weakspot.PromiseBroken, What: "idle_team"}, Tally: weakspot.Tally{Count: 1, Chances: 1}}}); err != nil {
		t.Fatal(err)
	}
	if err := db.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM weak_days) + (SELECT count(*) FROM weak_repos) - 1`).Scan(&left); err != nil || left != 0 {
		t.Errorf("%d rows were saved after it was turned off (%v)", left, err)
	}
	if got, err := db.WeakCounted(ctx, all, []string{"Theirs-gh/App", "ours-gh/app", "none/such"}, now); err != nil || got["theirs-gh/app"] || !got["ours-gh/app"] {
		t.Errorf("counted: %v, %v", got, err)
	}
	if off, err := db.WeakOff(ctx, ws["theirs"]); err != nil || !off {
		t.Errorf("off: %v, %v", off, err)
	}
	if err := db.SetWeakOff(ctx, ws["theirs"], false, now); err != nil {
		t.Fatal(err)
	}
	if got := list(all); len(got) != 3 {
		t.Errorf("on again: %v", got)
	}
}

func TestWeakSpotTasks(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	w := weakspot.Watch{Spot: weakspot.Spot{Kind: weakspot.PromiseBroken, What: "idle_team"}, Issue: 7, State: weakspot.Open,
		Before: weakspot.Tally{Count: 4, Chances: 50}, Opened: weakDay}
	for i, want := range []bool{true, false} { // the second is another server copy
		if opened, err := db.OpenWeakSpot(ctx, w); err != nil || opened != want {
			t.Fatalf("%d: opened %v, %v", i, opened, err)
		}
	}
	list, err := db.WeakSpots(ctx, weakDay)
	if err != nil || len(list) != 1 {
		t.Fatalf("%+v, %v", list, err)
	}
	got := list[0]
	if got.Before != w.Before || !got.Opened.Equal(weakDay) || !got.Ended.IsZero() {
		t.Errorf("saved %+v, want %+v", got, w)
	}
	got.State, got.Down, got.Closed, got.Ended = weakspot.Fixed, 60, weakDay, weakDay.AddDate(0, 0, 20)
	for i, want := range []bool{true, false} {
		if saved, err := db.SaveWeakSpot(ctx, got, weakspot.Open); err != nil || saved != want {
			t.Fatalf("%d: saved %v, %v", i, saved, err)
		}
	}
	if list, err = db.WeakSpots(ctx, weakDay); err != nil || len(list) != 1 || list[0].Down != 60 || list[0].State != weakspot.Fixed {
		t.Errorf("%+v, %v", list, err)
	}
	if list, err = db.WeakSpots(ctx, weakDay.AddDate(0, 0, 21)); err != nil || len(list) != 0 {
		t.Errorf("one that ended before still shows: %+v, %v", list, err)
	}
	if opened, err := db.OpenWeakSpot(ctx, w); err != nil || !opened {
		t.Errorf("a new one after the first ended: %v, %v", opened, err)
	}
}

func TestWeakVersions(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	v := func(repo, commit string, day int) events.Event {
		return events.Event{Repo: repo, Kind: events.ServerVersionChanged, Detail: commit, At: weakDay.AddDate(0, 0, day)}
	}
	weakEvents(t, db, v("o/a", "old", -9), v("o/b", "old", 0), v("o/a", "new", 0), v("o/b", "new", 1), v("x/y", "other", 0))
	got, err := db.WeakVersions(context.Background(), []string{"o/a", "o/b"}, weakDay)
	if err != nil || len(got) != 1 || got[0].Commit != "new" || !got[0].First.Equal(weakDay) {
		t.Errorf("%+v, %v: want only the version that is new", got, err)
	}
}

func TestWeakRename(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	c := []weakspot.Count{{Spot: weakspot.Spot{Kind: weakspot.PromiseBroken, What: "idle_team"}, Tally: weakspot.Tally{Count: 1, Chances: 1}}}
	for repo, day := range map[string]time.Time{"o/old": weakDay, "o/new": weakDay.AddDate(0, 0, 1)} {
		if err := db.SaveWeakCounts(ctx, repo, day, "", weakspot.FromEvents(), c); err != nil {
			t.Fatal(err)
		}
	}
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := moveRepoHistory(ctx, tx, []string{"o/old"}, "O/New"); err != nil {
		t.Fatal(err)
	}
	var days, repos, old int
	if err := tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM weak_days WHERE repo = 'o/new'), (SELECT count(*) FROM weak_repos),
		(SELECT count(*) FROM weak_days WHERE repo = 'o/old')`).Scan(&days, &repos, &old); err != nil || days != 2 || repos != 1 || old != 0 {
		t.Errorf("%d days, %d repositories, %d under the old name, %v", days, repos, old, err)
	}
}

// Turned off and on again, no day with any time off in it is counted: the
// daily run starts at From, and counts saved during the day before it are
// refused.
func TestWeakOffAndOnAgain(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	all := WeakWho{Everyone: true}
	ws := map[string]string{}
	for _, name := range []string{"theirs", "never"} {
		w, err := db.MakeWorkspace(ctx, name, name, workspaces.Person{ID: "1", Login: "x"})
		if err != nil {
			t.Fatal(err)
		}
		ws[name] = w.ID
		for _, repo := range []string{"app", "new"} {
			weakExec(t, db, `INSERT INTO org_repos (repo, org, taken, org_id) VALUES ($1, $2, now(), $3)`, name+"-gh/"+repo, name+"-gh", w.ID)
		}
	}
	at := func(day int, hour time.Duration) time.Time { return weakDay.AddDate(0, 0, day).Add(hour * time.Hour) }
	c := []weakspot.Count{{Spot: weakspot.Spot{Kind: weakspot.PromiseBroken, What: "idle_team"}, Tally: weakspot.Tally{Count: 1, Chances: 1}}}
	press := []weakspot.Count{{Spot: weakspot.Spot{Kind: weakspot.PressFailed, What: "POST /r/{owner}/{name}/settings 422"}, Tally: weakspot.Tally{Count: 1, Chances: 1}}}
	save := func(repo string, day int) {
		t.Helper()
		if err := db.SaveWeakCounts(ctx, repo, at(day, 0), "", weakspot.FromEvents(), c); err != nil {
			t.Fatal(err)
		}
		// A refused form or a slow page, saved during the day.
		if err := db.AddWeakCounts(ctx, repo, at(day, 12), "", press); err != nil {
			t.Fatal(err)
		}
	}
	counted := func(repo string) (out []int) {
		t.Helper()
		days, err := db.WeakDays(ctx, all, at(-40, 0), at(40, 0), at(0, 0))
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range days {
			if d.Repo == repo && d.Spot.Kind == weakspot.PromiseBroken {
				out = append(out, int(d.Date.Sub(weakDay)/(24*time.Hour)))
			}
		}
		return out
	}
	from := func(now time.Time) map[string]time.Time {
		t.Helper()
		weakExec(t, db, `INSERT INTO events (repo, kind, at, detail) SELECT r, 'ci_passed', $2, '' FROM unnest($1::text[]) r`,
			[]string{"theirs-gh/app", "theirs-gh/new", "never-gh/app"}, now)
		repos, err := db.WeakRepos(ctx, all, now.Add(-time.Hour), now)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]time.Time{}
		for _, r := range repos {
			out[r.Repo] = r.From
		}
		return out
	}

	save("theirs-gh/app", -1)
	if err := db.SetWeakOff(ctx, ws["theirs"], true, at(0, 10)); err != nil {
		t.Fatal(err)
	}
	// Off for several days.
	for day := range 4 {
		save("theirs-gh/app", day)
	}
	if err := db.SetWeakOff(ctx, ws["theirs"], false, at(3, 10)); err != nil {
		t.Fatal(err)
	}
	if off, err := db.WeakOff(ctx, ws["theirs"]); err != nil || off {
		t.Errorf("on again reads as off: %v, %v", off, err)
	}
	got := from(at(3, 11))
	if !got["theirs-gh/app"].Equal(at(4, 0)) || !got["never-gh/app"].IsZero() {
		t.Errorf("from %v, want the day after it was turned on again, and none for a workspace that never turned it off", got)
	}
	for day := 2; day < 6; day++ {
		save("theirs-gh/app", day)
	}
	if days := counted("theirs-gh/app"); !slices.Equal(days, []int{4, 5}) {
		t.Errorf("counted days %v, want 4 and 5 only", days)
	}
	if err := db.SetWeakOff(ctx, ws["theirs"], false, at(5, 10)); err != nil { // on twice moves nothing
		t.Fatal(err)
	}
	if got := from(at(5, 11)); !got["theirs-gh/app"].Equal(at(4, 0)) {
		t.Errorf("turned on twice: from %v", got["theirs-gh/app"])
	}

	// Off and on again on one day.
	if err := db.SetWeakOff(ctx, ws["theirs"], true, at(6, 9)); err != nil {
		t.Fatal(err)
	}
	if off, err := db.WeakOff(ctx, ws["theirs"]); err != nil || !off || counted("theirs-gh/app") != nil {
		t.Errorf("off again: %v, %v, and its counts %v are still there", off, err, counted("theirs-gh/app"))
	}
	if err := db.SetWeakOff(ctx, ws["theirs"], false, at(6, 10)); err != nil {
		t.Fatal(err)
	}
	got = from(at(6, 11))
	if !got["theirs-gh/app"].Equal(at(7, 0)) || !got["theirs-gh/new"].Equal(at(7, 0)) {
		t.Errorf("from %v, want the next day, for a repository first seen now too", got)
	}
	for day := 5; day < 8; day++ {
		save("theirs-gh/app", day)
		save("theirs-gh/new", day)
		save("never-gh/app", day)
	}
	if days := counted("theirs-gh/app"); !slices.Equal(days, []int{7}) {
		t.Errorf("off and on one day: counted %v, want 7 only", days)
	}
	if days := counted("theirs-gh/new"); !slices.Equal(days, []int{7}) {
		t.Errorf("first seen after on again: counted %v, want 7 only", days)
	}
	if days := counted("never-gh/app"); !slices.Equal(days, []int{5, 6, 7}) {
		t.Errorf("never turned off: counted %v", days)
	}
	var presses int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM weak_days WHERE repo LIKE 'theirs-gh/%' AND kind = $1 AND day < $2`,
		weakspot.PressFailed, at(7, 0)).Scan(&presses); err != nil || presses != 0 {
		t.Errorf("%d refused forms saved from a day it was off in (%v)", presses, err)
	}

	// What is remembered goes with the workspace.
	var left int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM weak_off`).Scan(&left); err != nil || left != 1 {
		t.Errorf("%d turned on again kept, want 1 (%v)", left, err)
	}
	if err := db.DeleteWorkspace(ctx, ws["theirs"], workspaces.Person{ID: "1", Login: "x"}); err != nil {
		t.Fatal(err)
	}
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM weak_off`).Scan(&left); err != nil || left != 0 {
		t.Errorf("%d kept after the workspace was deleted (%v)", left, err)
	}
}

func TestCleanWeakOnAgain(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	w, err := db.MakeWorkspace(ctx, "theirs", "theirs", workspaces.Person{ID: "1", Login: "x"})
	if err != nil {
		t.Fatal(err)
	}
	for _, off := range []bool{true, false} {
		if err := db.SetWeakOff(ctx, w.ID, off, weakDay); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := db.CleanWeakDays(ctx, WeakOnFrom(weakDay).Add(KeepWeakDays)); err != nil || n != 0 {
		t.Errorf("cleaned %d too soon, %v", n, err)
	}
	if n, err := db.CleanWeakDays(ctx, WeakOnFrom(weakDay).Add(KeepWeakDays+25*time.Hour)); err != nil || n != 1 {
		t.Errorf("cleaned %d, want the one turned on again long ago, %v", n, err)
	}
}
