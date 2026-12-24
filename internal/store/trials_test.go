package store

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/learn"
)

var trialNow = time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)

func newTrial(repo, key string, at time.Time) learn.Trial {
	return learn.Trial{Repo: repo, ChangeKey: key, Setting: "reviewers_at_once", Source: "helper", Goal: "review_wait",
		Old: json.RawMessage(`2`), New: json.RawMessage(`3`), Seed: 1<<63 + 5, Started: at, Ends: at.Add(14 * 24 * time.Hour)}
}

func startTrial(t *testing.T, db *DB, tr learn.Trial) TrialResult {
	t.Helper()
	r, err := db.StartTrial(context.Background(), tr)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func finishTrial(t *testing.T, db *DB, id int64, state string, why learn.Why, at time.Time) {
	t.Helper()
	if err := db.FinishTrial(context.Background(), id, state, why, at); err != nil {
		t.Fatal(err)
	}
}

// One open trial per repository, refused by the database itself, also when
// two server copies start one at the same moment; another repository's is
// its own, and once the trial ends the next can start (#551).
func TestTrialsOneOpenPerRepo(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	first := startTrial(t, db, newTrial("Acme/App", "setting:reviewers_at_once=3", trialNow))
	if first.ID == 0 || first.Repo != "acme/app" || first.State != TrialTrying || first.Seed != 1<<63+5 || string(first.New) != "3" {
		t.Fatalf("saved %+v", first)
	}
	if _, err := db.StartTrial(ctx, newTrial("acme/app", "setting:claim_minutes=90", trialNow)); !errors.Is(err, ErrTrialOpen) {
		t.Fatalf("a second open trial: %v, want ErrTrialOpen", err)
	}
	open, ok, err := db.OpenTrial(ctx, "ACME/app")
	if err != nil || !ok || open.ID != first.ID {
		t.Fatalf("open trial: %+v %v %v", open, ok, err)
	}

	// Two copies at once, on a repository with none open: exactly one wins.
	var wg sync.WaitGroup
	errs := make([]error, 8)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = db.StartTrial(ctx, newTrial("acme/other", "setting:reviewers_at_once=3", trialNow))
		}()
	}
	wg.Wait()
	won := 0
	for _, err := range errs {
		switch {
		case err == nil:
			won++
		case !errors.Is(err, ErrTrialOpen):
			t.Fatalf("a racing start: %v", err)
		}
	}
	if won != 1 {
		t.Fatalf("%d racing starts were saved, want 1", won)
	}

	// Watching is still open; an end lets the next one start.
	finishTrial(t, db, first.ID, TrialWatching, learn.Why{Code: "better", Pairs: 7}, trialNow.Add(14*24*time.Hour))
	if _, err := db.StartTrial(ctx, newTrial("acme/app", "setting:claim_minutes=90", trialNow)); !errors.Is(err, ErrTrialOpen) {
		t.Fatalf("while watching: %v, want ErrTrialOpen", err)
	}
	finishTrial(t, db, first.ID, TrialKept, learn.Why{Code: "better", Pairs: 7}, trialNow.Add(21*24*time.Hour))
	if _, ok, _ := db.OpenTrial(ctx, "acme/app"); ok {
		t.Fatal("a kept trial is still open")
	}
	startTrial(t, db, newTrial("acme/app", "setting:claim_minutes=90", trialNow.Add(22*24*time.Hour)))
}

