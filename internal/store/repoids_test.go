package store

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/learn"
	"github.com/mergepace/mergepace/internal/settings"
)

const tokenKey = "00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff"

// codeHost answers FillRepoIDs' lookups: the repositories installed now.
func codeHost(ids map[string]string) func(context.Context, string) (string, error) {
	return func(_ context.Context, repo string) (string, error) {
		return ids[strings.ToLower(repo)], nil
	}
}

func repoSettings(repo string, maxAgents int, at time.Time) settings.Settings {
	return settings.Settings{Repo: repo, Label: "ready", MinAgents: 1, MaxAgents: maxAgents, TargetMergeHours: 1, ClaimMinutes: 30, UpdatedAt: at}
}

// Another repository saving a CI launcher offer under the new name while a
// rename moves this repository's offer there can't roll the rename back:
// the move waits for that save and then replaces it (#1513).
func TestRenameRepoCIOfferRace(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	at := time.Date(2026, 11, 11, 4, 0, 0, 0, time.UTC)
	offer := func(repo, id, sha string) CIOffer {
		return CIOffer{Repo: repo, RepoHost: "github.com", RepoID: id, Login: "octo", Workflow: "mergepace-launcher.yml",
			FileSHA: sha, Roles: []string{"builder"}, Tiers: []string{"standard"}, Created: at}
	}
	if err := db.SaveCIOffer(ctx, offer("acme/app", "42", "mine")); err != nil {
		t.Fatal(err)
	}
	// The other repository's save, not committed yet.
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `INSERT INTO ci_launcher_offers (repo, repo_host, repo_id, login, workflow, file_sha, roles, tiers, created_at)
		VALUES ('neworg/app', 'github.com', '77', 'octo', 'mergepace-launcher.yml', 'theirs', '{builder}', '{standard}', $1)`, at); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := db.RenameRepo(ctx, "github.com", "42", "neworg/app")
		done <- err
	}()
	// Commit only once the rename waits on that row, so it saw neither
	// the row (to delete it) nor its absence (after the commit).
	if !waitForCount(t, db, done, 1, sessionLockWaitCount, "%") {
		t.Fatalf("the rename finished without waiting for the other save: %v", <-done)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatalf("rename rolled back: %v", err)
	}
	got, ok, err := firstCIOffer(ctx, db, "neworg/app")
	if err != nil || !ok || got.RepoID != "42" || got.FileSHA != "mine" {
		t.Fatalf("offer under the new name: %+v ok %v err %v", got, ok, err)
	}
	if _, ok, _ := firstCIOffer(ctx, db, "acme/app"); ok {
		t.Fatal("offer left under the old name")
	}
	// A rename that only changes the name's case keeps the offer.
	if _, err := db.RenameRepo(ctx, "github.com", "42", "NewOrg/App"); err != nil {
		t.Fatal(err)
	}
	if got, ok, err := firstCIOffer(ctx, db, "neworg/app"); err != nil || !ok || got.Repo != "NewOrg/App" || got.FileSHA != "mine" {
		t.Fatalf("offer after a case-only rename: %+v ok %v err %v", got, ok, err)
	}
}

// A deletion that starts again forgets the organization's old notes only
// under the organization's key lock: a RenameRepo holding that lock shared
// that then deletes its own note doesn't wait on the batch while the batch
// waits on it (a deadlock PostgreSQL would end by aborting one side).
func TestOrgDeleteForgetsMovesUnderKeyLock(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)
	if _, err := db.AskOrgDelete(ctx, OrgDelete{Org: "acme", Host: "github.com", OwnerID: "7", By: "octo"}, now); err != nil {
		t.Fatal(err)
	}
	// A note left by an earlier deletion of acme's data.
	if _, err := db.pool.Exec(ctx, `INSERT INTO org_delete_moves (org, host, repo_id) VALUES ('acme', 'github.com', '77')`); err != nil {
		t.Fatal(err)
	}
	// What RenameRepo does for that repository: acme's key lock shared,
	// then (the deletion not started yet) its note deleted.
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock_shared(`+orgKeyLock+`)`, "acme"); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, _, err := db.DeleteOrgBatch(ctx, now, 1)
		done <- err
	}()
	// Once the batch waits for the key lock.
	if !waitForAdvisoryWaiters(t, db, done, 1) {
		t.Fatalf("the batch finished without waiting for the key lock: %v", <-done)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM org_delete_moves WHERE host = 'github.com' AND repo_id = '77'`); err != nil {
		t.Fatalf("the rename's note: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatalf("the batch: %v", err)
	}
}

// A renamed repository's Check lines follow it, so they are answered under
// the new name; lines an earlier repository of the new name left go, and
// an issue's line saved under two old names keeps the newest (#1093).
func TestRenameRepoMovesCheckLines(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	if _, err := db.pool.Exec(ctx, `INSERT INTO repo_settings (repo, settings, updated_at, host, repo_id) VALUES
		('acme/app', '{"repo":"acme/app","label":"app","min_agents":1,"max_agents":2,"target_merge_hours":1,"claim_minutes":30}', now(), 'github.com', '500')`); err != nil {
		t.Fatal(err)
	}
	for _, l := range []struct {
		repo  string
		issue int
		c     learn.Check
		at    time.Time
	}{
		{"acme/app", 7, learn.Check{Number: learn.NumberReviewerWait, Down: true}, checkMerged},
		{"acme/old", 7, learn.Check{Number: learn.NumberMerged}, checkMerged.Add(-time.Hour)}, // older: the newest stays
		{"acme/old", 8, learn.Check{Number: learn.NumberMerged}, checkMerged},
		{"acme/renamed", 9, learn.Check{Number: learn.NumberMerged}, checkMerged}, // an earlier repository's
	} {
		if err := db.SaveCheckLine(ctx, l.repo, l.issue, l.c, l.at); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.RenameRepoFrom(ctx, "github.com", "500", "Acme/Renamed", "Acme/Old"); err != nil {
		t.Fatal(err)
	}
	rows, err := db.pool.Query(ctx, `SELECT repo || ' #' || issue || ' ' || number FROM check_lines ORDER BY repo, issue`)
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"acme/renamed #7 " + learn.NumberReviewerWait, "acme/renamed #8 " + learn.NumberMerged}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("lines after the rename:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	// Answered under the new name.
	if err := db.AddEvents(ctx, []events.Event{{At: checkMerged, Repo: "acme/renamed", Kind: events.PRMerged, PR: 70, Task: "#7"}}, checkMerged); err != nil {
		t.Fatal(err)
	}
	checkDays(t, db, "acme/renamed", checkMerged, 100, 60)
	due := learn.CheckDue(checkMerged)
	answers, err := db.CheckAnswers(ctx, "acme/renamed", due.Add(-6*time.Hour), due.Add(time.Hour))
	if err != nil || len(answers) != 1 || answers[0].Ref != "#7" || answers[0].Answer != learn.CheckBetter {
		t.Fatalf("answers under the new name: %+v %v", answers, err)
	}
}