// What can't be saved is refused: no repository or change, an end before
// the start, a value that isn't JSON or is too long, a state that isn't an
// end (#551).
func TestTrialsRefuseWhatCantBeSaved(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	big := make([]byte, trialValueMax+1)
	for i := range big {
		big[i] = '1'
	}
	for name, edit := range map[string]func(*learn.Trial){
		"no repository": func(tr *learn.Trial) { tr.Repo = " " },
		"no change":     func(tr *learn.Trial) { tr.ChangeKey = "" },
		"ends first":    func(tr *learn.Trial) { tr.Ends = tr.Started.Add(-time.Second) },
		"not JSON":      func(tr *learn.Trial) { tr.New = json.RawMessage(`{`) },
		"too long":      func(tr *learn.Trial) { tr.New = big },
	} {
		tr := newTrial("acme/app", "k", trialNow)
		edit(&tr)
		if _, err := db.StartTrial(ctx, tr); err == nil {
			t.Errorf("%s: saved", name)
		}
	}
	if _, ok, _ := db.OpenTrial(ctx, "acme/app"); ok {
		t.Fatal("a refused trial is open")
	}
	r := startTrial(t, db, newTrial("acme/app", "k", trialNow))
	for _, s := range []string{TrialTrying, "", "merged"} {
		if err := db.FinishTrial(ctx, r.ID, s, learn.Why{}, trialNow); err == nil {
			t.Errorf("finished as %q", s)
		}
	}
	if got, _, _ := db.OpenTrial(ctx, "acme/app"); got.State != TrialTrying {
		t.Fatalf("state = %q after refused ends", got.State)
	}
}

// Finishing twice keeps the first result and its numbers; a kept change
// may still be undone later, keeping the numbers it was kept on (#551).
func TestTrialsFinishKeepsFirst(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	end := trialNow.Add(14 * 24 * time.Hour)
	dropped := startTrial(t, db, newTrial("acme/app", "a", trialNow))
	finishTrial(t, db, dropped.ID, TrialDropped, learn.Why{Code: "no_change", Pairs: 7, P: 0.4}, end)
	finishTrial(t, db, dropped.ID, TrialKept, learn.Why{Code: "better", Pairs: 7}, end.Add(time.Hour))
	finishTrial(t, db, dropped.ID, TrialWatching, learn.Why{Code: "better"}, end.Add(time.Hour))

	kept := startTrial(t, db, newTrial("acme/app", "b", trialNow.Add(time.Minute)))
	finishTrial(t, db, kept.ID, TrialKept, learn.Why{Code: "better", Pairs: 7, ChangePct: 30}, end)
	finishTrial(t, db, kept.ID, TrialDropped, learn.Why{Code: "worse"}, end.Add(time.Hour))
	finishTrial(t, db, kept.ID, TrialUndone, learn.Why{Code: "undone"}, end.Add(48*time.Hour))
	finishTrial(t, db, kept.ID, TrialKept, learn.Why{Code: "better"}, end.Add(72*time.Hour))

	res, err := db.TrialResults(ctx, "acme/app", 10)
	if err != nil || len(res) != 2 {
		t.Fatalf("results: %v %+v", err, res)
	}
	if res[0].ID != kept.ID || res[0].State != TrialUndone || res[0].Why.Code != "better" || res[0].Why.ChangePct != 30 ||
		!res[0].Finished.Equal(end) || !res[0].Undone.Equal(end.Add(48*time.Hour)) {
		t.Errorf("kept, then undone: %+v", res[0])
	}
	if res[1].ID != dropped.ID || res[1].State != TrialDropped || res[1].Why.Code != "no_change" || res[1].Why.P != 0.4 ||
		!res[1].Finished.Equal(end) || !res[1].Undone.IsZero() {
		t.Errorf("dropped: %+v", res[1])
	}
}

// A change dropped, stopped or undone within the last 90 days is found; one
// from before then, one kept, one still open or another repository's isn't
// (#551).
func TestTrialsTriedSince(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	day := 24 * time.Hour
	since := trialNow.Add(-90 * day)
	for _, c := range []struct {
		key, state string
		at         time.Time
	}{
		{"dropped-recent", TrialDropped, trialNow.Add(-89 * day)},
		{"dropped-old", TrialDropped, trialNow.Add(-91 * day)},
		{"stopped-recent", TrialStopped, trialNow.Add(-10 * day)},
		{"kept", TrialKept, trialNow.Add(-10 * day)},
	} {
		r := startTrial(t, db, newTrial("acme/app", c.key, c.at.Add(-14*day)))
		finishTrial(t, db, r.ID, c.state, learn.Why{Code: "x"}, c.at)
	}
	// Kept long ago, undone recently: counts from the undo.
	r := startTrial(t, db, newTrial("acme/app", "undone-recent", trialNow.Add(-200*day)))
	finishTrial(t, db, r.ID, TrialKept, learn.Why{Code: "better"}, trialNow.Add(-186*day))
	finishTrial(t, db, r.ID, TrialUndone, learn.Why{}, trialNow.Add(-5*day))
	startTrial(t, db, newTrial("acme/app", "open", trialNow))
	r = startTrial(t, db, newTrial("acme/other", "other-repo", trialNow.Add(-20*day)))
	finishTrial(t, db, r.ID, TrialDropped, learn.Why{}, trialNow.Add(-6*day))

	for key, want := range map[string]bool{
		"dropped-recent": true, "dropped-old": false, "stopped-recent": true, "kept": false,
		"undone-recent": true, "open": false, "other-repo": false, "never": false,
	} {
		got, err := db.TriedSince(ctx, "ACME/app", key, since)
		if err != nil || got != want {
			t.Errorf("TriedSince(%s) = %v, %v; want %v", key, got, err, want)
		}
	}
}

// A repository keeps at most trialsKeep trials: a new one drops the oldest
// finished, never another repository's, and a list never goes past it
// (#551).
func TestTrialsKeptInBounds(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	other := startTrial(t, db, newTrial("acme/other", "o", trialNow.Add(-time.Hour)))
	var first int64
	for i := range trialsKeep + 1 {
		r := startTrial(t, db, newTrial("acme/app", "k", trialNow.Add(time.Duration(i)*time.Minute)))
		if i == 0 {
			first = r.ID
		}
		finishTrial(t, db, r.ID, TrialDropped, learn.Why{}, trialNow.Add(time.Duration(i)*time.Minute+time.Second))
	}
	last := startTrial(t, db, newTrial("acme/app", "k", trialNow.Add(time.Duration(trialsKeep+1)*time.Minute)))
	var n int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM trials WHERE repo = 'acme/app'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != trialsKeep+1 {
		t.Fatalf("%d trials kept, want %d finished and the open one", n, trialsKeep)
	}
	res, err := db.TrialResults(ctx, "acme/app", 10_000)
	if err != nil || len(res) != trialsKeep || res[0].ID != last.ID {
		t.Fatalf("list: %v, %d trials", err, len(res))
	}
	for _, r := range res {
		if r.ID == first {
			t.Fatal("the oldest trial outlived the bound")
		}
	}
	if res, _ := db.TrialResults(ctx, "acme/other", 5); len(res) != 1 || res[0].ID != other.ID {
		t.Fatalf("another repository's trials: %+v", res)
	}
	if res, _ := db.TrialResults(ctx, "acme/app", 0); len(res) != 0 {
		t.Fatalf("a list of 0 has %d", len(res))
	}
}

// A start keeps the first trial and side saved; a side that isn't one, or
// a start that doesn't exist, saves nothing (#551).
func TestStartTrialSideKeepsFirst(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	addTextStart(t, db, "acme/app", "s-00000000a1", trialNow)
	if id, side, ok, err := db.StartTrialSide(ctx, "acme/app", "s-00000000a1"); err != nil || !ok || id != 0 || side != "" {
		t.Fatalf("a new start: %d %q %v %v", id, side, ok, err)
	}
	if _, _, ok, err := db.StartTrialSide(ctx, "acme/app", "s-00000000ff"); err != nil || ok {
		t.Fatalf("no such start: %v %v", ok, err)
	}
	for _, s := range []struct {
		id   int64
		side learn.Side
	}{{7, "sideways"}, {0, learn.SideNew}, {7, learn.SideNew}, {8, learn.SideOld}} {
		if err := db.SaveStartTrial(ctx, "ACME/app", "s-00000000a1", s.id, s.side); err != nil {
			t.Fatal(err)
		}
	}
	if id, side, ok, err := db.StartTrialSide(ctx, "acme/app", "s-00000000a1"); err != nil || !ok || id != 7 || side != learn.SideNew {
		t.Fatalf("saved %d %q (%v) %v; want the first, 7 new", id, side, ok, err)
	}
	if err := db.SaveStartTrial(ctx, "acme/app", "s-00000000ff", 7, learn.SideNew); err != nil {
		t.Fatalf("a start that doesn't exist: %v", err)
	}
}

// Trials follow their repository's rename, replacing what an earlier
// repository of the new name left, and go with the organization's data
// when it is deleted; another organization's stay (#551).
func TestTrialsFollowRenameAndDelete(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	if _, err := db.pool.Exec(ctx, `INSERT INTO repo_settings (repo, settings, updated_at, host, repo_id) VALUES
		('acme/app', '{"repo":"acme/app","label":"app","min_agents":1,"max_agents":2,"target_merge_hours":1,"claim_minutes":30}', now(), 'github.com', '400')`); err != nil {
		t.Fatal(err)
	}
	done := startTrial(t, db, newTrial("acme/app", "a", trialNow.Add(-time.Hour)))
	finishTrial(t, db, done.ID, TrialDropped, learn.Why{Code: "no_change"}, trialNow)
	open := startTrial(t, db, newTrial("acme/app", "b", trialNow))
	startTrial(t, db, newTrial("acme/renamed", "left by an earlier repository", trialNow))
	two := startTrial(t, db, newTrial("acme-two/app", "c", trialNow))

	if _, err := db.RenameRepo(ctx, "github.com", "400", "Acme/Renamed"); err != nil {
		t.Fatal(err)
	}
	if res, _ := db.TrialResults(ctx, "acme/app", 10); len(res) != 0 {
		t.Fatalf("left under the old name: %+v", res)
	}
	res, err := db.TrialResults(ctx, "acme/renamed", 10)
	if err != nil || len(res) != 2 || res[0].ID != open.ID || res[1].ID != done.ID {
		t.Fatalf("under the new name: %v %+v", err, res)
	}
	if got, _, _ := db.OpenTrial(ctx, "acme/renamed"); got.ID != open.ID {
		t.Fatalf("open under the new name: %+v", got)
	}
	if tried, _ := db.TriedSince(ctx, "acme/renamed", "a", trialNow.Add(-time.Hour)); !tried {
		t.Fatal("the dropped change isn't remembered after the rename")
	}

	if _, err := db.AskOrgDelete(ctx, OrgDelete{Org: "acme", Host: "github.com", OwnerID: "7", By: "octo"}, trialNow); err != nil {
		t.Fatal(err)
	}
	for range 200 {
		d, _, err := db.DeleteOrgBatch(ctx, trialNow, 1000)
		if err != nil {
			t.Fatal(err)
		}
		if !d.Finished.IsZero() {
			break
		}
	}
	if res, _ := db.TrialResults(ctx, "acme/renamed", 10); len(res) != 0 {
		t.Fatalf("outlived the organization's deletion: %+v", res)
	}
	if res, _ := db.TrialResults(ctx, "acme-two/app", 10); len(res) != 1 || res[0].ID != two.ID {
		t.Fatalf("another organization's trials: %+v", res)
	}
}

// A repository with no settings row (it runs on organization or server
// settings) keeps its trials through a rename the webhook names its old
// name for; what an earlier repository left under the new name goes, and of
// two open trials under its old names only the newest stays open.
func TestTrialsFollowRenameWithoutSettings(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	done := startTrial(t, db, newTrial("acme/app", "a", trialNow.Add(-2*time.Hour)))
	finishTrial(t, db, done.ID, TrialDropped, learn.Why{Code: "no_change"}, trialNow.Add(-time.Hour))
	open := startTrial(t, db, newTrial("acme/app", "b", trialNow))
	startTrial(t, db, newTrial("acme/renamed", "left by an earlier repository", trialNow))

	if _, err := db.RenameRepoFrom(ctx, "github.com", "401", "Acme/Renamed", "Acme/App"); err != nil {
		t.Fatal(err)
	}
	if res, _ := db.TrialResults(ctx, "acme/app", 10); len(res) != 0 {
		t.Fatalf("left under the old name: %+v", res)
	}
	res, err := db.TrialResults(ctx, "acme/renamed", 10)
	if err != nil || len(res) != 2 || res[0].ID != open.ID || res[1].ID != done.ID {
		t.Fatalf("under the new name: %v %+v", err, res)
	}
	if got, _, _ := db.OpenTrial(ctx, "acme/renamed"); got.ID != open.ID {
		t.Fatalf("open under the new name: %+v", got)
	}
	if tried, _ := db.TriedSince(ctx, "acme/renamed", "a", trialNow.Add(-time.Hour)); !tried {
		t.Fatal("the dropped change isn't remembered after the rename")
	}
	if _, err := db.StartTrial(ctx, newTrial("acme/renamed", "second", trialNow)); !errors.Is(err, ErrTrialOpen) {
		t.Fatalf("a second trial started after the rename: %v", err)
	}

	// A rename that only changes case keeps them.
	if _, err := db.RenameRepoFrom(ctx, "github.com", "401", "acme/RENAMED", "Acme/Renamed"); err != nil {
		t.Fatal(err)
	}
	if res, _ := db.TrialResults(ctx, "acme/renamed", 10); len(res) != 2 {
		t.Fatalf("lost on a rename of case: %+v", res)
	}

	// Open under two old names: the newest goes on, the other stops, and
	// the rename isn't rolled back.
	older := startTrial(t, db, newTrial("beta/one", "c", trialNow.Add(-time.Hour)))
	newer := startTrial(t, db, newTrial("beta/two", "d", trialNow))
	if _, err := db.pool.Exec(ctx, `INSERT INTO repo_settings (repo, settings, updated_at, host, repo_id) VALUES
		('beta/one', '{"repo":"beta/one","label":"one","min_agents":1,"max_agents":2,"target_merge_hours":1,"claim_minutes":30}', now(), 'github.com', '402')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.RenameRepoFrom(ctx, "github.com", "402", "beta/three", "beta/two"); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := db.OpenTrial(ctx, "beta/three"); got.ID != newer.ID {
		t.Fatalf("open after merging two names: %+v", got)
	}
	res, _ = db.TrialResults(ctx, "beta/three", 10)
	if len(res) != 2 || res[1].ID != older.ID || res[1].State != TrialStopped {
		t.Fatalf("the older open trial: %+v", res)
	}
}

// TrialStarts lists only the starts saved with the trial, oldest first,
// with their side; another trial's, another repository's and a start with
// none are left out (#557).
func TestTrialStartsListsOnlyTheTrials(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	for i, id := range []string{"s-00000000b2", "s-00000000b1", "s-00000000b3", "s-00000000b4"} {
		addTextStart(t, db, "acme/app", id, trialNow.Add(time.Duration(i)*time.Minute))
	}
	addTextStart(t, db, "acme/other", "s-00000000b1", trialNow)
	for _, s := range []struct {
		repo, id string
		trial    int64
		side     learn.Side
	}{{"acme/app", "s-00000000b1", 7, learn.SideOld}, {"acme/app", "s-00000000b2", 7, learn.SideNew},
		{"acme/app", "s-00000000b3", 8, learn.SideNew}, {"acme/other", "s-00000000b1", 7, learn.SideNew}} {
		if err := db.SaveStartTrial(ctx, s.repo, s.id, s.trial, s.side); err != nil {
			t.Fatal(err)
		}
	}
	got, err := db.TrialStarts(ctx, "ACME/app", 7)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ID != "s-00000000b2" || got[0].Side != learn.SideNew || got[1].ID != "s-00000000b1" || got[1].Side != learn.SideOld {
		t.Fatalf("trial 7's starts: %+v", got)
	}
	if !got[0].At.Equal(trialNow) {
		t.Fatalf("at %v, want %v", got[0].At, trialNow)
	}
}
